package profileexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func (src source) checkRoots() error {
	for _, dir := range []string{src.kb, src.memory, src.extensions} {
		if !filepath.IsAbs(dir) || within(resolved(dir), resolved(src.home)) {
			return errors.New("invalid profile source directory")
		}
		if err := refuseLinkAbove(dir); err != nil {
			return err
		}
	}
	return nil
}

// refuseLinkAbove refuses a symbolic link at dir or at any directory above it, from the nearest one that exists (a
// missing directory, or a link to a missing one, is passed over as before). It asks Lstat about each directory instead of comparing
// filepath.EvalSymlinks with the path: on Windows EvalSymlinks also spells out 8.3 short names and corrects letter
// case, so another spelling of a directory read as a link (#32586).
func refuseLinkAbove(dir string) error {
	current := filepath.Clean(dir)
	for {
		_, err := os.Stat(current)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(current) == current {
			return err
		}
		current = filepath.Dir(current)
	}
	for {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return errors.New("symbolic link in profile source path")
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
	}
}

func excluded(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") || credentialText.MatchString(name) {
		return true
	}
	switch lower {
	case "cache", "run", "staging", "backups", "logs", "tls", "task-workspaces", "repos", "sessions", "conversation_items", "conversation_histories", "hub.json", "manager.json", "history", "cursors", "select":
		return true
	}
	switch path.Ext(lower) {
	case ".enc", ".key", ".pem", ".p8", ".p12", ".pfx", ".lock", ".log", ".tmp", ".sql", ".dump":
		return true
	}
	return strings.Contains(lower, "secret") || strings.Contains(lower, "password") || strings.Contains(lower, "token") || strings.Contains(lower, ".key.")
}

func isExcludedOutboundKBPath(kbRelPath string) bool {
	clean := path.Clean(strings.TrimPrefix(kbRelPath, "/"))
	return !strings.Contains(clean, "/") &&
		(strings.HasPrefix(clean, "outbound_compose.jsonl") || strings.HasPrefix(clean, "outbound_doc_writes.jsonl"))
}

func (out *bundle) walk(ctx context.Context, dir, start, section string, visit func(fs.FS, string) error) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		out.Skipped = append(out.Skipped, section)
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	if start != "." {
		if err := refuseLink(root, path.Dir(start)); err != nil {
			return err
		}
		if err := refuseLink(root, start); err != nil {
			return err
		}
	}
	return fs.WalkDir(root.FS(), start, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			if name == start && errors.Is(err, fs.ErrNotExist) {
				out.Skipped = append(out.Skipped, section)
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name != start && (excluded(entry.Name()) || recordingwire.IsMeetingAudioPath(name) || (section == "kb/data" && isExcludedOutboundKBPath(name)) || start != "." && sensitive(entry.Name())) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return errors.New("symbolic link in profile source tree")
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || !validPath(name) || name == start {
			return errors.New("unsafe profile source file")
		}
		return visit(root.FS(), name)
	})
}

func (out *bundle) copy(root fs.FS, name, target string) error {
	data, err := fs.ReadFile(root, name)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		out.Summary.SkippedFiles++
		return nil
	}
	if strings.HasPrefix(target, "extensions/") {
		if json.Valid(data) {
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err != nil {
				return err
			}
			if cleaned, changed := scrub(value); changed {
				return out.json(target, cleaned)
			}
			return out.add(target, data)
		}
		if strings.EqualFold(path.Ext(name), ".json") {
			out.Summary.SkippedFiles++
			return nil
		}
	}
	if credentialText.Match(data) {
		out.Summary.SkippedFiles++
		return nil
	}
	return out.add(target, data)
}

type category struct {
	Entries       int   `json:"entries"`
	SourceBytes   int64 `json:"source_bytes"`
	MarkdownBytes int64 `json:"markdown_bytes"`
	Copied        int   `json:"copied_files"`
	names         map[string]string
}

func (out *bundle) knowledge(ctx context.Context, dir string) error {
	for _, kind := range strings.Fields("projects topics people docs meetings recordings chats events") {
		out.Summary.KB[kind] = &category{names: map[string]string{}}
	}
	err := out.walk(ctx, dir, ".", "kb/data", func(root fs.FS, name string) error {
		parts := strings.Split(name, "/")
		category := out.Summary.KB[parts[0]]
		if category == nil || len(parts) < 2 {
			return nil
		}
		markdown := strings.EqualFold(path.Ext(name), ".md")
		metadata := path.Base(name) == "meta.json" || (len(parts) == 2 && path.Ext(name) == ".json")
		if !markdown && !metadata {
			return nil
		}
		info, err := fs.Stat(root, name)
		if err != nil {
			return err
		}
		category.SourceBytes += info.Size()
		id := parts[1]
		if len(parts) == 2 {
			id = strings.TrimSuffix(id, path.Ext(id))
		}
		if _, ok := category.names[id]; !ok {
			category.names[id] = id
			category.Entries++
		}
		if metadata && (parts[0] == "projects" || parts[0] == "topics") {
			data, err := fs.ReadFile(root, name)
			if err != nil {
				return err
			}
			var meta struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(data, &meta) == nil && meta.Name != "" && !credentialText.MatchString(meta.Name) {
				category.names[id] = strings.Join(strings.Fields(meta.Name), " ")
			}
		}
		if !markdown {
			return nil
		}
		category.MarkdownBytes += info.Size()
		if out.KBMode == "none" || (out.KBMode == "no-chats" && parts[0] == "chats") {
			return nil
		}
		before := len(out.Files)
		if err := out.copy(root, name, "kb/data/"+name); err != nil {
			return err
		}
		category.Copied += len(out.Files) - before
		return nil
	})
	if err != nil {
		return err
	}
	var inventory strings.Builder
	fmt.Fprintf(&inventory, "# Knowledge inventory\n\nSource entries include metadata-only items. Only Markdown can be copied. Selection: %s.\n\n", out.KBMode)
	inventory.WriteString("| Category | Entries | Markdown + metadata bytes | Markdown bytes | Files copied |\n|---|---:|---:|---:|---:|\n")
	for _, kind := range slices.Sorted(maps.Keys(out.Summary.KB)) {
		stats := out.Summary.KB[kind]
		fmt.Fprintf(&inventory, "| %s | %d | %d | %d | %d |\n", kind, stats.Entries, stats.SourceBytes, stats.MarkdownBytes, stats.Copied)
	}
	for _, kind := range []string{"projects", "topics"} {
		fmt.Fprintf(&inventory, "\n## %s to discuss with the owner\n\n", kind)
		for _, name := range slices.Sorted(maps.Values(out.Summary.KB[kind].names)) {
			fmt.Fprintf(&inventory, "- [ ] %s\n", name)
		}
	}
	return out.add("kb/INVENTORY.md", []byte(inventory.String()))
}
