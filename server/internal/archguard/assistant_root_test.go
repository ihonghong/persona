package archguard

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The assistant root package only shrinks (docs/server/architecture.md "The assistant root package", #22545). Package
// assistant, server/internal/assistant without its subpackages, compiles as one test binary of about 1.07M lines, so
// every change there pays for all of it, and new files were most of its growth. TestAssistantRootOnlyShrinks counts it
// from the source alone, with go/parser and every file whatever its build constraints, and holds the counts to
// testdata/assistant_root.txt. New code goes to its component package internal/assistant/<component> or to a module.
//
// The PRs open the day the ratchet landed keep their room: testdata/assistant_root_pending.txt has a row
// "<key> <ref> <name>" for each file or Service field one adds (ref a PR number, or issue-N for room an issue reserved).
// A row adds one to its key's limit only while its file or field is in the tree, so the room is that PR's alone. Rows
// come off: python3 scripts/test/assistant_root_pending.py fold takes a landed one into the baseline (one row less, one
// more in the baseline: the limit stays) and drops one whose PR closed without it. The only row added later is one a
// PR numbered at most the file's cutoff (opened before the ratchet landed) was granted on request in #7891.

const (
	assistantRootPkg      = "internal/assistant"
	assistantRootDoc      = `see docs/server/architecture.md "The assistant root package"`
	assistantRootBaseline = "assistant_root.txt"
	assistantRootPending  = "assistant_root_pending.txt"
	// assistantRootUpdate lowers the baseline to the counts now, never raising a number
	// (python3 scripts/ci/lower_baselines.py --only assistant-root runs it).
	assistantRootUpdate = "ASSISTANT_ROOT_UPDATE"
	assistantRootLower  = "python3 scripts/ci/lower_baselines.py --only assistant-root"
	// assistantRootIssue is where a PR opened before the ratchet landed asks for a row (the package split's tracking
	// issue, which stays open).
	assistantRootIssue = 7891
	assistantRootWhy   = "the root package compiles as one test binary of about 1.07M lines (about a minute and " +
		"17 GiB per compile), and every change in it pays for all of it"
)

// assistantRootMode says what a count above its baseline does.
type assistantRootMode int

const (
	printedOnly assistantRootMode = iota // logged, never failed
	hardLimit                            // fails
)

// An assistantRootKey is one count of the root package, in the baseline's order.
type assistantRootKey struct {
	key  string // its name in the baseline and the allowance rows
	mode assistantRootMode
	rule string // the RULE its message names
	what string // what it counts, plural
	// fix and good are what its failure says to do instead, and where that is done (a path under the repository).
	fix, good string
}

// assistantRootKeys is the ratchet. Turning a key hard is its mode alone: the source and test lines are hard since the
// platform base and the knowledge component landed (#22547), their baselines the merge base's counts then, and the
// method count turns hard when the components take Service's methods. A line count has no allowance rows: a PR that
// only moves lines out of the root never trips it, and one that adds lines puts them in a component.
var assistantRootKeys = []assistantRootKey{
	{"src_files", hardLimit, "assistant-root-files", "source files",
		"put it in its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"test_files", hardLimit, "assistant-root-test-files", "test files",
		"test the code in its component package internal/assistant/<component> or its module; a test of code that " +
			"stays in the root goes into the existing test file of what it tests",
		"server/internal/assistant/kbsent/sent_test.go"},
	{"service_fields", hardLimit, "assistant-root-fields", "Service fields",
		"keep the state in its component package internal/assistant/<component>, which owns it and declares the Host " +
			"interface it needs from the rest",
		"server/internal/assistant/kbsent/sent.go (kbSentStore)"},
	{"service_methods", printedOnly, "assistant-root-methods", "Service methods",
		"give the behaviour to its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"src_lines", hardLimit, "assistant-root-src-lines", "source lines",
		"put new code in its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"test_lines", hardLimit, "assistant-root-test-lines", "test lines",
		"test new code in its component package internal/assistant/<component> or its module",
		"server/internal/assistant/kbsent/sent_test.go"},
}

// assistantRootNamed are the keys an allowance row can name: their counts are counts of names.
var assistantRootNamed = []string{"src_files", "test_files", "service_fields"}

func assistantRootKeyOf(key string) (assistantRootKey, bool) {
	i := slices.IndexFunc(assistantRootKeys, func(k assistantRootKey) bool { return k.key == key })
	if i < 0 {
		return assistantRootKey{}, false
	}
	return assistantRootKeys[i], true
}

func assistantRootMessage(k assistantRootKey, what string) string {
	return "RULE " + k.rule + " " + what + ". WHY " + assistantRootWhy + ". FIX " + k.fix + ". GOOD " + k.good +
		". " + assistantRootDoc
}

// An assistantRootTree is what the ratchet counts in one tree of the root package: each key's count, and the names
// behind the named ones (file names; field names, an embedded field by its type's name), sorted.
type assistantRootTree struct {
	counts map[string]int
	names  map[string][]string
}

func countRootFiles(files map[string][]byte) (map[string]int, map[string][]string) {
	counts := map[string]int{}
	names := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		src := files[name]
		lines := countGoSourceLines(src)
		kind := "src"
		if strings.HasSuffix(name, "_test.go") {
			kind = "test"
		}
		counts[kind+"_files"]++
		counts[kind+"_lines"] += lines
		names[kind+"_files"] = append(names[kind+"_files"], name)
	}
	return counts, names
}

// measureAssistantRoot counts the root package's files, by base name (only *.go; a subdirectory is another package).
// Every file counts, whatever its build constraints, and the methods are every build variant's.
func measureAssistantRoot(files map[string][]byte) (assistantRootTree, error) {
	tree, _, err := measureAssistantRootWith(files, nil)
	return tree, err
}

// assistantRootTypes are the root package's type declarations in its non-test files: each name's declared types, one
// per build variant.
type assistantRootTypes map[string][]ast.Expr

// measureAssistantRootWith is measureAssistantRoot, a type the files lack read from fallback (another tree's
// declarations: scripts/test/assistant_root_pending.py gives the ratchet only the files a PR touched), and the files'
// own declarations.
//
// The Service fields are the ones declared in type Service struct, each build variant's (an embedded type is one field).
// Fields of the structs Service holds (the books) are not counted: the owner's decision for #22545 limits the fields
// of Service itself, and the line counts, hard since #22547, hold the rest.
func measureAssistantRootWith(files map[string][]byte, fallback assistantRootTypes) (assistantRootTree,
	assistantRootTypes, error) {
	counts, names := countRootFiles(files)
	tree := assistantRootTree{counts: counts, names: names}
	types := assistantRootTypes{}
	for _, name := range names["src_files"] {
		src := files[name]
		if !bytes.Contains(src, []byte("Service")) && !bytes.Contains(src, []byte("type ")) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return tree, types, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil && len(d.Recv.List) == 1 && isServiceType(d.Recv.List[0].Type) {
					tree.counts["service_methods"]++
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok {
						types[ts.Name.Name] = append(types[ts.Name.Name], ts.Type)
					}
				}
			}
		}
	}
	lookup := func(name string) []ast.Expr {
		if decls, ok := types[name]; ok {
			return decls
		}
		return fallback[name]
	}
	tree.names["service_fields"] = serviceFieldNames(lookup)
	tree.counts["service_fields"] = len(tree.names["service_fields"])
	return tree, types, nil
}

// serviceFieldNames are the fields declared in Service (measureAssistantRootWith), sorted, each once.
func serviceFieldNames(lookup func(string) []ast.Expr) []string {
	seen := map[string]bool{}
	for _, st := range heldStructs(ast.NewIdent("Service"), lookup, nil) {
		for _, field := range st.st.Fields.List {
			for _, n := range fieldNames(field) {
				seen[n] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

type heldStruct struct {
	name string // the root type's name, "" for a struct literal
	st   *ast.StructType
}

// heldStructs are the struct types a field of type e holds in place: e itself as a struct literal, or the root type it
// names (through pointers, type arguments and defined types), each build variant's. A type already on stack is not
// taken again.
func heldStructs(e ast.Expr, lookup func(string) []ast.Expr, stack []string) []heldStruct {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
			continue
		case *ast.ParenExpr:
			e = x.X
			continue
		case *ast.IndexExpr:
			e = x.X
			continue
		case *ast.IndexListExpr:
			e = x.X
			continue
		case *ast.StructType:
			return []heldStruct{{"", x}}
		case *ast.Ident:
			if slices.Contains(stack, x.Name) {
				return nil
			}
			var out []heldStruct
			for _, decl := range lookup(x.Name) {
				if st, ok := decl.(*ast.StructType); ok {
					out = append(out, heldStruct{x.Name, st})
					continue
				}
				for _, h := range heldStructs(decl, lookup, append(slices.Clip(stack), x.Name)) {
					if h.name == "" {
						h.name = x.Name
					}
					out = append(out, h)
				}
			}
			return out
		}
		return nil
	}
}

// isServiceType says whether a receiver's type is Service or *Service.
func isServiceType(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "Service"
}

// fieldNames are a struct field's names: each of its names, or an embedded one's type name.
func fieldNames(f *ast.Field) []string {
	if len(f.Names) > 0 {
		out := make([]string, len(f.Names))
		for i, n := range f.Names {
			out[i] = n.Name
		}
		return out
	}
	e := f.Type
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
			continue
		case *ast.IndexExpr:
			e = x.X
			continue
		case *ast.IndexListExpr:
			e = x.X
			continue
		case *ast.SelectorExpr:
			return []string{x.Sel.Name}
		case *ast.Ident:
			return []string{x.Name}
		}
		return []string{"embedded"}
	}
}

// readRootGoFiles is the *.go files directly in dir, by base name.
func readRootGoFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files, err := rootGoFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func rootGoFiles(dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		files[e.Name()] = src
	}
	return files, nil
}

// An assistantRootRow is one allowance: a file or field an open PR (ref a PR number) or an issue (issue-N) adds. grant
// is the owner's grant for a row added after the ratchet landed: grant-<issue>-<comment id>, the issue comment
// https://github.com/nwverse/persona/issues/<issue>#issuecomment-<comment id> (assistantRootGrant).
type assistantRootRow struct{ key, ref, name, grant string }

func (r assistantRootRow) String() string {
	if r.grant != "" {
		return r.key + " " + r.ref + " " + r.name + " " + r.grant
	}
	return r.key + " " + r.ref + " " + r.name
}

// assistantRootLists are the baseline's numbers, the allowance rows and the pending file's cutoff: the highest PR
// number there was the day the ratchet landed (0 when it has none), so a PR at or below it was open before then.
type assistantRootLists struct {
	baseline map[string]int
	rows     []assistantRootRow
	cutoff   int
}

var (
	assistantRootRef   = regexp.MustCompile(`^(?:[1-9][0-9]*|issue-[1-9][0-9]*)$`)
	assistantRootFile  = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.go$`)
	assistantRootIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	// assistantRootGrant names the issue comment where the owner granted the row (the lists' # starts a comment).
	assistantRootGrant = regexp.MustCompile(`^grant-[1-9][0-9]*-[1-9][0-9]*$`)
)

func parseRootBaseline(name, text string, keys []string) (map[string]int, []string) {
	counts := map[string]int{}
	var problems []string
	for _, line := range listLines(text) {
		f := strings.Fields(line)
		n, err := strconv.Atoi(f[len(f)-1])
		if len(f) != 2 || !slices.Contains(keys, f[0]) || err != nil || n < 0 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<key> <count>\" with one of the keys %s",
				name, line, strings.Join(keys, ", ")))
			continue
		}
		if _, dup := counts[f[0]]; dup {
			problems = append(problems, fmt.Sprintf("testdata/%s: %s is there twice", name, f[0]))
		}
		counts[f[0]] = n
	}
	for _, key := range keys {
		if _, ok := counts[key]; !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s has no %s line", name, key))
		}
	}
	return counts, problems
}

// parseAssistantRootLists reads the baseline's and the pending file's texts; problems are the lines that are not what
// they should be, as failures.
func parseAssistantRootLists(baselineText, pendingText string) (assistantRootLists, []string) {
	baseline, problems := parseRootBaseline(assistantRootBaseline, baselineText, assistantRootKeyNames())
	lists := assistantRootLists{baseline: baseline}
	seen := map[assistantRootRow]bool{}
	cutoffs := 0
	for _, line := range listLines(pendingText) {
		f := strings.Fields(line)
		if f[0] == "cutoff" {
			n, err := strconv.Atoi(f[len(f)-1])
			if cutoffs++; len(f) != 2 || err != nil || n <= 0 || cutoffs > 1 {
				problems = append(problems, fmt.Sprintf("testdata/%s: %q is not the one \"cutoff <PR number>\" line",
					assistantRootPending, line))
				continue
			}
			lists.cutoff = n
			continue
		}
		ok := (len(f) == 3 || len(f) == 4 && assistantRootGrant.MatchString(f[3])) &&
			slices.Contains(assistantRootNamed, f[0]) && assistantRootRef.MatchString(f[1])
		if ok {
			switch f[0] {
			case "src_files":
				ok = assistantRootFile.MatchString(f[2]) && !strings.HasSuffix(f[2], "_test.go")
			case "test_files":
				ok = assistantRootFile.MatchString(f[2]) && strings.HasSuffix(f[2], "_test.go")
			default:
				ok = assistantRootIdent.MatchString(f[2])
			}
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<key> <ref> <name>\": key one of %s, "+
				"ref a PR number or issue-N, name a file of that kind or a field name, then optionally a grant "+
				"(grant-<issue>-<comment id>)", assistantRootPending, line,
				strings.Join(assistantRootNamed, ", ")))
			continue
		}
		row := assistantRootRow{key: f[0], ref: f[1], name: f[2]}
		if len(f) == 4 {
			row.grant = f[3]
		}
		if seen[row] {
			problems = append(problems, fmt.Sprintf("testdata/%s lists %q twice", assistantRootPending, row))
		}
		seen[row] = true
		lists.rows = append(lists.rows, row)
	}
	return lists, problems
}

func assistantRootKeyNames() []string {
	names := make([]string, len(assistantRootKeys))
	for i, k := range assistantRootKeys {
		names[i] = k.key
	}
	return names
}

// rowNames are the distinct names the rows give key.
func (l assistantRootLists) rowNames(key string) []string {
	var out []string
	for _, r := range l.rows {
		if r.key == key && !slices.Contains(out, r.name) {
			out = append(out, r.name)
		}
	}
	return out
}

// limit is key's limit in tree: its baseline, plus one per distinct row name the tree has.
func (l assistantRootLists) limit(key string, tree assistantRootTree) (limit, admitted int) {
	for _, n := range l.rowNames(key) {
		if slices.Contains(tree.names[key], n) {
			admitted++
		}
	}
	return l.baseline[key] + admitted, admitted
}

// An assistantRootBase is the merge base with CI_BASE_SHA: its tree (the tree now with the files the change touched
// put back as they were there) and its lists, nil when it has none yet (the change that adds them).
type assistantRootBase struct {
	tree  assistantRootTree
	lists *assistantRootLists
}

// assistantRootVerdict is what the ratchet says of a tree.
type assistantRootVerdict struct {
	summary, notices, failures []string
}

// judgeAssistantRoot holds now to lists, and with a base to the merge base too: a hard count may not rise above its
// limit, nor above its count at the merge base plus the rows its new names took up. With the merge base's lists, a
// named baseline rises only by the landed rows that came off (a fold), another hard one not above the merge base's
// baseline or count, the cutoff stays, and a new row is only for a PR at or below the cutoff and a name the merge base
// lacks (granted on request in #7891).
func judgeAssistantRoot(now assistantRootTree, lists assistantRootLists, base *assistantRootBase) assistantRootVerdict {
	var v assistantRootVerdict
	for _, k := range assistantRootKeys {
		count, baseline := now.counts[k.key], lists.baseline[k.key]
		limit, admitted := lists.limit(k.key, now)
		line := fmt.Sprintf("%s %d (baseline %d", k.key, count, baseline)
		if admitted > 0 {
			line += fmt.Sprintf(" + %d allowances in the tree", admitted)
		}
		if base != nil {
			line += fmt.Sprintf("; %d at the merge base", base.tree.counts[k.key])
		}
		if k.mode == printedOnly {
			line += "; printed only"
		}
		v.summary = append(v.summary, line+")")
		if k.mode == printedOnly {
			if count > baseline {
				v.notices = append(v.notices, assistantRootMessage(k, fmt.Sprintf("internal/assistant has %d %s, %d above "+
					"its baseline %d (printed only until this count turns hard)", count, k.what, count-baseline, baseline)))
			}
			if count < baseline {
				v.notices = append(v.notices, fmt.Sprintf("%s is %d, under its baseline %d: %s lowers it", k.key,
					count, baseline, assistantRootLower))
			}
			continue
		}
		// The names the change added since the merge base that no row admits, and the rows it took up.
		var gained []string
		baseLimit := -1
		if base != nil {
			rowNames := lists.rowNames(k.key)
			took := 0
			for _, n := range now.names[k.key] {
				if slices.Contains(base.tree.names[k.key], n) {
					continue
				}
				if slices.Contains(rowNames, n) {
					took++
				} else {
					gained = append(gained, n)
				}
			}
			baseLimit = base.tree.counts[k.key] + took
		}
		if count > limit || baseLimit >= 0 && count > baseLimit {
			why := fmt.Sprintf("limit %d: baseline %d + %d allowances in the tree", limit, baseline, admitted)
			if baseLimit >= 0 {
				why += fmt.Sprintf("; %d at the merge base", base.tree.counts[k.key])
			}
			what := fmt.Sprintf("internal/assistant gained %s (%d %s, %s)", strings.Join(gained, ", "), count, k.what, why)
			switch {
			case len(gained) > 0:
			case count > limit:
				what = fmt.Sprintf("internal/assistant has %d %s, above its %s", count, k.what, why)
				if baseLimit < 0 {
					what += " (with CI_BASE_SHA set to the merge base, as check-fast's diff mode sets it, this names the new ones)"
				}
			default:
				// Within its limit but above the merge base's count (a line count, which names nothing): the change
				// added them, whatever room the baseline had left, so the message says that and not "above its limit".
				was := base.tree.counts[k.key]
				what = fmt.Sprintf("internal/assistant gained %d %s over the merge base's %d (%d now; limit %d: "+
					"baseline %d + %d allowances in the tree)", count-was, k.what, was, count, limit, baseline, admitted)
			}
			v.failures = append(v.failures, assistantRootMessage(k, what))
		}
		if count-admitted < baseline {
			v.notices = append(v.notices, fmt.Sprintf("%s is %d (%d allowances in the tree), under its baseline %d: "+
				"%s lowers it", k.key, count, admitted, baseline, assistantRootLower))
		}
		for _, n := range lists.rowNames(k.key) {
			if slices.Contains(now.names[k.key], n) {
				v.notices = append(v.notices, fmt.Sprintf("allowance %s %s is in the tree: once its PR has merged, "+
					"python3 scripts/test/assistant_root_pending.py fold --write takes it into the baseline", k.key, n))
			}
		}
	}
	if base == nil || base.lists == nil {
		return v
	}
	if lists.cutoff != base.lists.cutoff {
		v.failures = append(v.failures, assistantRootMessage(assistantRootKeys[0], fmt.Sprintf("testdata/%s moves its "+
			"cutoff from %d to %d: it is the day the ratchet landed and stays", assistantRootPending, base.lists.cutoff,
			lists.cutoff)))
	}
	for _, k := range assistantRootKeys {
		if k.mode != hardLimit {
			continue
		}
		cur, was := lists.baseline[k.key], base.lists.baseline[k.key]
		if !slices.Contains(assistantRootNamed, k.key) {
			// A count printed only at the merge base may have stood above its baseline there: turning it hard may set
			// the baseline up to that count, no further.
			if allowed := max(was, base.tree.counts[k.key]); cur > allowed {
				v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s raises %s to %d, "+
					"above the %d the merge base allows: the baseline only goes down", assistantRootBaseline, k.key, cur,
					allowed)))
			}
			continue
		}
		// A named baseline takes in only an allowance that landed: one more for each name whose rows all came off
		// and that the tree has (a fold).
		var folded []string
		rowNames := lists.rowNames(k.key)
		for _, n := range base.lists.rowNames(k.key) {
			if !slices.Contains(rowNames, n) && slices.Contains(now.names[k.key], n) {
				folded = append(folded, n)
			}
		}
		if cur-was > len(folded) {
			v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s raises %s from %d to %d, "+
				"but only %d allowances that landed came off testdata/%s (%s): the baseline only goes down, and takes "+
				"in a row only once its name is in the tree (python3 scripts/test/assistant_root_pending.py fold --write)",
				assistantRootBaseline, k.key, was, cur, len(folded), assistantRootPending, strings.Join(folded, ", "))))
		}
	}
	for _, r := range lists.rows {
		if slices.Contains(base.lists.rows, r) {
			continue
		}
		k, _ := assistantRootKeyOf(r.key)
		pr, err := strconv.Atoi(r.ref)
		switch {
		case r.grant != "":
			// The owner granted it in an issue comment: room after the cutoff, or for a name that landed before the
			// ratchet's rows caught it. Review checks the link.
			issue, comment, _ := strings.Cut(strings.TrimPrefix(r.grant, "grant-"), "-")
			v.notices = append(v.notices, fmt.Sprintf("new allowance %s: granted at "+
				"https://github.com/nwverse/persona/issues/%s#issuecomment-%s", r, issue, comment))
		case err != nil || lists.cutoff == 0 || pr > lists.cutoff:
			v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s adds the allowance %q, "+
				"which the merge base lacks: only a PR opened before the ratchet landed (numbered at most the cutoff %d) "+
				"may get a row, on request in #%d", assistantRootPending, r.String(), lists.cutoff, assistantRootIssue)))
		case slices.Contains(base.tree.names[r.key], r.name):
			v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s adds the allowance %q for "+
				"a name the merge base already has: a row is room for a name a PR adds", assistantRootPending,
				r.String())))
		default:
			v.notices = append(v.notices, fmt.Sprintf("new allowance %s: PR %s is at or below the cutoff %d; its "+
				"grant must be a comment on #%d, linked from the change", r, r.ref, lists.cutoff, assistantRootIssue))
		}
	}
	return v
}

// TestAssistantRootOnlyShrinks holds the root package to its baseline (judgeAssistantRoot). With
// ASSISTANT_ROOT_UPDATE set it first lowers the baseline to the counts now, never raising one.
func TestAssistantRootOnlyShrinks(t *testing.T) {
	dir := filepath.Join(serverDir, filepath.FromSlash(assistantRootPkg))
	now, err := measureAssistantRoot(readRootGoFiles(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if now.counts["src_files"] == 0 || now.counts["service_fields"] == 0 {
		t.Fatalf("counted nothing in %s: %v", dir, now.counts)
	}
	baselineText, pendingText := readTestdata(t, assistantRootBaseline), readTestdata(t, assistantRootPending)
	lists, problems := parseAssistantRootLists(baselineText, pendingText)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) > 0 {
		return
	}
	if os.Getenv(assistantRootUpdate) != "" {
		if lowered := lowerAssistantRoot(baselineText, lists, now); lowered != baselineText {
			if err := os.WriteFile(filepath.Join("testdata", assistantRootBaseline), []byte(lowered), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("lowered testdata/%s to the counts now", assistantRootBaseline)
			lists, _ = parseAssistantRootLists(lowered, pendingText)
		}
	}
	var base *assistantRootBase
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		base = assistantRootAt(t, mergeBase, dir)
	}
	reportAssistantRoot(t, judgeAssistantRoot(now, lists, base))
}

// reportAssistantRoot logs v's summary and notices and fails the test with each of its failures (RULE lines, which
// scripts/ci/merge_assistant_root.py reads).
func reportAssistantRoot(t *testing.T, v assistantRootVerdict) {
	t.Helper()
	t.Log("internal/assistant: " + strings.Join(v.summary, ", "))
	for _, n := range v.notices {
		t.Log("notice: " + n)
	}
	for _, f := range v.failures {
		t.Error(guardDiagnostic(t.Name(), f, "Move code and tests to the owning Assistant component"))
	}
}

// assistantRootMerge is for scripts/ci/merge_assistant_root.py, which has the base's copy of this ratchet count a
// merge, never the change's own: a change can edit this file or a helper it calls, or add an archguard file whose
// TestMain exits 0, and so pass its own growth. Given a directory, TestAssistantRootMerge reads two trees under it,
// base/ and merged/, each the root package's .go files (internal/assistant) and the ratchet's lists
// (internal/archguard/testdata) as that side has them, paths from server/, and holds merged to its lists and to base
// as its merge base, as TestAssistantRootOnlyShrinks does with CI_BASE_SHA set to the base. It writes nothing;
// without the flag it is skipped.
var assistantRootMerge = flag.String("assistant-root-merge", "",
	"count the merge under this directory, base/ and merged/, with this copy of the ratchet (scripts/ci/merge_assistant_root.py)")

func TestAssistantRootMerge(t *testing.T) {
	if *assistantRootMerge == "" {
		t.Skip("only with -assistant-root-merge (scripts/ci/merge_assistant_root.py)")
	}
	v, err := judgeAssistantRootMerge(*assistantRootMerge)
	if err != nil {
		t.Fatal(err)
	}
	reportAssistantRoot(t, v)
}

// judgeAssistantRootMerge is TestAssistantRootMerge's verdict on dir. The merged tree must have both lists, and the
// base's may lack them (the change that adds the ratchet is held to its own lists). A tree that does not parse, a list
// that does not read or a merged tree without them is an error, never a RULE line: the merge check refuses it instead
// of taking it for the base's own failure. A merged list's line whose key this copy does not know is skipped with a
// notice (assistantRootKnownLines).
func judgeAssistantRootMerge(dir string) (assistantRootVerdict, error) {
	var none assistantRootVerdict
	read := func(side string) (assistantRootTree, string, string, error) {
		root := filepath.Join(dir, side)
		files, err := rootGoFiles(filepath.Join(root, filepath.FromSlash(assistantRootPkg)))
		if err != nil {
			return assistantRootTree{}, "", "", err
		}
		tree, err := measureAssistantRoot(files)
		if err != nil {
			return tree, "", "", fmt.Errorf("the root package %s: %v", side, err)
		}
		text := func(name string) string {
			b, err := os.ReadFile(filepath.Join(root, "internal", "archguard", "testdata", name))
			if err != nil {
				return ""
			}
			return string(b)
		}
		return tree, text(assistantRootBaseline), text(assistantRootPending), nil
	}
	now, baselineText, pendingText, err := read("merged")
	if err != nil {
		return none, err
	}
	if now.counts["src_files"] == 0 || now.counts["service_fields"] == 0 {
		return none, fmt.Errorf("counted nothing in merged/%s: %v", assistantRootPkg, now.counts)
	}
	if baselineText == "" || pendingText == "" {
		return none, fmt.Errorf("the merge has no testdata/%s or testdata/%s (or an empty one): the ratchet's lists "+
			"stay while it does", assistantRootBaseline, assistantRootPending)
	}
	baselineText, skipped := assistantRootKnownLines(baselineText)
	pendingText, skippedRows := assistantRootKnownLines(pendingText)
	lists, problems := parseAssistantRootLists(baselineText, pendingText)
	if len(problems) > 0 {
		return none, fmt.Errorf("the merge's lists do not read: %s", strings.Join(problems, "; "))
	}
	then, baseBaseline, basePending, err := read("base")
	if err != nil {
		return none, err
	}
	base := &assistantRootBase{tree: then}
	if baseBaseline != "" {
		baseLists, problems := parseAssistantRootLists(baseBaseline, basePending)
		if len(problems) > 0 {
			return none, fmt.Errorf("the lists at the base do not read: %s", strings.Join(problems, "; "))
		}
		base.lists = &baseLists
	}
	v := judgeAssistantRoot(now, lists, base)
	for _, line := range append(skipped, skippedRows...) {
		v.notices = append(v.notices, fmt.Sprintf("the merge's lists have %q, a key this copy of the ratchet does not "+
			"know: skipped here, and judged by the merge's own copy once it lands", line))
	}
	return v, nil
}

// assistantRootUnknownKey is the shape of a key in the lists, known or not.
var assistantRootUnknownKey = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// assistantRootKnownLines is a merged list's text without the lines whose key this copy of the ratchet does not know
// ("<key> <count>" in the baseline, "<key> <ref> <name>" and a grant in the pending file), and those lines. The change
// that adds a key brings the code that judges it, which counts the merges after it lands; the base's copy judges its
// own keys, and still wants a line for each of them, so a renamed key or a moved list is refused until the code that
// reads it has landed.
func assistantRootKnownLines(text string) (string, []string) {
	var kept strings.Builder
	var skipped []string
	for _, raw := range strings.SplitAfter(text, "\n") {
		if f := strings.Fields(listLine(raw)); len(f) >= 2 && len(f) <= 4 && f[0] != "cutoff" &&
			assistantRootUnknownKey.MatchString(f[0]) {
			if _, known := assistantRootKeyOf(f[0]); !known {
				skipped = append(skipped, listLine(raw))
				continue
			}
		}
		kept.WriteString(raw)
	}
	return kept.String(), skipped
}

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var rootCountLine = regexp.MustCompile(`(?m)^([a-z_]+)([ \t]+)([0-9]+)`)

// lowerAssistantRoot is the baseline's text with each number lowered to its count now (a hard key's without the
// allowances in the tree), never raised; comments and layout stay.
func lowerAssistantRoot(text string, lists assistantRootLists, now assistantRootTree) string {
	counts := maps.Clone(now.counts)
	for _, k := range assistantRootKeys {
		if k.mode == hardLimit {
			_, admitted := lists.limit(k.key, now)
			counts[k.key] -= admitted
		}
	}
	return lowerRootCounts(text, counts)
}

func lowerRootCounts(text string, counts map[string]int) string {
	return rootCountLine.ReplaceAllStringFunc(text, func(m string) string {
		sub := rootCountLine.FindStringSubmatch(m)
		old, err := strconv.Atoi(sub[3])
		count := counts[sub[1]]
		if err != nil || count >= old {
			return m
		}
		n := strconv.Itoa(count)
		return sub[1] + sub[2] + n + strings.Repeat(" ", len(sub[3])-len(n))
	})
}

// rootFilesAt is the tree now with every .go file directly in the
// root package that the change touched since mergeBase (committed or not, untracked included) put back as it was
// there, so only the change's own files are read from git.
func rootFilesAt(t *testing.T, mergeBase, pkg string, files map[string][]byte) map[string][]byte {
	t.Helper()
	prefix := "server/" + pkg + "/"
	inRoot := func(path string) (string, bool) {
		name, ok := strings.CutPrefix(path, prefix)
		return name, ok && !strings.Contains(name, "/") && strings.HasSuffix(name, ".go")
	}
	// NUL-separated (-z): git quotes a name with a byte outside ASCII otherwise, and a name may hold a space.
	touched := strings.Split(domainGit(t, "diff", "--name-only", "--no-renames", "-z", mergeBase, "--",
		pkg), "\x00")
	untracked := strings.Split(domainGit(t, "ls-files", "--others", "--exclude-standard", "--full-name", "-z", "--",
		pkg), "\x00")
	var tracked []string
	for _, path := range touched {
		if _, ok := inRoot(path); ok {
			tracked = append(tracked, path)
		}
	}
	for _, path := range untracked {
		if name, ok := inRoot(path); ok {
			delete(files, name)
		}
	}
	blobs := gitBlobs(t, mergeBase, tracked)
	for _, path := range tracked {
		name, _ := inRoot(path)
		if text, ok := blobs[path]; ok {
			files[name] = []byte(text)
		} else {
			delete(files, name) // the change added it
		}
	}
	return files
}

func assistantRootAt(t *testing.T, mergeBase, dir string) *assistantRootBase {
	t.Helper()
	tree, err := measureAssistantRoot(rootFilesAt(t, mergeBase, assistantRootPkg, readRootGoFiles(t, dir)))
	if err != nil {
		t.Fatalf("the root package at the merge base %s: %v", mergeBase, err)
	}
	base := &assistantRootBase{tree: tree}
	baselineText, ok := testdataAtBase(t, mergeBase, assistantRootBaseline)
	if !ok {
		return base // the change that adds the ratchet is held to its own lists
	}
	pendingText, _ := testdataAtBase(t, mergeBase, assistantRootPending)
	lists, problems := parseAssistantRootLists(baselineText, pendingText)
	if len(problems) > 0 {
		t.Fatalf("the lists at the merge base %s do not read: %s", mergeBase, strings.Join(problems, "; "))
	}
	base.lists = &lists
	return base
}

// assistantRootNames is for scripts/test/assistant_root_pending.py, which needs the names the ratchet counts in other
// trees (an open PR's head and its merge base) read exactly as the ratchet reads them. Given a directory,
// TestAssistantRootNames reads each directory under it as the root package's files and writes the names to
// <dir>/<name>.names, "<key> <name>" per line, the server's own to <dir>/self.names, and the server's counts to
// <dir>/self.counts, "<key> <count>" per line. A type a tree's files lack is read from the server's own root package,
// so a tree may be only the files a PR touched. It checks nothing; without the flag it is skipped.
var assistantRootNames = flag.String("assistant-root-names", "",
	"write the names the assistant root ratchet counts in each tree under this directory (scripts/test/assistant_root_pending.py)")

func TestAssistantRootNames(t *testing.T) {
	dir := *assistantRootNames
	if dir == "" {
		t.Skip("only with -assistant-root-names (scripts/test/assistant_root_pending.py)")
	}
	write := func(name string, tree assistantRootTree) {
		t.Helper()
		var b strings.Builder
		for _, key := range assistantRootNamed {
			for _, n := range tree.names[key] {
				b.WriteString(key + " " + n + "\n")
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name+".names"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	self, selfTypes, err := measureAssistantRootWith(readRootGoFiles(t, filepath.Join(serverDir,
		filepath.FromSlash(assistantRootPkg))), nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tree, _, err := measureAssistantRootWith(readRootGoFiles(t, filepath.Join(dir, e.Name())), selfTypes)
		if err != nil {
			t.Logf("%s: %v", e.Name(), err)
			continue
		}
		write(e.Name(), tree)
	}
	write("self", self)
	var counts strings.Builder
	for _, k := range assistantRootKeys {
		counts.WriteString(k.key + " " + strconv.Itoa(self.counts[k.key]) + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "self.counts"), []byte(counts.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
