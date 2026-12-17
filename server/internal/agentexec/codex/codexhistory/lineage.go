package codexhistory

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// HeaderLineMax bounds the first rollout line read to find the session_meta.
const HeaderLineMax = 8 << 20

// RolloutOpener opens a (possibly zstd-compressed) rollout file for reading and
// returns a close function. The node binds its usagezst opener; the leaf cannot
// import internal/node/usagezst.
type RolloutOpener func(f *os.File) (io.Reader, func(), error)

// Segment is one physical lineage segment: the final UUID in its rollout
// filename and, for a continuation, the exclusive end ordinal of the retained
// base.
type Segment = segment

type segment struct {
	ID  string
	End *int64
}

// Thread is the subset of codexAppThread the lineage walk and writer need.
type Thread = thread

type thread struct {
	ID             string
	Paginated      bool
	RolloutPath    string
	Cwd            string
	Source         string
	UpdatedAtMs    int64
	IncludeRunning bool
}

// NewestFirst sorts paths by modification time, newest first (the historical
// nil-pass behavior used by lineage resolution).
func NewestFirst(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	mod := map[string]time.Time{}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			mod[p] = st.ModTime()
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return mod[paths[i]].After(mod[paths[j]]) })
	return paths
}

// Segments walks a paginated rollout's continuation chain from its session_meta
// history_base markers, returning physical segments in oldest-to-newest order.
func Segments(home string, t Thread, open RolloutOpener) ([]Segment, error) {
	if !t.Paginated || t.RolloutPath == "" {
		return []Segment{{ID: t.ID}}, nil
	}
	p := t.RolloutPath
	var out []Segment
	seen := map[string]bool{}
	var end *int64
	for {
		name, ok := codexdesktop.StripRolloutExtension(filepath.Base(p))
		if !ok || len(name) < 36 {
			return nil, fmt.Errorf("invalid Codex history segment")
		}
		id := name[len(name)-36:]
		if !nodeclient.ValidSessionID(id) || seen[id] {
			return nil, fmt.Errorf("invalid Codex history lineage")
		}
		seen[id] = true
		out = append(out, Segment{ID: id, End: end})
		f, err := os.Open(p)
		if err != nil && os.IsNotExist(err) && strings.HasSuffix(p, ".jsonl") {
			f, err = os.Open(p + ".zst")
		}
		if err != nil {
			// App-only histories may have already discarded the rollout.
			if len(out) == 1 && os.IsNotExist(err) {
				return []Segment{{ID: t.ID}}, nil
			}
			return nil, err
		}
		reader, closeReader, rerr := open(f)
		if rerr != nil {
			f.Close()
			return nil, rerr
		}
		line, err := bufio.NewReader(io.LimitReader(reader, HeaderLineMax)).ReadBytes('\n')
		closeReader()
		f.Close()
		if err != nil && len(line) == 0 {
			return nil, err
		}
		var header struct {
			Type    string `json:"type"`
			Payload struct {
				Base *struct {
					Thread string `json:"thread_id"`
					End    int64  `json:"end_ordinal_exclusive"`
				} `json:"history_base"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(line, &header); err != nil || header.Type != "session_meta" {
			return nil, fmt.Errorf("invalid Codex segment header")
		}
		base := header.Payload.Base
		if base == nil {
			break
		}
		if !nodeclient.ValidSessionID(base.Thread) || base.End < 0 {
			return nil, fmt.Errorf("invalid Codex history base")
		}
		paths, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*"+base.Thread+".jsonl*"))
		archived, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*"+base.Thread+".jsonl*"))
		paths = slices.DeleteFunc(append(paths, archived...), func(candidate string) bool { return codexrewrite.RolloutID(candidate) == "" })
		paths = NewestFirst(paths)
		if len(paths) == 0 {
			// A removed base rollout has no further lineage to follow. Its indexed rows still supply the prefix.
			out = append(out, Segment{ID: base.Thread, End: &base.End})
			break
		}
		p, end = paths[0], &base.End
	}
	slices.Reverse(out)
	return out, nil
}

// TurnsSQL builds the CTE selecting ordered history turns for a thread (or its
// continuation segments).
func TurnsSQL(home string, t Thread, open RolloutOpener) (string, error) {
	if !t.Paginated {
		return fmt.Sprintf("WITH history AS (SELECT *, rollout_ordinal AS history_ordinal FROM thread_turns WHERE thread_id = '%s') ", t.ID), nil
	}
	segments, err := Segments(home, t, open)
	if err != nil {
		return "", err
	}
	var parts []string
	for i, segment := range segments {
		where := fmt.Sprintf("thread_id = '%s'", segment.ID)
		if segment.End != nil {
			where += fmt.Sprintf(" AND rollout_ordinal < %d", *segment.End)
		}
		parts = append(parts, fmt.Sprintf("SELECT *, %d AS segment FROM thread_turns WHERE %s", i, where))
	}
	return "WITH segments AS (" + strings.Join(parts, " UNION ALL ") +
		"), history AS (SELECT *, ROW_NUMBER() OVER (ORDER BY segment, rollout_ordinal) - 1 AS history_ordinal FROM segments) ", nil
}
