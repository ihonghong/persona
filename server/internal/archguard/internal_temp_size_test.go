package archguard

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const internalTempSizeBaseline = "internal_temp_size.txt"

// internalTempSizeCap is one legacy module's frozen production size. The dir is
// the same "id dir" row internal_temp.txt carries.
type internalTempSizeCap struct {
	id       string
	dir      string
	srcFiles int
	srcLines int
}

// countGoSourceLines counts lines the way countRootFiles does: newline count,
// plus one for a final line without a trailing newline.
func countGoSourceLines(src []byte) int {
	lines := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	return lines
}

// countInternalTempModule measures every production Go file under dir
// recursively (all subpackages and build variants), excluding *_test.go files
// and every testdata directory.
func countInternalTempModule(t *testing.T, tree fs.FS, dir string) (files, lines int) {
	t.Helper()
	err := fs.WalkDir(tree, dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		files++
		lines += countGoSourceLines(src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files, lines
}

// readInternalTempInventory reads testdata/internal_temp.txt as id-dir pairs.
func readInternalTempInventory(t *testing.T) []internalTempSizeCap {
	t.Helper()
	var modules []internalTempSizeCap
	for _, line := range readList(t, "internal_temp.txt") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("testdata/internal_temp.txt: %q is not \"<id> <dir>\"", line)
		}
		modules = append(modules, internalTempSizeCap{id: fields[0], dir: fields[1]})
	}
	return modules
}

func parseInternalTempSize(text string) ([]internalTempSizeCap, []string) {
	var caps []internalTempSizeCap
	var problems []string
	seen := map[string]bool{}
	for _, line := range listLines(text) {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<id> <dir> <src_files> <src_lines>\"",
				internalTempSizeBaseline, line))
			continue
		}
		files, errFiles := strconv.Atoi(fields[2])
		lines, errLines := strconv.Atoi(fields[3])
		if errFiles != nil || errLines != nil || files < 0 || lines < 0 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q needs non-negative integer counts",
				internalTempSizeBaseline, line))
			continue
		}
		if seen[fields[0]] {
			problems = append(problems, fmt.Sprintf("testdata/%s lists %s twice",
				internalTempSizeBaseline, fields[0]))
			continue
		}
		seen[fields[0]] = true
		caps = append(caps, internalTempSizeCap{
			id: fields[0], dir: fields[1], srcFiles: files, srcLines: lines,
		})
	}
	return caps, problems
}

// internalTempSizeFix is the routing advice every growth finding carries. The
// official marketplace is the default home; in-repo bundling needs approval.
func internalTempSizeFix(id string) string {
	return fmt.Sprintf("Do not add new features to legacy internal_temp module %q; implement new capabilities in "+
		"the official marketplace (nwverse/persona-extensions) by default; only bundle under server/extensions/%s "+
		"with documented builtin_standard approval, and move existing code out", id, id)
}

// internalTempSizeViolations checks measured counts against the frozen cap and
// the cap at the merge base. A module below its cap is allowed and only earns a
// tighten hint from the caller.
func internalTempSizeViolations(id, dir string, gotFiles, gotLines int, cap, base *internalTempSizeCap) []string {
	var findings []string
	if gotFiles > cap.srcFiles {
		findings = append(findings, fmt.Sprintf("RULE internal-temp-size %s %s src_files is %d, above its cap %d",
			id, dir, gotFiles, cap.srcFiles))
	}
	if gotLines > cap.srcLines {
		findings = append(findings, fmt.Sprintf("RULE internal-temp-size %s %s src_lines is %d, above its cap %d",
			id, dir, gotLines, cap.srcLines))
	}
	if base != nil && (cap.srcFiles > base.srcFiles || cap.srcLines > base.srcLines) {
		findings = append(findings, fmt.Sprintf("RULE internal-temp-size %s cap rose from %d files/%d lines to "+
			"%d files/%d lines", id, base.srcFiles, base.srcLines, cap.srcFiles, cap.srcLines))
	}
	return findings
}

func TestInternalTempSizeOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	modules := readInternalTempInventory(t)
	caps, problems := parseInternalTempSize(readTestdata(t, internalTempSizeBaseline))
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	capByID := map[string]internalTempSizeCap{}
	for _, cap := range caps {
		capByID[cap.id] = cap
	}
	var baseByID map[string]internalTempSizeCap
	if baseText, ok := testdataAtBase(t, mergeBase, internalTempSizeBaseline); ok {
		baseCaps, baseProblems := parseInternalTempSize(baseText)
		if len(baseProblems) > 0 {
			t.Fatalf("testdata/%s at the merge base does not read: %s",
				internalTempSizeBaseline, strings.Join(baseProblems, "; "))
		}
		baseByID = map[string]internalTempSizeCap{}
		for _, cap := range baseCaps {
			baseByID[cap.id] = cap
		}
	}

	// Update mode tightens the rows to the measured counts when they are lower,
	// matching ROOT_SIZE_UPDATE's maintenance convention.
	if os.Getenv("INTERNAL_TEMP_SIZE_UPDATE") != "" {
		if err := lowerInternalTempSizeBaseline(t, modules, capByID); err != nil {
			t.Fatal(err)
		}
	}

	tree := os.DirFS(serverDir)
	for _, module := range modules {
		t.Run(module.id, func(t *testing.T) {
			cap, ok := capByID[module.id]
			if !ok {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("RULE internal-temp-size %s has no row in testdata/%s",
					module.id, internalTempSizeBaseline),
					"Freeze the module's current production file and line counts in the baseline"))
				return
			}
			if cap.dir != module.dir {
				t.Errorf("testdata/%s row %s points at %q but internal_temp.txt lists %q",
					internalTempSizeBaseline, module.id, cap.dir, module.dir)
			}
			files, lines := countInternalTempModule(t, tree, module.dir)
			t.Logf("%s %s: %d production files, %d lines (cap %d files, %d lines)",
				module.id, module.dir, files, lines, cap.srcFiles, cap.srcLines)
			if files < cap.srcFiles || lines < cap.srcLines {
				t.Logf("%s is below its cap: tighten the row in testdata/%s with "+
					"INTERNAL_TEMP_SIZE_UPDATE=1", module.id, internalTempSizeBaseline)
			}
			var base *internalTempSizeCap
			if b, ok := baseByID[module.id]; ok {
				base = &b
			}
			for _, finding := range internalTempSizeViolations(module.id, module.dir, files, lines, &cap, base) {
				t.Error(guardDiagnostic(t.Name(), finding, internalTempSizeFix(module.id)))
			}
		})
	}
	for _, cap := range caps {
		if !slices.ContainsFunc(modules, func(m internalTempSizeCap) bool { return m.id == cap.id }) {
			t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("RULE internal-temp-size testdata/%s still sizes %s, which "+
				"left internal_temp.txt", internalTempSizeBaseline, cap.id),
				"Remove the module's size row together with its internal_temp.txt row"))
		}
	}
}

// lowerInternalTempSizeBaseline rewrites each module row's counts to the
// measured ones, never raising them; comments and row order stay untouched.
func lowerInternalTempSizeBaseline(t *testing.T, modules []internalTempSizeCap, caps map[string]internalTempSizeCap) error {
	t.Helper()
	path := filepath.Join("testdata", internalTempSizeBaseline)
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	measured := map[string][2]int{}
	tree := os.DirFS(serverDir)
	for _, module := range modules {
		files, lines := countInternalTempModule(t, tree, module.dir)
		measured[module.id] = [2]int{files, lines}
	}
	var out []string
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := rawLine
		fields := strings.Fields(line)
		if len(fields) == 4 && !strings.HasPrefix(fields[0], "#") {
			if counts, ok := measured[fields[0]]; ok {
				if cap, exists := caps[fields[0]]; exists {
					files := min(counts[0], cap.srcFiles)
					lines := min(counts[1], cap.srcLines)
					line = fmt.Sprintf("%s %s %d %d", fields[0], fields[1], files, lines)
				}
			}
		}
		out = append(out, line)
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")), 0o644)
}

func TestInternalTempSizePlanted(t *testing.T) {
	tree := fstest.MapFS{
		"internal/modules/weather/a.go":          {Data: []byte("package weather\nfunc A() {}\n")},
		"internal/modules/weather/b.go":          {Data: []byte("package weather\n")},
		"internal/modules/weather/sub/c.go":      {Data: []byte("package sub\n")},
		"internal/modules/weather/a_test.go":     {Data: []byte("package weather\n")},
		"internal/modules/weather/testdata/x.go": {Data: []byte("package testdata\n")},
	}
	files, lines := countInternalTempModule(t, tree, "internal/modules/weather")
	if files != 3 {
		t.Errorf("counted %d production files, want 3 (subpackages included, tests and testdata excluded)", files)
	}
	// a.go has 2 lines, b.go 1, sub/c.go 1.
	if lines != 4 {
		t.Errorf("counted %d production lines, want 4", lines)
	}

	cap := internalTempSizeCap{id: "weather", dir: "internal/modules/weather", srcFiles: 3, srcLines: 4}
	if findings := internalTempSizeViolations("weather", "internal/modules/weather", 3, 4, &cap, nil); len(findings) != 0 {
		t.Fatalf("baseline-sized module should pass, got %q", findings)
	}
	shrunk := cap
	shrunk.srcFiles, shrunk.srcLines = 5, 9
	if findings := internalTempSizeViolations("weather", "internal/modules/weather", 3, 4, &shrunk, nil); len(findings) != 0 {
		t.Fatalf("smaller module must pass, got %q", findings)
	}
	for _, tc := range []struct {
		name               string
		gotFiles, gotLines int
		cap                internalTempSizeCap
		base               *internalTempSizeCap
		wantSubstring      string
	}{
		{"files grow", 4, 4, cap, nil, "src_files is 4, above its cap 3"},
		{"lines grow", 3, 5, cap, nil, "src_lines is 5, above its cap 4"},
		{"cap raised", 3, 4, internalTempSizeCap{srcFiles: 4, srcLines: 4},
			&internalTempSizeCap{srcFiles: 3, srcLines: 4}, "cap rose from 3 files/4 lines"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			findings := internalTempSizeViolations("weather", "internal/modules/weather",
				tc.gotFiles, tc.gotLines, &tc.cap, tc.base)
			if len(findings) == 0 || !strings.Contains(strings.Join(findings, "\n"), tc.wantSubstring) {
				t.Fatalf("expected finding containing %q, got %q", tc.wantSubstring, findings)
			}
		})
	}

	if fix := internalTempSizeFix("lark"); !strings.Contains(fix, "nwverse/persona-extensions") ||
		!strings.Contains(fix, "server/extensions/lark") ||
		strings.Index(fix, "nwverse/persona-extensions") > strings.Index(fix, "server/extensions/lark") {
		t.Fatalf("growth advice must recommend the official marketplace first, got %q", fix)
	}

	if _, problems := parseInternalTempSize("lark internal/modules/lark 126"); len(problems) != 1 {
		t.Fatalf("malformed row should fail parsing")
	}
	if _, problems := parseInternalTempSize("lark internal/modules/lark abc 10"); len(problems) != 1 {
		t.Fatalf("non-integer count should fail parsing")
	}
}
