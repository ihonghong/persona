package linktray

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// allActionIDs is every action the catalog can project, including the menu-only open-panel entry.
var allActionIDs = []string{
	ActPanel, ActReconnect, ActPair, ActRename, ActInstall, ActRestart,
	ActLogs, ActAutostart, ActQuit,
}

// TestMenuProjectsTheSameCatalogAsThePanel is the positive consistency check: for every sample state and every
// language, the native menu model and the panel's View.Actions are two projections of one catalog with identical
// labels, disabled and checked state.
func TestMenuProjectsTheSameCatalogAsThePanel(t *testing.T) {
	for _, l := range i18n.Langs {
		for _, sample := range Samples(now) {
			s := sample.Snapshot
			v := Build(l, s)
			rows := menuModel(l, s)
			if problems := menuConsistencyProblems(v.Actions, rows); len(problems) > 0 {
				t.Errorf("%s/%s: menu/panel drift: %s", l, sample.Name, strings.Join(problems, "; "))
			}
			// The action rows occur in the catalog order, with the menu-only open entry first.
			var got []string
			for _, r := range rows {
				if r.Kind == menuAction {
					got = append(got, r.ID)
				}
			}
			want := append([]string{ActPanel}, actionIDs(v.Actions)...)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%s/%s: menu order %v, want %v", l, sample.Name, got, want)
			}
		}
	}
}

// TestMenuStructuralInvariants checks the header, separators and grouping on every state: one state header, no
// duplicated action, and separators only between the three groups (never leading, trailing or doubled).
func TestMenuStructuralInvariants(t *testing.T) {
	for _, sample := range Samples(now) {
		rows := menuModel(i18n.En, sample.Snapshot)
		if len(rows) < 2 || rows[0].Kind != menuHeader || !strings.HasPrefix(rows[0].Label, "Persona Link · ") {
			t.Fatalf("%s: first row must be the state header: %+v", sample.Name, rows[0])
		}
		seen := map[string]bool{}
		var prev int
		havePrev := false
		sep := 0
		for i, r := range rows {
			switch r.Kind {
			case menuAction:
				if seen[r.ID] {
					t.Errorf("%s: duplicate action %s", sample.Name, r.ID)
				}
				seen[r.ID] = true
				g := menuGroupOf[r.ID]
				if havePrev && g < prev {
					t.Errorf("%s: action %s moved backward across groups", sample.Name, r.ID)
				}
				prev, havePrev = g, true
			case menuSeparator:
				sep++
				// The header's own divider is the separator at index 1; two separators in a row are a gap.
				if i == 0 || rows[i-1].Kind == menuSeparator {
					t.Errorf("%s: adjacent or leading separator at %d", sample.Name, i)
				}
			}
		}
		if rows[1].Kind != menuSeparator {
			t.Errorf("%s: the header must be followed by a divider", sample.Name)
		}
		if rows[len(rows)-1].Kind == menuSeparator {
			t.Errorf("%s: trailing separator", sample.Name)
		}
		// One header divider plus at most the two inter-group dividers.
		if sep > 3 {
			t.Errorf("%s: more than three separators: %d", sample.Name, sep)
		}
	}
}

// TestMenuConsistencyCatchesDrift is the negative half: each mutation of one projection must be reported.
func TestMenuConsistencyCatchesDrift(t *testing.T) {
	s := Samples(now)[0].Snapshot
	actions := catalogActions(i18n.En, s, LookOf(s))
	rows := menuModel(i18n.En, s)
	if problems := menuConsistencyProblems(actions, rows); len(problems) != 0 {
		t.Fatalf("clean projection reported %v", problems)
	}

	cases := []struct {
		name string
		mut  func([]Action, []menuRow) ([]Action, []menuRow)
		want string
	}{
		{"missing catalog action in menu", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, filterRows(r, ActLogs)
		}, "menu missing catalog action open_logs"},
		{"menu label drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActQuit {
					r[i].Label = "Exit"
				}
			}
			return a, r
		}, "quit: menu label differs"},
		{"menu disabled drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActReconnect {
					r[i].Disabled = !r[i].Disabled
				}
			}
			return a, r
		}, "reconnect: menu disabled state differs"},
		{"menu checked drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActAutostart {
					r[i].Checked = !r[i].Checked
				}
			}
			return a, r
		}, "autostart: menu checked state differs"},
		{"unknown menu action", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, append(r, menuRow{Kind: menuAction, ID: "mystery", Label: "Mystery"})
		}, "menu has action mystery absent"},
		{"duplicate menu action", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, append(r, menuRow{Kind: menuAction, ID: ActQuit, Label: "Quit"})
		}, "duplicate menu action quit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, r := c.mut(cloneActions(actions), cloneRows(rows))
			problems := menuConsistencyProblems(a, r)
			if !containsAny(problems, c.want) {
				t.Fatalf("expected a problem containing %q, got %v", c.want, problems)
			}
		})
	}
}

// TestWebView2FreeMenuKeepsEveryEssentialControl proves the native menu — the surface that works with no WebView2 —
// always carries pairing entry, status, reconnect, recovery and quit, with the right availability. It is the
// Linux-runnable stand-in for the Windows fallback path.
func TestWebView2FreeMenuKeepsEveryEssentialControl(t *testing.T) {
	critical := []struct {
		name string
		s    Snapshot
		// mustContain are the action ids that must be reachable in this state.
		mustContain []string
	}{
		{
			name:        "never paired, no service",
			s:           Snapshot{Now: now},
			mustContain: []string{ActPair, ActInstall, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "unpaired with service",
			s:           Snapshot{Now: now, Task: Task{Installed: true}},
			mustContain: []string{ActPair, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "paired but link down",
			s:           Snapshot{Now: now, Config: paired(), Task: Task{Installed: true, State: "Ready"}},
			mustContain: []string{ActPair, ActReconnect, ActRestart, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "node missing while connected",
			s:           running(link.Status{State: "connected", Node: "offline"}),
			mustContain: []string{ActPair, ActReconnect, ActRestart, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "service missing",
			s:           Snapshot{Now: now, Config: paired()},
			mustContain: []string{ActPair, ActInstall, ActLogs, ActAutostart, ActQuit},
		},
	}
	for _, c := range critical {
		t.Run(c.name, func(t *testing.T) {
			rows := menuModel(i18n.En, c.s)
			ids := map[string]menuRow{}
			for _, r := range rows {
				if r.Kind == menuAction {
					ids[r.ID] = r
				}
			}
			for _, id := range c.mustContain {
				r, ok := ids[id]
				if !ok {
					t.Errorf("no native menu entry for essential action %s", id)
					continue
				}
				if r.Kind != menuAction || r.Label == "" {
					t.Errorf("%s: empty/invalid row %+v", id, r)
				}
			}
			// Quit and pair are always available; reconnect mirrors the catalog's availability.
			if ids[ActQuit].Disabled || ids[ActPair].Disabled {
				t.Errorf("quit and pair must always be enabled: %+v %+v", ids[ActQuit], ids[ActPair])
			}
		})
	}
}

// TestWebViewRoutingClassifiesNativeAndEmbeddedActions checks which controls run without a browser and which need
// the embedded page. The native recovery/control set must be WebView-independent.
func TestWebViewRoutingClassifiesNativeAndEmbeddedActions(t *testing.T) {
	native := []string{ActReconnect, ActRestart, ActInstall, ActLogs, ActAutostart, ActQuit}
	for _, id := range native {
		if requiresWebView(id) {
			t.Errorf("%s must run from the native menu without WebView2", id)
		}
		if g, ok := menuGroupOf[id]; !ok || g < menuGroupConnect || g > menuGroupSystem {
			t.Errorf("%s has no valid menu group", id)
		}
	}
	for _, id := range []string{ActPanel, ActPair, ActRename} {
		if !requiresWebView(id) {
			t.Errorf("%s opens an embedded page and must be marked WebView-required", id)
		}
	}
}

// TestWebViewFallbackTextIsTranslated ensures the non-silent prompts are real localized copy in every language. The
// missing-runtime and present-runtime/init-failure cases must stay distinct so the latter never tells the user to
// install a runtime they already have.
func TestWebViewFallbackTextIsTranslated(t *testing.T) {
	for _, l := range i18n.Langs {
		for name, text := range map[string]string{
			"missing": webViewFallbackText(l),
			"failed":  webViewOpenFailedText(l),
		} {
			if text == "" || strings.HasPrefix(text, "link-tray.") {
				t.Errorf("%s/%s: untranslated fallback %q", l, name, text)
			}
		}
		if webViewFallbackText(l) == webViewOpenFailedText(l) {
			t.Errorf("%s: missing-runtime and init-failure copy must differ", l)
		}
	}
}

// TestCatalogDefinitionsAreComplete makes sure every action the catalog can emit has a menu group and a stable id,
// and that the panel's special-cased ids in panel.js all belong to the catalog.
func TestCatalogDefinitionsAreComplete(t *testing.T) {
	declared := map[string]bool{}
	for _, id := range allActionIDs {
		declared[id] = true
		if _, ok := menuGroupOf[id]; !ok {
			t.Errorf("action %s has no menu group", id)
		}
	}
	// Every id the catalog emits across all states is declared.
	for _, sample := range Samples(now) {
		for _, a := range catalogActions(i18n.En, sample.Snapshot, LookOf(sample.Snapshot)) {
			if !declared[a.ID] {
				t.Errorf("catalog emits undeclared action %s", a.ID)
			}
			if a.Label == "" || a.Icon == "" {
				t.Errorf("action %s needs label and icon", a.ID)
			}
		}
	}
	// panel.js branches on these ids for presentation; they must stay catalog actions.
	src, err := web.ReadFile("web/panel.js")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`a\.id === "([a-z_]+)"`)
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		if !declared[m[1]] {
			t.Errorf("panel.js special-cases %q but the catalog does not declare it", m[1])
		}
	}
}

// TestCatalogMatchesExistingPanelShapes guards the wire shape the panel relies on: autostart is a switch and quit keeps
// its hint. These are the fields panel.js branches on.
func TestCatalogMatchesExistingPanelShapes(t *testing.T) {
	s := running(link.Status{State: "connected"})
	s.Autostart = true
	v := Build(i18n.En, s)
	auto := action(v, ActAutostart)
	if auto.Checked == nil || !*auto.Checked {
		t.Fatalf("autostart must project an on switch: %+v", auto)
	}
	quit := action(v, ActQuit)
	if quit.Hint == "" {
		t.Fatal("quit must keep its hint")
	}
}

func actionIDs(actions []Action) []string {
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.ID)
	}
	return out
}

func filterRows(rows []menuRow, drop string) []menuRow {
	out := rows[:0]
	for _, r := range rows {
		if r.Kind == menuAction && r.ID == drop {
			continue
		}
		out = append(out, r)
	}
	return out
}

func cloneActions(in []Action) []Action {
	out := make([]Action, len(in))
	copy(out, in)
	return out
}

func cloneRows(in []menuRow) []menuRow {
	out := make([]menuRow, len(in))
	copy(out, in)
	return out
}

func containsAny(problems []string, want string) bool {
	for _, p := range problems {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}

// TestWindowsActionDispatchCoversEveryAction is the source-level exhaustiveness guard for the
// Windows Link action dispatch. tray_panel_windows.go carries //go:build windows, so its
// `switch id` is never compiled or run on Linux; parsing the source here is what catches a
// catalog action that is added without a Win32 handler. The switch cases must be exactly
// allActionIDs: every catalog action is handled and no case handles an unknown id.
func TestWindowsActionDispatchCoversEveryAction(t *testing.T) {
	panelSrc, err := os.ReadFile(filepath.Join(".", "tray_panel_windows.go"))
	if err != nil {
		t.Fatal(err)
	}
	modelSrc, err := os.ReadFile(filepath.Join(".", "model.go"))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := actionDispatchCases(string(panelSrc))
	if err != nil {
		t.Fatalf("parse tray_panel_windows.go: %v", err)
	}
	constValue, err := actionConstValues(string(modelSrc))
	if err != nil {
		t.Fatalf("parse model.go: %v", err)
	}
	if problems := dispatchCoverageProblems(cases, constValue, allActionIDs); len(problems) > 0 {
		t.Fatalf("Windows action dispatch is not exhaustive:\n  %s", strings.Join(problems, "\n  "))
	}
}

// TestWindowsActionDispatchCoverageCatchesDrift is the negative half: synthetic dispatch
// switch sources that drop a case, invent one, or use an expression the checker cannot
// resolve must be reported, proving the guard detects the drift instead of passing vacuously.
func TestWindowsActionDispatchCoverageCatchesDrift(t *testing.T) {
	constValue := map[string]string{ActReconnect: ActReconnect, ActQuit: ActQuit}
	want := []string{ActReconnect, ActQuit}
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "missing case",
			src: `package linktray

func (a *app) action(id string, on bool, done func(error, string)) {
	switch id {
	case ActReconnect:
		a.host.Reconnect()
	}
}
`,
			want: `no case for action "quit"`,
		},
		{
			name: "unknown act constant",
			src: `package linktray

func (a *app) action(id string, on bool, done func(error, string)) {
	switch id {
	case ActReconnect:
		a.host.Reconnect()
	case ActQuit:
		a.quit()
	case ActBogus:
		a.host.Bogus()
	}
}
`,
			want: "ActBogus",
		},
		{
			name: "string literal case",
			src: `package linktray

func (a *app) action(id string, on bool, done func(error, string)) {
	switch id {
	case ActReconnect:
		a.host.Reconnect()
	case ActQuit:
		a.quit()
	case "mystery":
		a.host.Mystery()
	}
}
`,
			want: `"mystery"`,
		},
		{
			name: "non-action alias",
			src: `package linktray

func (a *app) action(id string, on bool, done func(error, string)) {
	switch id {
	case ActReconnect:
		a.host.Reconnect()
	case ActQuit:
		a.quit()
	case someAlias:
		a.host.Alias()
	}
}
`,
			want: "someAlias",
		},
		{
			name: "unsupported selector expression",
			src: `package linktray

func (a *app) action(id string, on bool, done func(error, string)) {
	switch id {
	case ActReconnect:
		a.host.Reconnect()
	case ActQuit:
		a.quit()
	case other.ActX:
		a.host.Other()
	}
}
`,
			want: "unsupported dispatch case expression",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := actionDispatchCases(tc.src)
			if err != nil {
				t.Fatalf("parse synthetic switch: %v", err)
			}
			if problems := dispatchCoverageProblems(parsed, constValue, want); !containsAny(problems, tc.want) {
				t.Fatalf("expected a problem containing %q, got %v", tc.want, problems)
			}
		})
	}
}

// dispatchCase is one expression of a case clause in the action dispatch switch. Every
// expression is accounted for: a bare identifier resolves through the Act constants, a
// string literal is an action id directly, and any other form is reported as unsupported
// rather than silently skipped.
type dispatchCase struct {
	ident   string // bare constant identifier (e.g. ActQuit); empty unless the expression is an identifier
	literal string // unquoted string literal value; empty unless the expression is a string literal
	line    int    // source line, for diagnostics on unsupported forms
}

// actionDispatchCases parses src and returns every case expression in the action dispatch
// switch (`switch id` inside (*app).action). It scans source because the file is
// Windows-only and cannot be exercised on Linux.
func actionDispatchCases(src string) ([]dispatchCase, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tray_panel_windows.go", src, 0)
	if err != nil {
		return nil, err
	}
	var cases []dispatchCase
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "action" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			tag, ok := sw.Tag.(*ast.Ident)
			if !ok || tag.Name != "id" {
				return true
			}
			for _, stmt := range sw.Body.List {
				cc, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expr := range cc.List {
					dc := dispatchCase{line: fset.Position(expr.Pos()).Line}
					switch e := expr.(type) {
					case *ast.Ident:
						dc.ident = e.Name
					case *ast.BasicLit:
						if e.Kind == token.STRING {
							if value, err := strconv.Unquote(e.Value); err == nil {
								dc.literal = value
							}
						}
					}
					cases = append(cases, dc)
				}
			}
			return true
		})
	}
	return cases, nil
}

// actionConstValues reads the Act* action id constants declared in model.go and returns their
// name-to-string-value mapping, so source case names can be compared with allActionIDs.
func actionConstValues(src string) (map[string]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "model.go", src, 0)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Act") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				values[name.Name] = value
			}
		}
	}
	return values, nil
}

// dispatchCoverageProblems compares every case expression extracted from the dispatch
// switch with the catalog action ids. It reports every wanted action the switch does not
// handle, every case that does not map to a wanted id, and every expression form the check
// cannot resolve; an empty slice means exact one-to-one coverage.
func dispatchCoverageProblems(cases []dispatchCase, constValue map[string]string, want []string) []string {
	var problems []string
	wanted := make(map[string]bool, len(want))
	for _, id := range want {
		wanted[id] = true
	}
	handled := map[string]bool{}
	for _, c := range cases {
		switch {
		case c.ident != "":
			id, ok := constValue[c.ident]
			if !ok {
				problems = append(problems, fmt.Sprintf("dispatch case %s is not a declared action constant", c.ident))
				continue
			}
			if !wanted[id] {
				problems = append(problems, fmt.Sprintf("dispatch case %s handles %q, which is absent from allActionIDs", c.ident, id))
			}
			handled[id] = true
		case c.literal != "":
			if !wanted[c.literal] {
				problems = append(problems, fmt.Sprintf("dispatch case %q is absent from allActionIDs", c.literal))
			}
			handled[c.literal] = true
		default:
			problems = append(problems, fmt.Sprintf("unsupported dispatch case expression at line %d; use an Act action constant or a plain action id", c.line))
		}
	}
	for _, id := range want {
		if !handled[id] {
			problems = append(problems, fmt.Sprintf("dispatch switch has no case for action %q", id))
		}
	}
	return problems
}
