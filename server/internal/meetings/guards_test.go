package meetings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The checks below read this package's code: every action on a provider passes gate at the moment it acts, only a
// revocation and its bookkeeping see what is revoked, no write's answer is dropped (a sweep stops at one that failed),
// and a sweep's loop that writes stops at a failed write. A new action, a new unscoped read or a new write that does
// not follow them fails here. They read names, not types: the Service is its receiver and whatever is assigned from it
// (or from a sweep's sw.s), and a provider's method is looked for wherever it is called, and taken as a value from a
// provider (a bound's p).

// sourceFuncs parses the package's non-test files and gives each function with its name and receiver type.
func sourceFuncs(t *testing.T) (*token.FileSet, []sourceFunc) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []sourceFunc
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			recv, recvName := "", ""
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				typ := fn.Recv.List[0].Type
				if star, ok := typ.(*ast.StarExpr); ok {
					typ = star.X
				}
				if id, ok := typ.(*ast.Ident); ok {
					recv = id.Name
				}
				if names := fn.Recv.List[0].Names; len(names) == 1 {
					recvName = names[0].Name
				}
			}
			out = append(out, sourceFunc{name: fn.Name.Name, recv: recv, decl: fn, svc: services(fn, recv, recvName)})
		}
	}
	return fset, out
}

type sourceFunc struct {
	name, recv string
	decl       *ast.FuncDecl
	svc        map[string]bool // the names the Service goes by in it
}

// key is the function as the allowlists name it: Type.name, or name.
func (f sourceFunc) key() string {
	if f.recv == "" {
		return f.name
	}
	return f.recv + "." + f.name
}

// services are the names the Service goes by in fn: its receiver when it is the Service's, and every name assigned
// the Service (s := sw.s, svc := s), whatever it is called.
func services(fn *ast.FuncDecl, recv, recvName string) map[string]bool {
	out := map[string]bool{}
	if recv == "Service" && recvName != "" {
		out[recvName] = true
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok || len(a.Lhs) != len(a.Rhs) {
				return true
			}
			for i, rhs := range a.Rhs {
				id, ok := a.Lhs[i].(*ast.Ident)
				if !ok || id.Name == "_" || out[id.Name] || !isService(rhs, out) {
					continue
				}
				out[id.Name], changed = true, true
			}
			return true
		})
	}
	return out
}

// isService reports whether e is the Service: one of names, or a sweep's sw.s.
func isService(e ast.Expr, names map[string]bool) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return names[x.Name]
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && id.Name == "sw" && x.Sel.Name == "s"
	case *ast.ParenExpr:
		return isService(x.X, names)
	}
	return false
}

// calls are the calls in f's body whose callee is a selector named one of names, with the node that holds each.
func calls(f *ast.FuncDecl, names ...string) []callAt {
	var out []callAt
	var stack []ast.Node
	ast.Inspect(f.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
				for _, name := range names {
					if sel.Sel.Name == name {
						var parent ast.Node
						if len(stack) > 0 {
							parent = stack[len(stack)-1]
						}
						out = append(out, callAt{call: c, sel: sel, parent: parent})
					}
				}
			}
		}
		stack = append(stack, n)
		return true
	})
	return out
}

type callAt struct {
	call   *ast.CallExpr
	sel    *ast.SelectorExpr
	parent ast.Node
}

// onService reports whether the call's receiver is the Service itself in f (s.Join is the owner's route, not a
// provider's).
func (c callAt) onService(f sourceFunc) bool { return isService(c.sel.X, f.svc) }

// named are the selectors in f's body named one of names, called or not (a method value: fn := s.kept).
func named(f *ast.FuncDecl, names ...string) []*ast.SelectorExpr {
	var out []*ast.SelectorExpr
	ast.Inspect(f.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(names, sel.Sel.Name) {
			out = append(out, sel)
		}
		return true
	})
	return out
}

// providerUses are the uses in f's body of a provider's methods named one of names: every call of one, and every one
// taken as a value from a provider (fn := b.p.Join; a hold's Join field is not one).
func providerUses(f *ast.FuncDecl, names ...string) []*ast.SelectorExpr {
	called := map[*ast.SelectorExpr]bool{}
	for _, c := range calls(f, names...) {
		called[c.sel] = true
	}
	var out []*ast.SelectorExpr
	for _, sel := range named(f, names...) {
		if x, ok := sel.X.(*ast.SelectorExpr); called[sel] || (ok && x.Sel.Name == "p") {
			out = append(out, sel)
		}
	}
	return out
}

// Every ask to join, word to the owner and stop of a wait goes to a provider through gate, at that moment: askJoin,
// tellOwner and stopHeld. A stop kept for a join that was let go names its own join (any generation: stopping a
// revoked one is what revoking is), and the owner's stop names the join they see.
func TestEveryProviderActionPassesTheGate(t *testing.T) {
	gated := map[string]bool{"askJoin": true, "tellOwner": true, "stopHeld": true}
	byID := map[string]string{
		"stopNow":  "a stop names the join it stops by that join's own id",
		"StopJoin": "the owner's stop of the join they name",
	}
	fset, funcs := sourceFuncs(t)
	seen := 0
	for _, f := range funcs {
		for _, sel := range providerUses(f.decl, "Join", "TellOwner", "StopJoin") {
			if isService(sel.X, f.svc) {
				continue
			}
			seen++
			pos := fset.Position(sel.Pos())
			switch {
			case gated[f.name] && f.recv == "Service":
				gate := calls(f.decl, "gate")
				if len(gate) == 0 || gate[0].call.Pos() > sel.Pos() {
					t.Errorf("%s: %s asks the provider (%s) before gate", pos, f.name, sel.Sel.Name)
				}
			case byID[f.name] != "" && f.recv == "Service" && sel.Sel.Name == "StopJoin":
			default:
				t.Errorf("%s: %s asks the provider (%s) without gate; go through askJoin, tellOwner or stopHeld", pos, f.name, sel.Sel.Name)
			}
		}
	}
	if seen < 4 {
		t.Fatalf("found %d provider actions: the check looks at nothing", seen)
	}
}

// Only a revocation and the bookkeeping of what was let go or told see the whole state (kept, commitAll): every other
// change and decision is scoped to what the providers' bindings allow at that moment. Nothing goes around them: the
// write under both is commit's and commitAll's only, and the state itself (s.st) is the store's.
func TestOnlyARevocationSeesWhatIsRevoked(t *testing.T) {
	allowed := map[string]string{
		"Service.revoke":        "drops what the binding revokes",
		"sweep.revocations":     "looks for what is revoked",
		"Service.letHoldGo":     "lets the hold go, a revoked one too",
		"sweep.holdState":       "lets a revoked hold go before anything is decided",
		"Service.releaseIfFree": "lets a revoked hold go before a join now",
		"sweep.tell":            "drops the notices revoked, never telling them",
		"Service.snapshotWith":  "scopes it",
	}
	store := map[string]string{
		"Service.commit":    "the scoped write",
		"Service.commitAll": "the whole write",
		"Service.write":     "keeps what a commit made",
		"Service.ready":     "the first read",
		"Service.kept":      "the whole read",
	}
	fset, funcs := sourceFuncs(t)
	seen, st := 0, 0
	for _, f := range funcs {
		for _, sel := range named(f.decl, "kept", "commitAll", "write") {
			if !isService(sel.X, f.svc) {
				continue
			}
			seen++
			switch name := sel.Sel.Name; {
			case name == "write" && f.key() != "Service.commit" && f.key() != "Service.commitAll":
				t.Errorf("%s: %s writes around commit and commitAll", fset.Position(sel.Pos()), f.key())
			case name != "write" && allowed[f.key()] == "":
				t.Errorf("%s: %s reads or writes the whole state (%s): use snapshot and commit, scoped", fset.Position(sel.Pos()), f.key(), name)
			}
		}
		for _, sel := range named(f.decl, "st") {
			if !isService(sel.X, f.svc) {
				continue
			}
			st++
			if store[f.key()] == "" {
				t.Errorf("%s: %s reads or writes the state itself (s.st): use snapshot and commit", fset.Position(sel.Pos()), f.key())
			}
		}
	}
	if seen == 0 || st == 0 {
		t.Fatal("no whole-state read was found: the check looks at nothing")
	}
}

// writes are the Service's methods that write the bookings.
var writes = []string{"write", "commit", "commitAll", "letHoldGo", "letRevokedGo", "setHold", "giveUp", "settle",
	"gotInWhileStopping", "stopNow", "Revoke", "revoke"}

// No write's answer is dropped, and in a sweep each goes to wrote, which stops the sweep at one that failed: directly,
// or through a variable that is given to wrote before it is assigned again. A revocation that cannot be kept stays
// pending instead (its provider blocked) and is tried again by the next sweeps.
func TestASweepLooksAtEveryWrite(t *testing.T) {
	fset, funcs := sourceFuncs(t)
	seen := 0
	for _, f := range funcs {
		for _, c := range calls(f.decl, writes...) {
			if !c.onService(f) {
				continue
			}
			seen++
			pos := fset.Position(c.call.Pos())
			name := c.sel.Sel.Name
			if f.key() == "sweep.revocations" && name == "revoke" {
				continue // kept pending when it fails
			}
			switch p := c.parent.(type) {
			case *ast.ExprStmt:
				t.Errorf("%s: %s drops the answer of %s", pos, f.name, name)
				continue
			case *ast.AssignStmt:
				if id, ok := p.Lhs[len(p.Lhs)-1].(*ast.Ident); ok && id.Name == "_" { // the error, last
					t.Errorf("%s: %s drops the answer of %s", pos, f.name, name)
					continue
				}
			}
			if f.recv != "sweep" {
				continue
			}
			ok := false
			switch p := c.parent.(type) {
			case *ast.CallExpr:
				if sel, isSel := p.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "wrote" {
					ok = true
				}
			case *ast.AssignStmt:
				if id, isID := p.Lhs[len(p.Lhs)-1].(*ast.Ident); isID && toWroteBeforeReassigned(f.decl, id.Name, p) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s: sweep step %s does not give the answer of %s to wrote", pos, f.name, name)
			}
		}
	}
	if seen < 20 {
		t.Fatalf("found %d writes: the check looks at nothing", seen)
	}
}

// toWroteBeforeReassigned reports whether variable name, assigned a write's answer by assign, is given to wrote after
// it and before name is assigned again.
func toWroteBeforeReassigned(f *ast.FuncDecl, name string, assign *ast.AssignStmt) bool {
	next := token.Pos(-1)
	ast.Inspect(f.Body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || a.Pos() <= assign.Pos() {
			return true
		}
		for _, l := range a.Lhs {
			if id, ok := l.(*ast.Ident); ok && id.Name == name && (next < 0 || a.Pos() < next) {
				next = a.Pos()
			}
		}
		return true
	})
	for _, c := range calls(f, "wrote") {
		if c.call.Pos() <= assign.End() || (next >= 0 && c.call.Pos() >= next) {
			continue
		}
		for _, a := range c.call.Args {
			if id, ok := a.(*ast.Ident); ok && id.Name == name {
				return true
			}
		}
	}
	return false
}

// A sweep stops at the write that failed also inside a step: every loop of a sweep step that writes through wrote (or
// through a step that does) looks at sw.failed before its first such write in each turn, so nothing after a failed
// write is decided or kept in that sweep (followUps once went on with its next reads and their writes).
func TestASweepStopsInsideItsLoops(t *testing.T) {
	fset, funcs := sourceFuncs(t)
	steps := map[string]*ast.FuncDecl{}
	for _, f := range funcs {
		if f.recv == "sweep" {
			steps[f.name] = f.decl
		}
	}
	// writing: the steps that call wrote, or a step that does.
	writing := map[string]bool{"wrote": true}
	for changed := true; changed; {
		changed = false
		for name, decl := range steps {
			if !writing[name] && len(stepCalls(decl.Body, writing)) > 0 {
				writing[name], changed = true, true
			}
		}
	}
	loops := 0
	for name, decl := range steps {
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch l := n.(type) {
			case *ast.ForStmt:
				body = l.Body
			case *ast.RangeStmt:
				body = l.Body
			case *ast.FuncLit:
				return false // a commit's change writes nothing itself
			default:
				return true
			}
			w := stepCalls(body, writing)
			if len(w) == 0 {
				return true
			}
			loops++
			looked := false
			ast.Inspect(body, func(m ast.Node) bool {
				if sel, ok := m.(*ast.SelectorExpr); ok && sel.Sel.Name == "failed" && sel.Pos() < w[0].Pos() {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "sw" {
						looked = true
					}
				}
				return true
			})
			if !looked {
				t.Errorf("%s: a loop of sweep step %s writes (%s) without looking at sw.failed first", fset.Position(n.Pos()), name,
					w[0].Fun.(*ast.SelectorExpr).Sel.Name)
			}
			return true
		})
	}
	if loops < 3 {
		t.Fatalf("found %d loops that write: the check looks at nothing", loops)
	}
}

// stepCalls are the calls in n, outside a commit's change, to sw's methods named in names.
func stepCalls(n ast.Node, names map[string]bool) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(n, func(m ast.Node) bool {
		if _, ok := m.(*ast.FuncLit); ok {
			return false
		}
		c, ok := m.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok && names[sel.Sel.Name] {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "sw" {
				out = append(out, c)
			}
		}
		return true
	})
	return out
}

// What a revocation revokes only it drops: every hold let go because its provider's joining revokes it (a condition
// that asks revoked) is let go through letRevokedGo, which leaves it to a pending revocation (revoking) and lets it go
// itself only when none is pending. A join now that finds the assistant held once let one go around the revocation's
// backoff, writing on every call while the store could not be written.
func TestOnlyAPendingRevocationDropsWhatItRevokes(t *testing.T) {
	fset, funcs := sourceFuncs(t)
	seen := 0
	for _, f := range funcs {
		if f.key() == "Service.letRevokedGo" {
			revoking, letGo := calls(f.decl, "revoking"), calls(f.decl, "letHoldGo")
			if len(revoking) == 0 || len(letGo) == 0 || revoking[0].call.Pos() > letGo[0].call.Pos() {
				t.Errorf("%s: letRevokedGo lets the hold go before asking whether its revocation is pending", fset.Position(f.decl.Pos()))
			}
			continue
		}
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			var cond []ast.Expr
			var body []ast.Stmt
			switch x := n.(type) {
			case *ast.IfStmt:
				cond, body = []ast.Expr{x.Cond}, x.Body.List
			case *ast.CaseClause:
				cond, body = x.List, x.Body
			default:
				return true
			}
			asksRevoked := false
			for _, c := range cond {
				asksRevoked = asksRevoked || len(callsIn(c, "revoked")) > 0
			}
			if !asksRevoked {
				return true
			}
			for _, st := range body {
				if len(callsIn(st, "letRevokedGo")) > 0 {
					seen++
				}
				for _, c := range callsIn(st, "letHoldGo") {
					t.Errorf("%s: %s lets a revoked hold go around letRevokedGo (a pending revocation's backoff)", fset.Position(c.Pos()), f.key())
				}
			}
			return true
		})
	}
	if seen < 2 {
		t.Fatalf("found %d revoked holds let go: the check looks at nothing", seen)
	}
}

// callsIn are the calls in n whose callee is named name.
func callsIn(n ast.Node, name string) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(n, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := c.Fun.(type) {
		case *ast.SelectorExpr:
			if f.Sel.Name == name {
				out = append(out, c)
			}
		case *ast.Ident:
			if f.Name == name {
				out = append(out, c)
			}
		}
		return true
	})
	return out
}
