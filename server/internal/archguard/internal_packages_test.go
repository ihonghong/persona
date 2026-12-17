package archguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// Admission inventory for new packages under the three long-growing roots. A
// direct child directory is a real package when it contains a non-test Go file;
// testdata directories and test-only packages are not admitted.
var internalPackageRoots = []string{"internal", "internal/assistant", "internal/node"}

const internalPackagesBaseline = "internal_packages.txt"

// legacy rows grandfather packages that existed when the inventory landed. A
// package added afterwards must declare refactor-split (an extraction from an
// existing root package) or core-capability (a Core addition owners approved).
var internalPackageClasses = []string{"legacy", "refactor-split", "core-capability"}

type internalPackageRow struct {
	pkg    string
	class  string
	reason string
}

// scanInternalPackages lists the direct child packages the admission inventory
// covers, sorted and de-duplicated. It reads every build variant: a directory
// with only *_test.go files is not a production package.
func scanInternalPackages(t *testing.T, tree fs.FS) []string {
	t.Helper()
	var packages []string
	for _, root := range internalPackageRoots {
		entries, err := fs.ReadDir(tree, root)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			children, err := fs.ReadDir(tree, path.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			for _, child := range children {
				if child.IsDir() {
					continue
				}
				childName := child.Name()
				if strings.HasSuffix(childName, ".go") && !strings.HasSuffix(childName, "_test.go") {
					packages = append(packages, path.Join(root, name))
					break
				}
			}
		}
	}
	slices.Sort(packages)
	return slices.Compact(packages)
}

// validInternalPackagePath keeps rows inside the three scanned direct-child
// shapes: internal/<pkg>, internal/assistant/<pkg> and internal/node/<pkg>.
func validInternalPackagePath(pkg string) bool {
	parts := strings.Split(pkg, "/")
	switch {
	case len(parts) == 2 && parts[0] == "internal" && parts[1] != "":
		return true
	case len(parts) == 3 && parts[0] == "internal" &&
		(parts[1] == "assistant" || parts[1] == "node") && parts[2] != "":
		return true
	default:
		return false
	}
}

func parseInternalPackages(text string) ([]internalPackageRow, []string) {
	var rows []internalPackageRow
	var problems []string
	seen := map[string]bool{}
	for _, line := range listLines(text) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<package> <class> [reason]\"",
				internalPackagesBaseline, line))
			continue
		}
		pkg, class := fields[0], fields[1]
		if !validInternalPackagePath(pkg) {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q must be internal/<pkg>, "+
				"internal/assistant/<pkg> or internal/node/<pkg>", internalPackagesBaseline, pkg))
			continue
		}
		if !slices.Contains(internalPackageClasses, class) {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q has class %q, want one of %s",
				internalPackagesBaseline, line, class, strings.Join(internalPackageClasses, ", ")))
			continue
		}
		reason := ""
		if len(fields) > 2 {
			reason = strings.Join(fields[2:], " ")
		}
		if class != "legacy" && reason == "" {
			problems = append(problems, fmt.Sprintf("testdata/%s: %s %s needs a one-line reason",
				internalPackagesBaseline, pkg, class))
			continue
		}
		if seen[pkg] {
			problems = append(problems, fmt.Sprintf("testdata/%s lists %s twice", internalPackagesBaseline, pkg))
			continue
		}
		seen[pkg] = true
		rows = append(rows, internalPackageRow{pkg: pkg, class: class, reason: reason})
	}
	return rows, problems
}

// internalPackageFindings compares the tree's packages with the inventory and,
// when base is the inventory at the merge base, forbids grandfathering a new
// package as legacy.
func internalPackageFindings(got []string, rows []internalPackageRow, base map[string]internalPackageRow) []string {
	var findings []string
	var listedPaths []string
	for _, row := range rows {
		listedPaths = append(listedPaths, row.pkg)
	}
	for _, pkg := range missing(got, listedPaths) {
		findings = append(findings, fmt.Sprintf("RULE internal-packages %s is a new package not registered in "+
			"testdata/%s", pkg, internalPackagesBaseline))
	}
	for _, pkg := range missing(listedPaths, got) {
		findings = append(findings, fmt.Sprintf("RULE internal-packages testdata/%s still lists %s, which has no "+
			"production Go package", internalPackagesBaseline, pkg))
	}
	if base != nil {
		for _, row := range rows {
			if _, existed := base[row.pkg]; existed || row.class != "legacy" {
				continue
			}
			// A row absent at the merge base is a package this change adds: it
			// cannot be grandfathered as legacy.
			findings = append(findings, fmt.Sprintf("RULE internal-packages %s is added as legacy: only packages "+
				"that existed when the inventory landed may be legacy; register it as refactor-split or "+
				"core-capability with a reason", row.pkg))
		}
	}
	slices.Sort(findings)
	return findings
}

func TestInternalPackagesAdmission(t *testing.T) {
	mergeBase := domainMergeBase(t)
	rows, problems := parseInternalPackages(readTestdata(t, internalPackagesBaseline))
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	var base map[string]internalPackageRow
	if baseText, ok := testdataAtBase(t, mergeBase, internalPackagesBaseline); ok {
		baseRows, baseProblems := parseInternalPackages(baseText)
		if len(baseProblems) > 0 {
			t.Fatalf("testdata/%s at the merge base does not read: %s",
				internalPackagesBaseline, strings.Join(baseProblems, "; "))
		}
		base = map[string]internalPackageRow{}
		for _, row := range baseRows {
			base[row.pkg] = row
		}
	}
	got := scanInternalPackages(t, os.DirFS(serverDir))
	if len(got) == 0 {
		t.Fatal("no direct child packages found under internal/, internal/assistant or internal/node")
	}
	t.Logf("internal package inventory covers %d packages", len(got))
	for _, finding := range internalPackageFindings(got, rows, base) {
		fix := "Register the package in testdata/" + internalPackagesBaseline +
			" as refactor-split with the root package it was extracted from, or core-capability with the Core owner " +
			"approval and reason; new vertical business capabilities belong in the official marketplace " +
			"(nwverse/persona-extensions) by default, and only bundle under server/extensions/<id> with documented " +
			"builtin_standard approval"
		t.Error(guardDiagnostic(t.Name(), finding, fix))
	}
}

func TestInternalPackagesPlanted(t *testing.T) {
	tree := fstest.MapFS{
		"internal/legacy/old.go":             {Data: []byte("package legacy")},
		"internal/legacy/old_test.go":        {Data: []byte("package legacy")},
		"internal/legacy/testdata/x.go":      {Data: []byte("package testdata")},
		"internal/newbiz/big.go":             {Data: []byte("package newbiz")},
		"internal/assistant/root.go":         {Data: []byte("package assistant")},
		"internal/assistant/split/new.go":    {Data: []byte("package split")},
		"internal/assistant/testdata/f.go":   {Data: []byte("package testdata")},
		"internal/node/real/real.go":         {Data: []byte("package real")},
		"internal/node/testonly/doc_test.go": {Data: []byte("package testonly")},
		"internal/node/testdata/f.go":        {Data: []byte("package testdata")},
	}
	got := scanInternalPackages(t, tree)
	want := []string{
		"internal/assistant",
		"internal/assistant/split",
		"internal/legacy",
		"internal/newbiz",
		"internal/node/real",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scanned packages %q, want %q", got, want)
	}

	rows, problems := parseInternalPackages(`# header
internal/legacy legacy
internal/gone legacy
internal/assistant/split refactor-split extracted from the assistant root package
internal/node/real core-capability approved in issue-1234
internal/badpath/deep legacy
internal/newbiz mystery
internal/assistant/noreason refactor-split
`)
	if len(problems) != 3 {
		t.Fatalf("expected 3 parse problems, got %v", problems)
	}
	if len(rows) != 4 {
		t.Fatalf("expected 4 valid rows, got %d", len(rows))
	}

	base := map[string]internalPackageRow{
		"internal/legacy": {pkg: "internal/legacy", class: "legacy"},
	}
	findings := internalPackageFindings(got, rows, base)
	joined := strings.Join(findings, "\n")
	for _, want := range []string{
		"internal/assistant is a new package not registered",
		"internal/newbiz is a new package not registered",
		"still lists internal/gone",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("findings %q miss %q", joined, want)
		}
	}

	// A newly registered package may not be grandfathered as legacy.
	laundered := []internalPackageRow{
		{pkg: "internal/legacy", class: "legacy"},
		{pkg: "internal/newbiz", class: "legacy"},
	}
	if findings := internalPackageFindings(got, laundered, base); !slices.ContainsFunc(findings, func(f string) bool {
		return strings.Contains(f, "internal/newbiz is added as legacy")
	}) {
		t.Fatalf("expected new-legacy finding, got %q", findings)
	}

	// A properly categorized new package with a reason is admitted.
	admittedBase := map[string]internalPackageRow{
		"internal/legacy":    {pkg: "internal/legacy", class: "legacy"},
		"internal/assistant": {pkg: "internal/assistant", class: "legacy"},
		"internal/node/real": {pkg: "internal/node/real", class: "legacy"},
	}
	admitted := []internalPackageRow{
		{pkg: "internal/legacy", class: "legacy"},
		{pkg: "internal/assistant", class: "legacy"},
		{pkg: "internal/assistant/split", class: "refactor-split", reason: "extracted from the assistant root"},
		{pkg: "internal/newbiz", class: "core-capability", reason: "approved capability"},
		{pkg: "internal/node/real", class: "legacy"},
	}
	if findings := internalPackageFindings(got, admitted, admittedBase); len(findings) != 0 {
		t.Fatalf("categorized inventory should pass, got %q", findings)
	}
}
