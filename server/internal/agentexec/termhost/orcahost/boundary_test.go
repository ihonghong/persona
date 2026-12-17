package orcahost

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNodeRootDoesNotImportOrcaRuntime(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("finding Node root sources: %v (%d files)", err, len(paths))
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			if name, _ := strconv.Unquote(spec.Path.Value); name == "github.com/nwverse/persona/server/internal/orcart" {
				t.Errorf("%s imports orcart directly; move runtime access into orcahost", path)
			}
		}
	}
}
