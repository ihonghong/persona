package codextakeover

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Continuation reads the tail of a Codex rollout and returns the bounded plain
// user/assistant conversation excerpts that seed the continuation prompt.
// Tool arguments, system instructions and encrypted compacted input are never
// copied: only text items, capped per message and to the last few turns.
func Continuation(path string) ([]prompts.CodexContinuationMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const tailBytes = 2 << 20
	offset := max(int64(0), st.Size()-tailBytes)
	r := bufio.NewReader(io.NewSectionReader(f, offset, tailBytes))
	if offset > 0 {
		_, _ = r.ReadBytes('\n')
	}
	var recent []prompts.CodexContinuationMessage
	var meta transcript.Meta
	for seq := 0; ; seq++ {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			for _, item := range transcript.ParseLine(seq, line, &meta) {
				if item.Kind != "text" || (item.Role != "user" && item.Role != "assistant") || strings.TrimSpace(item.Text) == "" {
					continue
				}
				text := []rune(item.Text)
				if len(text) > 2000 {
					text = append(text[:2000], []rune(" [excerpt truncated]")...)
				}
				recent = append(recent, prompts.CodexContinuationMessage{Role: item.Role, Text: string(text)})
				if len(recent) > 6 {
					recent = recent[1:]
				}
			}
		}
		if readErr == io.EOF {
			return recent, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// SettledTranscript waits a short beat and verifies path has not changed size,
// content identity or modification time and ends in a newline, so a rollout
// still being appended cannot be handed to a replacement writer. A change is
// reported as busy (the node supplies its localized refusal).
func SettledTranscript(ctx context.Context, path string, busy error) error {
	first, err := os.Stat(path)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(300 * time.Millisecond):
	}
	second, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(first, second) || first.Size() != second.Size() || !first.ModTime().Equal(second.ModTime()) {
		return busy
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if second.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], second.Size()-1); err != nil || last[0] != '\n' {
			return busy
		}
	}
	return nil
}
