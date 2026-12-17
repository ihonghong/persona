// Package memoryselect reads only explicitly named assistant memory files for a guest context.
//
//persona:layer application
package memoryselect

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var memoryNameRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\.md$`)

// File is one selected Markdown memory file. Its fields stay private so the package owns the boundary.
type File struct {
	name    string
	content string
	info    os.FileInfo
}

// Name is the file's base name.
func (f File) Name() string { return f.name }

// Content is the file body.
func (f File) Content() string { return f.content }

// Info is the file information captured while listing; it may be nil when the filesystem omitted it.
func (f File) Info() os.FileInfo { return f.info }

// List reads exact filenames from dir. An empty names list preserves the owner's ordinary list behavior. MEMORY.md
// and any path-like name are rejected rather than filtered, so a bad guest selection fails closed.
func List(dir string, names []string) ([]File, error) {
	selected := map[string]bool{}
	for _, name := range names {
		if name == "MEMORY.md" || !memoryNameRe.MatchString(name) {
			return nil, errors.New("bad memory file name")
		}
		selected[name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	files := []File{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") || len(selected) > 0 && !selected[entry.Name()] {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		info, _ := entry.Info()
		files = append(files, File{name: entry.Name(), content: string(b), info: info})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return files, nil
}
