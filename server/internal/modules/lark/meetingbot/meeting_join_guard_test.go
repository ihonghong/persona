package meetingbot

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The owner's picks and waits act only through joinsFor, read at the moment they act, and stop or drop only what that
// revokes. This reads the package's code: a new action that skips the check, in any file, fails here.

type joinFunc struct {
	file string
	decl *ast.FuncDecl
}

func joinFuncs(t *testing.T) (*token.FileSet, map[string]joinFunc) {
	t.Helper()
	fset := token.NewFileSet()
	out := map[string]joinFunc{}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				out[name+":"+fn.Name.Name] = joinFunc{file: name, decl: fn}
			}
		}
	}
	return fset, out
}

// callsNamed are the calls in n whose callee is named name (a method or a func value).
func callsNamed(n ast.Node, name string) []*ast.CallExpr {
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

// before reports whether a call named check comes in fn before pos.
func before(fn *ast.FuncDecl, check string, pos token.Pos) bool {
	for _, c := range callsNamed(fn.Body, check) {
		if c.Pos() < pos {
			return true
		}
	}
	return false
}

func TestEveryJoinActionIsChecked(t *testing.T) {
	fset, funcs := joinFuncs(t)
	// Where each action may happen, and the check that comes first there.
	actions := []struct {
		call  string
		files []string          // where it is looked for (nil: every file)
		where map[string]string // file:func -> the check that comes first ("" none: said why)
	}{
		// Asking Feishu to join a meeting the owner picked: checked first, and kept only through join's keep. An invite
		// the owner sent from inside the meeting is no pick (OnInvite checks joining is on and the invite is theirs).
		{"join", nil, map[string]string{"meeting_join.go:joinPicked": "joinsFor", "meeting_join.go:waitLoop": "joinsFor",
			"service.go:OnInvite": "MeetingsEnabled"}},
		// Telling the owner of a pick or a wait (the recording's own cards and asks are the meeting's, not a pick's).
		{"SendUser", []string{"meeting_join.go", "meeting_provider.go"}, map[string]string{
			"meeting_join.go:tellOwnerJoinFailed": "joinsFor", "meeting_provider.go:TellOwner": "expect"}},
		// Keeping a wait, a password meeting, or a pick's wait.
		{"startWaiting", nil, map[string]string{"meeting_join.go:joinPicked": "joinsFor", "meeting_join.go:loadWaiting": "revokedJoin"}},
		{"keepJoinedPassword", nil, map[string]string{"meeting_join.go:joinPicked": "joinsFor"}},
		// Writing the kept joins: all of them as they are now, or only what is revoked taken out.
		{"PutSetting", nil, map[string]string{"meeting_join.go:saveKept": "", "meeting_join.go:dropKeptRevoked": "revoked"}},
		// Ending a wait: its own loop, the owner's stop of it, one of another generation, or what is revoked.
		{"endWaiting", nil, map[string]string{"meeting_join.go:waitLoop": "", "meeting_join.go:stopWaitingJoin": "",
			"meeting_join.go:endStaleWait": "", "meeting_join.go:dropRevoked": "revoked"}},
	}
	for _, a := range actions {
		found := 0
		for key, f := range funcs {
			if a.files != nil && !slices.Contains(a.files, f.file) {
				continue
			}
			for _, c := range callsNamed(f.decl.Body, a.call) {
				if key == "meeting_join.go:"+a.call || key == "meeting_provider.go:"+a.call {
					continue
				}
				found++
				check, ok := a.where[key]
				pos := fset.Position(c.Pos())
				switch {
				case !ok:
					t.Errorf("%s: %s calls %s; only %v may, after their check", pos, f.decl.Name.Name, a.call, a.where)
				case check != "" && !before(f.decl, check, c.Pos()):
					t.Errorf("%s: %s calls %s before %s", pos, f.decl.Name.Name, a.call, check)
				}
			}
		}
		if found == 0 {
			t.Errorf("no call of %s was found: the check looks at nothing", a.call)
		}
	}

	// Every ask of Feishu for a pick or a wait carries keep, and join asks it before anything of the meeting is
	// recorded or posted.
	for _, key := range []string{"meeting_join.go:joinPicked", "meeting_join.go:waitLoop"} {
		for _, c := range callsNamed(funcs[key].decl.Body, "join") {
			if !specKeeps(c) {
				t.Errorf("%s: a join asked without keep", fset.Position(c.Pos()))
			}
		}
	}
	join := funcs["service.go:join"].decl
	keeps, launches := callsNamed(join.Body, "keep"), callsNamed(join.Body, "launchSession")
	if len(keeps) == 0 || len(launches) == 0 || keeps[0].Pos() > launches[0].Pos() {
		t.Error("join starts the meeting's recording before it asks keep")
	}
	// keep is asked again right before each thing of the meeting is begun or posted, with no call to Feishu or the
	// recordings between: the recording (uploadState), the owner's card (syncLiveCard) and the line in the meeting
	// (announce, BotMessage); join hands its keep to both.
	for _, l := range launches {
		if !passesKeep(l) {
			t.Errorf("%s: join launches the session without its keep", fset.Position(l.Pos()))
		}
	}
	for _, a := range callsNamed(join, "announce") {
		if !passesKeep(a) {
			t.Errorf("%s: join announces without its keep", fset.Position(a.Pos()))
		}
		checkKeptRightBefore(t, fset, join, a)
	}
	launch := funcs["service.go:launchSession"].decl
	for _, action := range []string{"uploadState", "syncLiveCard"} {
		calls := callsNamed(launch.Body, action)
		if len(calls) == 0 {
			t.Errorf("launchSession never calls %s: the check looks at nothing", action)
			continue
		}
		checkKeptRightBefore(t, fset, launch, calls[0])
	}
	announce := funcs["meeting_join.go:announce"].decl
	for _, c := range callsNamed(announce.Body, "BotMessage") {
		checkKeptRightBefore(t, fset, announce, c)
	}

	// A wait is kept in the waits only by startWaiting, which checks before and after.
	for key, f := range funcs {
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range as.Lhs {
				ix, ok := lhs.(*ast.IndexExpr)
				if !ok {
					continue
				}
				if sel, ok := ix.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "waiting" && key != "meeting_join.go:startWaiting" {
					t.Errorf("%s: %s keeps a wait; only startWaiting does", fset.Position(as.Pos()), f.decl.Name.Name)
				}
			}
			return true
		})
	}
	if n := len(callsNamed(funcs["meeting_join.go:startWaiting"].decl.Body, "joinsFor")); n < 2 {
		t.Errorf("startWaiting checks %d times; it checks before and after the wait is kept", n)
	}
}

// remote are the calls that reach Feishu, the recordings or the host (and so take time): keep is asked after them.
var remote = map[string]bool{"MeetingGet": true, "uploadState": true, "syncLiveCard": true, "openFeed": true, "Artifacts": true,
	"LiveSnapshot": true, "ActiveCaptures": true, "resolveBotOpenID": true, "ownerName": true, "BotJoin": true,
	"BotJoinByNumber": true, "BotMessage": true, "SendUser": true, "launchSession": true, "decorateCard": true,
	"DecorateOwnerCard": true, "buildLiveCardData": true, "UpdateCard": true, "Send": true}

// checkKeptRightBefore fails unless fn asks keep before action, after every call of fn before action that reaches
// Feishu or the recordings (remote, or any call on a client or a capture).
func checkKeptRightBefore(t *testing.T, fset *token.FileSet, fn *ast.FuncDecl, action *ast.CallExpr) {
	t.Helper()
	checkRightBefore(t, fset, fn, action, "keep")
}

// checkRightBefore fails unless fn calls check before action, after every call of fn before action that reaches
// Feishu or the recordings; the calls named alternatives are other branches of the same action, not calls before it.
func checkRightBefore(t *testing.T, fset *token.FileSet, fn *ast.FuncDecl, action *ast.CallExpr, check string, alternatives ...string) {
	t.Helper()
	if !rightBefore(fn, action, []string{check}, remote, alternatives) {
		t.Errorf("%s: %s does not ask %s right before it (after its last call to Feishu or the recordings)",
			fset.Position(action.Pos()), fn.Name.Name, check)
	}
}

// rightBefore reports whether fn calls one of checks before action, after every call of fn before action that reaches
// Feishu, the recordings or the host (slow: a client's or a capture's method, or one named in slow); the calls named
// alternatives are other branches of the same action, not calls before it.
func rightBefore(fn *ast.FuncDecl, action *ast.CallExpr, checks []string, slow map[string]bool, alternatives []string) bool {
	var lastKeep, lastRemote token.Pos
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || c.Pos() >= action.Pos() {
			return true
		}
		name := ""
		switch f := c.Fun.(type) {
		case *ast.SelectorExpr:
			name = f.Sel.Name
			if x := receiverName(f.X); !slices.Contains(alternatives, name) &&
				(x == "client" || x == "capture" || x == "capPort" || x == "nc" || x == "mc") {
				lastRemote = max(lastRemote, c.Pos())
			}
		case *ast.Ident:
			name = f.Name
		}
		switch {
		case slices.Contains(checks, name):
			lastKeep = max(lastKeep, c.Pos())
		case slices.Contains(alternatives, name):
		case slow[name]:
			lastRemote = max(lastRemote, c.Pos())
		}
		return true
	})
	return lastKeep != 0 && lastKeep > lastRemote
}

// toTheOwner are the calls that tell a meeting's owner something (on Feishu's client) or use their authorization for it.
var toTheOwner = []string{"SendUser", "UpdateCard", "Send", "OwnerMeetingToken", "AskOwnerMeetingGrant",
	"AwaitOwnerMeetingGrant", "RealtimeEndpointAsUser", "ReadSharedDocAsUser"}

// ownerSlow are the calls that take time before a word to the owner: those that reach Feishu, the recordings or the
// host, and the owner's authorization itself (its refresh).
var ownerSlow = func() map[string]bool {
	out := maps.Clone(remote)
	for _, name := range []string{"OwnerMeetingToken", "AskOwnerMeetingGrant", "AwaitOwnerMeetingGrant", "MarkCaptureOwnerAsked",
		"AskFromCaptions", "ReadSharedDoc", "ReadSharedDocAsUser", "RealtimeEndpointAsUser", "RealtimeEndpoint"} {
		out[name] = true
	}
	return out
}()

// Everything the bot tells a meeting's owner, and every use of their authorization for it, passes one gate right before
// it goes (toOwner, or asOwner around it): a meeting's card, its minutes and its wrap-up (all sent by deliverCardLocked),
// an answer to a caption, the card asking the owner to authorize, their token for the live audio, and their token for a
// document shared in the meeting. The gate fails closed (TestTheOwnerGateFailsClosed): the meeting's own owner, known,
// paired now, joining on and its pick holding. Whom a meeting is for is fixed when its session is made: by the owner
// paired as the bot joins it (join), or as its capture keeps it (a recovery, a recording going on), never the owner
// paired later; a card sent without its session reads it from the capture too. This reads the package's code: a new
// word to the owner, in any file, that goes around the gate, or a new place that says whom a meeting is for, fails here.
func TestEveryWordToAMeetingsOwnerPassesOneGate(t *testing.T) {
	fset, funcs := joinFuncs(t)
	if funcs["card.go:toOwner"].decl == nil || funcs["card.go:deliverCardLocked"].decl == nil {
		t.Fatal("no toOwner or deliverCardLocked: the check looks at nothing")
	}
	words, cards := 0, 0
	for key, f := range funcs {
		for _, name := range toTheOwner {
			for _, c := range callsNamed(f.decl.Body, name) {
				sel, ok := c.Fun.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				switch name {
				case "SendUser", "UpdateCard", "Send":
					if receiverName(sel.X) != "client" {
						continue // not a call to Feishu's client (a channel send, the bot's own chat)
					}
				}
				pos := fset.Position(c.Pos())
				switch key {
				case "meeting_join.go:tellOwnerJoinFailed", "meeting_provider.go:TellOwner":
					continue // a pick's or a wait's word to the owner: TestEveryJoinActionIsChecked
				case "card.go:deliverCardLocked":
					cards++
					if !rightBefore(f.decl, c, []string{"toOwner"}, ownerSlow, []string{"SendUser", "UpdateCard", "Send"}) {
						t.Errorf("%s: deliverCardLocked sends without asking toOwner right before", pos)
					}
				case "captions_ask.go:askCaption", "owner_identity.go:sendOwnerGrantCard", "owner_identity.go:realtimeAsOwner",
					"owner_identity.go:askOwnerOnce", "service.go:readSharedDocWithFallback":
					if !rightBefore(f.decl, c, []string{"toOwner", "asOwner"}, ownerSlow, nil) {
						t.Errorf("%s: %s tells the owner or uses their authorization (%s) without asking the gate right before",
							pos, f.decl.Name.Name, name)
					}
				default:
					t.Errorf("%s: %s tells the owner or uses their authorization (%s) around the gate; add it to the gate's "+
						"callers here, asking toOwner right before", pos, f.decl.Name.Name, name)
				}
				words++
				// The owner told is the one the gate answered: it never reads the owner paired now itself.
				if len(callsNamed(f.decl.Body, "BotClient")) > 0 {
					t.Errorf("%s: %s reads the owner paired now itself (BotClient): take them from the gate", pos, f.decl.Name.Name)
				}
			}
		}
	}
	if cards < 3 || words < 10 {
		t.Errorf("found %d card sends and %d words to the owner: the check looks at too little", cards, words)
	}

	// The gate is the only reader of the owner paired now for a word to a meeting's owner.
	for key, f := range funcs {
		if len(callsNamed(f.decl.Body, "ownerClient")) > 0 && key != "card.go:toOwner" {
			t.Errorf("%s: %s asks ownerClient: a word to a meeting's owner goes through toOwner", fset.Position(f.decl.Pos()), key)
		}
	}

	// A document read as the owner is asked of its meeting's own gate: a session's (sess.asOwner, or a value taken from
	// it), or for a room the gate for the owner its recording's capture keeps (toOwner of the capture's Owner). None
	// reads for whoever is paired now.
	for key, f := range funcs {
		for _, c := range callsNamed(f.decl.Body, "readSharedDocWithFallback") {
			if !fromAGate(f.decl, c.Args[len(c.Args)-1]) {
				t.Errorf("%s: %s reads a document as the owner without its meeting's gate (sess.asOwner, or toOwner of "+
					"its capture's owner)", fset.Position(c.Pos()), key)
			}
		}
	}

	// The owner's token and authorization are asked for the owner the gate answered, never for whoever the host has
	// paired by then: the host gives them for that owner only.
	for key, f := range funcs {
		for _, name := range []string{"OwnerMeetingToken", "AskOwnerMeetingGrant", "AwaitOwnerMeetingGrant"} {
			for _, c := range callsNamed(f.decl.Body, name) {
				if len(c.Args) < 2 || !gateAnswered(f.decl, c.Args[1]) {
					t.Errorf("%s: %s asks %s for an owner the gate did not answer", fset.Position(c.Pos()), key, name)
				}
			}
		}
	}

	// Whose a meeting going on is cannot be guessed: a read of the recordings going on that fails ends what it was for
	// (a join leaves) rather than reading as none, which would take another owner's recording for a new one.
	activeReads := 0
	for key, f := range funcs {
		for _, c := range callsNamed(f.decl.Body, "ActiveCaptures") {
			activeReads++
			if !failureEnds(f.decl, c) {
				t.Errorf("%s: %s reads the recordings going on and goes on when that fails: return on its error",
					fset.Position(c.Pos()), key)
			}
		}
	}
	if activeReads < 3 {
		t.Errorf("found %d reads of the recordings going on: the check looks at too little", activeReads)
	}

	// Each upload's answer says whom the recording is for, as its capture keeps it: the session takes that owner from
	// it (ownedAsCaptured), so a session going on with a recording begun for someone else never tells the owner it
	// was made for.
	puts := 0
	for key, f := range funcs {
		for _, c := range callsNamed(f.decl.Body, "Put") {
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || receiverName(sel.X) != "capture" {
				continue // not a session's upload (a recovered recording's wrap-up has no session)
			}
			puts++
			if !rightAfter(f.decl, c, "ownedAsCaptured") {
				t.Errorf("%s: %s uploads a session's recording without taking its owner from the answer (ownedAsCaptured)",
					fset.Position(c.Pos()), key)
			}
		}
	}
	if puts < 2 {
		t.Errorf("found %d session uploads: the check looks at too little", puts)
	}

	// Whom a meeting is for is said only where its session is made, and kept only as it was then.
	for key, f := range funcs {
		for _, c := range callsNamed(f.decl.Body, "forOwner") {
			switch key {
			case "service.go:join": // a new meeting: the owner paired as the bot joins it
			case "service.go:recoverOne":
				if !mentionsCaptureOwner(c.Args[0]) {
					t.Errorf("%s: recoverOne resumes a meeting for another owner than its capture keeps", fset.Position(c.Pos()))
				}
			default:
				t.Errorf("%s: %s says whom a meeting is for: only join and recoverOne do", fset.Position(c.Pos()), key)
			}
		}
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range as.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "owner" {
					continue
				}
				var rhs ast.Expr
				if i < len(as.Rhs) {
					rhs = as.Rhs[i]
				}
				switch {
				case key == "session.go:forOwner":
				case key == "session.go:ownedAsCaptured": // the owner the capture keeps, from an upload or the snapshot
				case key == "meeting_join.go:forOwnerLocked": // the picks' caches of the owner paired, no meeting's
				case rhs != nil && (mentionsCaptureOwner(rhs) || isEmptyString(rhs)):
				default:
					t.Errorf("%s: %s sets whom a meeting is for from something else than its capture", fset.Position(as.Pos()), key)
				}
			}
			return true
		})
	}
}

// fromAGate reports whether arg is a meeting's gate: the session's (sess.asOwner), nil, a func literal that asks
// toOwner of a capture's Owner with no pick (a room's), or a variable of fn assigned only those.
func fromAGate(fn *ast.FuncDecl, arg ast.Expr) bool {
	isGate := func(x ast.Expr) bool {
		switch g := x.(type) {
		case *ast.Ident:
			return g.Name == "nil"
		case *ast.SelectorExpr:
			return g.Sel.Name == "asOwner"
		case *ast.FuncLit:
			asks := callsNamed(g.Body, "toOwner")
			return len(asks) > 0 && !slices.ContainsFunc(asks, func(c *ast.CallExpr) bool {
				return len(c.Args) != 2 || !mentionsCaptureOwner(c.Args[0]) || !isNil(c.Args[1])
			})
		}
		return false
	}
	if isGate(arg) {
		return true
	}
	id, ok := arg.(*ast.Ident)
	if !ok {
		return false
	}
	assigned, only := 0, true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range as.Lhs {
			if l, ok := lhs.(*ast.Ident); ok && l.Name == id.Name && i < len(as.Rhs) {
				assigned++
				only = only && isGate(as.Rhs[i])
			}
		}
		return true
	})
	return assigned > 0 && only
}

// gateAnswered reports whether arg is a variable of fn assigned only the owner a gate answered: the first result of
// asOwner (a session's, or a func value given as one) or the second of toOwner.
func gateAnswered(fn *ast.FuncDecl, arg ast.Expr) bool {
	id, ok := arg.(*ast.Ident)
	if !ok {
		return false
	}
	assigned, only := 0, true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range as.Lhs {
			l, ok := lhs.(*ast.Ident)
			if !ok || l.Name != id.Name {
				continue
			}
			assigned++
			if len(as.Rhs) != 1 {
				only = false
				continue
			}
			c, ok := as.Rhs[0].(*ast.CallExpr)
			if !ok {
				only = false
				continue
			}
			name := ""
			switch f := c.Fun.(type) {
			case *ast.SelectorExpr:
				name = f.Sel.Name
			case *ast.Ident:
				name = f.Name
			}
			only = only && ((name == "asOwner" && i == 0) || (name == "toOwner" && i == 1))
		}
		return true
	})
	return assigned > 0 && only
}

// failureEnds reports whether call c's error is assigned and the statement right after it (past calls with no
// arguments: a context's cancel) is an if on that error being set whose body ends in a return.
func failureEnds(fn *ast.FuncDecl, c *ast.CallExpr) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		block, ok := n.(*ast.BlockStmt)
		if !ok || found {
			return !found
		}
		for i, st := range block.List {
			as, ok := st.(*ast.AssignStmt)
			if !ok || len(as.Rhs) != 1 || as.Rhs[0] != c || len(as.Lhs) != 2 || i+1 >= len(block.List) {
				continue
			}
			errName, ok := as.Lhs[1].(*ast.Ident)
			if !ok || errName.Name == "_" {
				return false
			}
			next := i + 1
			for next < len(block.List) && isBareCall(block.List[next]) {
				next++
			}
			if next >= len(block.List) {
				return false
			}
			ifs, ok := block.List[next].(*ast.IfStmt)
			if !ok || ifs.Init != nil || len(ifs.Body.List) == 0 {
				return false
			}
			cond, ok := ifs.Cond.(*ast.BinaryExpr)
			if !ok || cond.Op != token.NEQ || !isNil(cond.Y) {
				return false
			}
			if x, ok := cond.X.(*ast.Ident); !ok || x.Name != errName.Name {
				return false
			}
			_, found = ifs.Body.List[len(ifs.Body.List)-1].(*ast.ReturnStmt)
			return false
		}
		return true
	})
	return found
}

// rightAfter reports whether the first call in fn after call c that is named name or takes time (remote) is named
// name: what c answered is taken before anything else is asked.
func rightAfter(fn *ast.FuncDecl, c *ast.CallExpr, name string) bool {
	var first *ast.CallExpr
	firstName := ""
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		x, ok := n.(*ast.CallExpr)
		if !ok || x.Pos() <= c.End() {
			return true
		}
		callee := ""
		switch f := x.Fun.(type) {
		case *ast.SelectorExpr:
			callee = f.Sel.Name
		case *ast.Ident:
			callee = f.Name
		}
		if (callee == name || remote[callee]) && (first == nil || x.Pos() < first.Pos()) {
			first, firstName = x, callee
		}
		return true
	})
	return first != nil && firstName == name
}

// isBareCall reports whether st is a call with no arguments made as a statement (a context's cancel).
func isBareCall(st ast.Stmt) bool {
	es, ok := st.(*ast.ExprStmt)
	if !ok {
		return false
	}
	c, ok := es.X.(*ast.CallExpr)
	return ok && len(c.Args) == 0
}

func isNil(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	return ok && id.Name == "nil"
}

// mentionsCaptureOwner reports whether x reads a capture's (or its snapshot's) Owner.
func mentionsCaptureOwner(x ast.Expr) bool {
	found := false
	ast.Inspect(x, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Owner" {
			found = true
		}
		return !found
	})
	return found
}

func isEmptyString(x ast.Expr) bool {
	lit, ok := x.(*ast.BasicLit)
	return ok && lit.Value == `""`
}

// receiverName is the last name of a call's receiver: client for sess.client, capPort for capPort.
func receiverName(x ast.Expr) string {
	switch r := x.(type) {
	case *ast.Ident:
		return r.Name
	case *ast.SelectorExpr:
		return r.Sel.Name
	}
	return ""
}

// passesKeep reports whether call c is given a keep (spec.keep, or keep).
func passesKeep(c *ast.CallExpr) bool {
	for _, a := range c.Args {
		switch x := a.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == "keep" {
				return true
			}
		case *ast.Ident:
			if x.Name == "keep" {
				return true
			}
		}
	}
	return false
}

// The kept joins are taken for read only once they were read and merged, one read at a time: loadWaiting holds loadMu
// before it reads them, and loaded is set only by readKept (after the read, under loadMu) and by a start with joining
// off (dropKept, which reads nothing and keeps nothing). A save before then writes nothing (saveKept).
func TestKeptJoinsAreTakenForReadOnlyOnceRead(t *testing.T) {
	fset, funcs := joinFuncs(t)
	sets := 0
	for key, f := range funcs {
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range as.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "loaded" || i >= len(as.Rhs) {
					continue
				}
				if id, ok := as.Rhs[i].(*ast.Ident); ok && id.Name == "true" {
					sets++
					if key != "meeting_join.go:readKept" && key != "meeting_join.go:dropKept" {
						t.Errorf("%s: %s takes the kept joins for read; only readKept (after the read) and dropKept do",
							fset.Position(as.Pos()), f.decl.Name.Name)
					}
				}
			}
			return true
		})
	}
	if sets == 0 {
		t.Fatal("loaded is never set: the check looks at nothing")
	}
	load := funcs["meeting_join.go:loadWaiting"].decl
	reads := callsNamed(load.Body, "Setting")
	if len(reads) == 0 {
		t.Fatal("loadWaiting reads nothing: the check looks at nothing")
	}
	locks := callsNamed(load.Body, "Lock")
	if len(locks) == 0 || receiverName(locks[0].Fun.(*ast.SelectorExpr).X) != "loadMu" {
		t.Errorf("loadWaiting does not hold loadMu first")
	}
	// Before the read only where there is nothing to read (no store: if !ok).
	var noStore []*ast.BlockStmt
	ast.Inspect(load.Body, func(n ast.Node) bool {
		if is, ok := n.(*ast.IfStmt); ok {
			if u, ok := is.Cond.(*ast.UnaryExpr); ok && u.Op == token.NOT {
				if id, ok := u.X.(*ast.Ident); ok && id.Name == "ok" {
					noStore = append(noStore, is.Body)
				}
			}
		}
		return true
	})
	for _, c := range callsNamed(load.Body, "readKept") {
		inNoStore := slices.ContainsFunc(noStore, func(b *ast.BlockStmt) bool { return b.Pos() <= c.Pos() && c.End() <= b.End() })
		if c.Pos() < reads[0].Pos() && !inNoStore {
			t.Errorf("%s: loadWaiting takes the kept joins for read before it read them", fset.Position(c.Pos()))
		}
	}
	for _, d := range []string{"meeting_join.go:dropKept"} {
		locks := callsNamed(funcs[d].decl.Body, "Lock")
		if len(locks) == 0 || receiverName(locks[0].Fun.(*ast.SelectorExpr).X) != "loadMu" {
			t.Errorf("%s does not hold loadMu first", d)
		}
	}
}

// specKeeps reports whether join call c is given a joinSpec with keep.
func specKeeps(c *ast.CallExpr) bool {
	for _, a := range c.Args {
		lit, ok := a.(*ast.CompositeLit)
		if !ok {
			continue
		}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "keep" {
					return true
				}
			}
		}
	}
	return false
}
