package node

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// homeTestSpaces are the workspaces of a computer with an Agent's project (w1) and docs (w2); with home, also the home
// space w3 with one plain shell tab (w3:t1, pane w3:p1).
func homeTestSpaces(cwd string, home bool) map[string]any {
	spaces := []any{map[string]any{"workspace_id": "w1", "label": "proj", "number": 1, "cwd": cwd},
		map[string]any{"workspace_id": "w2", "label": "docs", "number": 2}}
	tabs := []any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "agent-1", "number": 1}}
	agent := claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", cwd, "fix it")
	panes := []any{agent}
	if home {
		spaces = append(spaces, map[string]any{"workspace_id": "w3", "label": homeSpaceLabel, "number": 3})
		tabs = append(tabs, map[string]any{"tab_id": "w3:t1", "workspace_id": "w3", "label": "shell", "number": 1})
		panes = append(panes, shellPane("w3:p1", "w3:t1", "w3", "", ""))
	}
	return snapshot(spaces, tabs, []any{agent}, panes)
}

// homeTestHerdr answers the snapshot with the home space only once workspace.create made it (made counts the creates).
func homeTestHerdr(f *fakeHerdr, cwd string) (made func() int) {
	var mu sync.Mutex
	n := 0
	f.handle("session.snapshot", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return homeTestSpaces(cwd, n > 0)
	})
	f.handle("workspace.create", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		n++
		return map[string]any{"workspace": map[string]any{"workspace_id": "w3"}, "tab": map[string]any{"tab_id": "w3:t1"},
			"root_pane": map[string]any{"pane_id": "w3:p1"}}
	})
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// The first call makes the home space: one workspace in the home folder labelled "Persona ~/", not focused, its first
// tab named shell and answered; its panes get no persona_tab mark. The listing then marks that workspace home and says
// the classic herdr host keeps it. The next call with reuse opens nothing; without reuse a new shell tab opens there.
func TestHomeShellMakesTheSpaceOnFirstUse(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	made := homeTestHerdr(f, cwd)
	realHome, _ := filepath.EvalSymlinks(home)

	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil {
		t.Fatal(err)
	}
	if res["pane"] != "w3:p1" || res["terminal"] != "pane:w3:p1" || res["tab_id"] != "w3:t1" {
		t.Errorf("result = %v", res)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create", "tab.rename", "pane.report_metadata"), []string{
		call("workspace.create", map[string]any{"cwd": realHome, "label": homeSpaceLabel, "focus": false}),
		call("tab.rename", map[string]any{"tab_id": "w3:t1", "label": "shell"}),
	})
	if _, err := n.terminalPane(context.Background(), "pane:w3:p1"); err != nil {
		t.Errorf("the new pane is not addressable: %v", err)
	}

	list, err := n.listPanes(context.Background())
	if err != nil || len(list.Hosts) != 1 {
		t.Fatalf("list: %+v, %v", list.Hosts, err)
	}
	roles := map[proto.PaneWorkspaceID]proto.PaneSpaceRole{}
	for _, s := range list.Hosts[0].Workspaces {
		roles[s.ID] = s.Role
	}
	if roles["w3"] != proto.PaneSpaceRoleHome || roles["w1"] != "" || roles["w2"] != "" {
		t.Errorf("roles = %v", roles)
	}
	if a := list.Hosts[0].Abilities; a == nil || !a.HomeSpace {
		t.Errorf("abilities = %+v, want home_space", a)
	}
	for _, p := range list.Hosts[0].Panes {
		if p.Pane == "w3:p1" && (p.Agent != "" || p.SessionID != "" || p.AgentSession != "") {
			t.Errorf("the home shell is not plain: %+v", p)
		}
	}

	f.reset()
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["pane"] != "w3:p1" || res["tab_id"] != "w3:t1" {
		t.Fatalf("reuse = %v, %v", res, err)
	}
	if got := f.trace("workspace.create", "tab.create", "tab.rename"); len(got) != 0 || made() != 1 {
		t.Fatalf("a reuse opened something: %v (%d spaces made)", got, made())
	}

	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w3:t2"}, "root_pane": map[string]any{"pane_id": "w3:p2"}})
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": false})
	if err != nil || res["pane"] != "w3:p2" || res["terminal"] != "pane:w3:p2" || res["tab_id"] != "w3:t2" {
		t.Fatalf("new = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realHome, "label": "shell-2", "focus": false}),
	})
}

// Reuse takes the home space's highest-numbered tab whose every pane is a plain shell (no agent, no agent session, not
// a stopped agent's terminal), its first pane; with none, a new shell tab. Another workspace's shells never count.
func TestHomeShellReusesTheNewestPlainShell(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	snap := func(withPlain bool) map[string]any {
		tabs := []any{
			map[string]any{"tab_id": "w5:t2", "workspace_id": "w5", "label": "agent-1", "number": 2},
			map[string]any{"tab_id": "w5:t4", "workspace_id": "w5", "label": "shell-3", "number": 4},
			map[string]any{"tab_id": "w5:t5", "workspace_id": "w5", "label": "split", "number": 5},
			map[string]any{"tab_id": "w1:t9", "workspace_id": "w1", "label": "shell", "number": 9},
		}
		agent := claudeAgent(sidA, proto.StatusIdle, "w5:p2", "w5:t2", "w5", home, "an agent")
		panes := []any{agent,
			shellPane("w5:p4", "w5:t4", "w5", home, sidB), // a stopped agent's terminal
			shellPane("w5:p5", "w5:t5", "w5", home, ""), claudeAgent(sidA, proto.StatusIdle, "w5:p6", "w5:t5", "w5", home, "split"),
			shellPane("w1:p9", "w1:t9", "w1", home, ""), // a plain shell elsewhere
		}
		if withPlain {
			tabs = append(tabs, map[string]any{"tab_id": "w5:t1", "workspace_id": "w5", "label": "shell", "number": 1},
				map[string]any{"tab_id": "w5:t3", "workspace_id": "w5", "label": "shell-2", "number": 3})
			panes = append(panes, shellPane("w5:p1", "w5:t1", "w5", home, ""),
				shellPane("w5:p8", "w5:t3", "w5", home, ""), shellPane("w5:p7", "w5:t3", "w5", home, ""))
		}
		return snapshot([]any{map[string]any{"workspace_id": "w5", "label": homeSpaceLabel, "number": 1},
			map[string]any{"workspace_id": "w1", "label": "proj", "number": 2}}, tabs, []any{agent}, panes)
	}
	f.reply("session.snapshot", snap(true))
	listSessions(t, n)
	f.reset()
	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["tab_id"] != "w5:t3" || res["pane"] != "w5:p7" {
		t.Fatalf("reuse = %v, %v; want tab w5:t3, its first pane w5:p7", res, err)
	}
	if got := f.trace("workspace.create", "tab.create"); len(got) != 0 {
		t.Fatalf("reuse opened %v", got)
	}

	// Only an Agent's tab, a stopped Agent's terminal and a tab shared with an Agent: a new shell tab.
	f.reply("session.snapshot", snap(false))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w5:t6"}, "root_pane": map[string]any{"pane_id": "w5:p10"}})
	f.reset()
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["pane"] != "w5:p10" {
		t.Fatalf("reuse without a plain shell = %v, %v", res, err)
	}
	realHome, _ := filepath.EvalSymlinks(home)
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w5", "cwd": realHome, "label": "shell", "focus": false}),
	})
}

// A new tab in a folder: the folder asked for, checked as panes.new checks it (the read guard, a folder); a refused one
// opens nothing and asks herdr nothing. On a computer without the space yet, the space is still made in the home folder
// and the folder's shell opens beside its first tab.
func TestHomeShellOpensANewTabInTheFolderAsked(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	realProj, _ := filepath.EvalSymlinks(cwd)
	realHome, _ := filepath.EvalSymlinks(home)
	homeTestHerdr(f, cwd)
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w3:t2"}, "root_pane": map[string]any{"pane_id": "w3:p2"}})

	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": "~/proj"})
	if err != nil || res["pane"] != "w3:p2" || res["tab_id"] != "w3:t2" {
		t.Fatalf("result = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("workspace.create", map[string]any{"cwd": realHome, "label": homeSpaceLabel, "focus": false}),
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realProj, "label": "shell-2", "focus": false}),
	})

	f.reset()
	if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": cwd}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realProj, "label": "shell-2", "focus": false}),
	})

	mkdir(t, filepath.Join(home, ".ssh"))
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reset()
	for _, bad := range []string{"~/.ssh", "~/proj/a.txt", "~/proj/nope"} {
		if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": bad, "reuse": true}); err == nil {
			t.Errorf("opened a shell in %s", bad)
		}
	}
	if got := f.trace(); len(got) != 0 {
		t.Errorf("herdr was asked for a refused folder: %v", got)
	}
}

// Two calls at once still make one space: each looks at herdr afresh, one at a time.
func TestHomeShellCallsAtOnceMakeOneSpace(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t, true)
	made := homeTestHerdr(f, mkdir(t, filepath.Join(home, "proj")))
	var wg sync.WaitGroup
	results := make([]map[string]any, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true}) })
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i]["pane"] != "w3:p1" {
			t.Errorf("call %d = %v, %v", i, results[i], errs[i])
		}
	}
	if made() != 1 {
		t.Fatalf("%d home spaces made, want 1", made())
	}
}

// herdr that does not answer is engine_missing, with nothing made; a computer whose engine has no classic herdr host
// (Herdr App's herdr-core, Orca) is refused home_space_unavailable without a call to any engine, and lists no ability.
func TestHomeShellRefusals(t *testing.T) {
	streamingHerdr()
	n, f, _ := herdrNode(t)
	f.reply("session.snapshot", herdrFail{Code: "internal", Message: "down"})
	if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true}); !isRefusal(err, engineMissing) {
		t.Fatalf("err %v, want engine_missing", err)
	}
	if got := f.trace("workspace.create", "tab.create"); len(got) != 0 {
		t.Fatalf("made %v without herdr", got)
	}

	hn, hf, hc, home := hcNode(t)
	hc.setTerminals(hcTerminal("t1", "", "", 0, "", home, homeSpaceLabel, "shell", ""))
	if _, err := request(t, hn, nodeproto.MethodPanesHome, map[string]any{"reuse": true}); !isCode(err, homeSpaceUnavailable) {
		t.Fatalf("herdr-core: err %v, want %s", err, homeSpaceUnavailable)
	}
	if got := hf.trace(); len(got) != 0 {
		t.Fatalf("classic herdr was asked: %v", got)
	}
	if got := hc.trace(); len(got) != 0 {
		t.Fatalf("herdr-core was changed: %v", got)
	}
	list, err := hn.listPanes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range list.Hosts {
		if h.Abilities != nil && h.Abilities.HomeSpace {
			t.Errorf("%s keeps a home space", h.Kind)
		}
		for _, s := range h.Workspaces {
			if s.Role != "" {
				t.Errorf("%s: workspace %+v has a role", h.Kind, s)
			}
		}
	}

	on, _, _, oh := orcaPlainNode(t)
	if on.paneAbilities(oh).HomeSpace || keepsHomeSpace(oh) {
		t.Error("Orca keeps a home space")
	}
	if _, err := request(t, on, nodeproto.MethodPanesHome, map[string]any{}); !isCode(err, homeSpaceUnavailable) {
		t.Fatalf("Orca: err %v, want %s", err, homeSpaceUnavailable)
	}
}

// isCode says whether err is an rpc error with code.
func isCode(err error, code string) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == code
}

// Only a workspace of the own classic herdr server labelled exactly "Persona ~/" is the home space, the lowest id of
// several; herdr's own "~" (a workspace it opened in the home folder), a named session's (its id qualified) and
// herdr-core's never are.
func TestHomeSpaceIsTheOwnServersPersonaWorkspace(t *testing.T) {
	spaces := []host.Space{{ID: "@work:w1", Label: homeSpaceLabel}, {ID: "w7", Label: homeSpaceLabel},
		{ID: "w4", Label: homeSpaceLabel}, {ID: "w1", Label: "~"}, {ID: "w2", Label: "Persona ~"}, {ID: "w3", Label: "~/"}}
	if got := homeSpaceAmong(&herdrHost{}, spaces); got != "w4" {
		t.Errorf("home space = %q, want w4", got)
	}
	for _, s := range []host.Space{{ID: "@work:w1", Label: homeSpaceLabel}, {ID: "w1", Label: "~"}} {
		if homeSpaceCandidate(&herdrHost{}, s) {
			t.Errorf("%+v was taken for the home space", s)
		}
	}
	if got := homeSpaceAmong(&herdrCoreHost{}, spaces); got != "" {
		t.Errorf("herdr-core home space = %q", got)
	}
}

// herdr labels a workspace it opens in the home folder without a name "~" itself, and that is often the user's first
// workspace, full of Agents. It stays an ordinary workspace: the listing gives it no role, the workspace catalog keeps
// its row, Open Terminal Here with no workspace and an Agent's start in a folder named "~" still use it, it still holds
// the folders under it, and its sessions carry no space role. panes.home makes the home space beside it instead of
// answering with its plain shell.
func TestHerdrsOwnTildeWorkspaceStaysOrdinary(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	ctx := context.Background()
	realHome, _ := filepath.EvalSymlinks(home)
	sub := mkdir(t, filepath.Join(home, "notes"))
	tilde := mkdir(t, filepath.Join(home, "code", "~"))
	tilde1 := map[string]any{"workspace_id": "w1", "label": "~", "number": 1, "cwd": realHome}
	agent := claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", realHome, "fix it")
	var mu sync.Mutex
	made := false
	f.handle("session.snapshot", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		spaces := []any{tilde1}
		tabs := []any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "1", "number": 1},
			map[string]any{"tab_id": "w1:t2", "workspace_id": "w1", "label": "2", "number": 2}}
		panes := []any{agent, shellPane("w1:p2", "w1:t2", "w1", realHome, "")}
		if made {
			spaces = append(spaces, map[string]any{"workspace_id": "w2", "label": homeSpaceLabel, "number": 2})
			tabs = append(tabs, map[string]any{"tab_id": "w2:t1", "workspace_id": "w2", "label": "shell", "number": 1})
			panes = append(panes, shellPane("w2:p1", "w2:t1", "w2", realHome, ""))
		}
		return snapshot(spaces, tabs, []any{agent}, panes)
	})
	f.handle("workspace.create", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		made = true
		return map[string]any{"workspace": map[string]any{"workspace_id": "w2"}, "tab": map[string]any{"tab_id": "w2:t1"},
			"root_pane": map[string]any{"pane_id": "w2:p1"}}
	})
	f.reply("workspace.list", map[string]any{"workspaces": []any{tilde1}})
	rows := sessionsByID(listSessions(t, n))
	if s, ok := rows[sidA]; !ok || s.SpaceID != "w1" || s.SpaceName != "~" || s.SpaceRole != proto.SessionSpaceOrdinary {
		t.Errorf("the Agent in herdr's ~ workspace: space %q %q, role %q (listed %v)", s.SpaceID, s.SpaceName,
			s.SpaceRole.PaneSpaceRole(), ok)
	}
	list, err := n.listPanes(ctx)
	if err != nil || len(list.Hosts) != 1 || len(list.Hosts[0].Workspaces) != 1 || list.Hosts[0].Workspaces[0].Role != "" {
		t.Fatalf("list: %+v, %v; want w1 with no role", list.Hosts, err)
	}
	catalog, err := n.listWorkspaces(ctx)
	if err != nil || !slices.ContainsFunc(catalog.Workspaces, func(w proto.Workspace) bool { return w.ID == "w1" && w.Title == "~" }) {
		t.Errorf("catalog = %+v, %v; want herdr's ~ workspace in it", catalog.Workspaces, err)
	}
	if ws := n.firstLaunchSpace(host.Herdr); ws != "w1" {
		t.Errorf("firstLaunchSpace = %q, want w1", ws)
	}
	launch := n.hosts.Get(host.Herdr).(host.Launcher)
	if ws, err := n.workspaceFor(ctx, launch, tilde); err != nil || ws != "w1" {
		t.Errorf("workspaceFor(a folder named ~) = %q, %v; want w1", ws, err)
	}
	if s, err := spaceHoldingDirectory(ctx, n.hosts.Get(host.Herdr), sub); err != nil || s.Workspace != "w1" {
		t.Errorf("the space holding %s = %+v, %v; want w1", sub, s, err)
	}

	f.reset()
	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["pane"] != "w2:p1" || res["tab_id"] != "w2:t1" {
		t.Fatalf("reuse = %v, %v; want the new home space's first shell, not herdr's ~ shell w1:p2", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("workspace.create", map[string]any{"cwd": realHome, "label": homeSpaceLabel, "focus": false}),
	})
	list, err = n.listPanes(ctx)
	if err != nil || len(list.Hosts) != 1 {
		t.Fatalf("list: %+v, %v", list.Hosts, err)
	}
	roles := map[proto.PaneWorkspaceID]proto.PaneSpaceRole{}
	for _, s := range list.Hosts[0].Workspaces {
		roles[s.ID] = s.Role
	}
	if !maps.Equal(roles, map[proto.PaneWorkspaceID]proto.PaneSpaceRole{"w1": "", "w2": proto.PaneSpaceRoleHome}) {
		t.Errorf("roles = %v, want only w2 home", roles)
	}
}

// The automatic placements leave the home space out: Open Terminal Here with no workspace (firstLaunchSpace) never picks
// it, and a runtime's terminal (a Paseo session names a workspace with no terminal) never goes into it, even when its
// shells sit in the folder and no other workspace holds it: a new workspace opens there. A workspace the node makes
// with a label it was given (a task's title, a new space's name) never gets the home space's label.
func TestAutomaticPlacementLeavesTheHomeSpaceOut(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	ctx := context.Background()
	proj := mkdir(t, filepath.Join(home, "proj"))
	realProj, _ := filepath.EvalSymlinks(proj)
	homeSpace := map[string]any{"workspace_id": "w1", "label": homeSpaceLabel, "number": 1, "cwd": realProj}
	f.reply("session.snapshot", snapshot([]any{homeSpace},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "shell", "number": 1}}, nil,
		[]any{shellPane("w1:p1", "w1:t1", "w1", realProj, "")}))
	f.reply("workspace.list", map[string]any{"workspaces": []any{homeSpace}})
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatal(err)
	}
	if ws := n.firstLaunchSpace(host.Herdr); ws != "" {
		t.Errorf("firstLaunchSpace = %q with only the home space", ws)
	}

	paseoWorkspaceOn(n, "wks_1", proj)
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w2"},
		"tab": map[string]any{"tab_id": "w2:t1"}, "root_pane": map[string]any{"pane_id": "w2:p1"}})
	f.reset()
	if res, err := request(t, n, "panes.new", map[string]any{"workspace_id": "wks_1", "cwd": proj}); err != nil || res["pane"] != "w2:p1" {
		t.Fatalf("a runtime's terminal in a folder only the home space holds = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("workspace.create", map[string]any{"cwd": realProj, "label": "proj", "focus": false}),
	})

	f.reset()
	launch := n.hosts.Get(host.Herdr).(host.Launcher)
	if _, err := createStartSpaceWithDir(ctx, launch, n.dir, proj, homeSpaceLabel); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, c := range f.calls() {
		if c.Method == "workspace.create" {
			labels = append(labels, str(c.Params["label"]))
		}
	}
	if !slices.Equal(labels, []string{"Persona ~"}) {
		t.Errorf("a workspace made with the home space's label is labelled %q, want \"Persona ~\"", labels)
	}
}

// A rename through Persona neither makes nor unmakes the home space: renaming the home space itself is refused
// home_space_rename (space.rename and worktree.rename alike) with nothing renamed; a rename to its label gives the
// workspace "Persona ~" and answers that name; herdr's own "~" workspace renames as any other.
func TestRenamingNeverMakesOrUnmakesTheHomeSpace(t *testing.T) {
	streamingHerdr()
	n, f, _ := herdrNode(t)
	spaces := []any{map[string]any{"workspace_id": "w1", "label": "~", "number": 1},
		map[string]any{"workspace_id": "w2", "label": "docs", "number": 2},
		map[string]any{"workspace_id": "w3", "label": homeSpaceLabel, "number": 3}}
	f.reply("workspace.list", map[string]any{"workspaces": spaces})
	f.reply("session.snapshot", snapshot(spaces, nil, nil, nil))
	for _, tc := range []struct{ method, name string }{{"space.rename", "mine"}, {"worktree.rename", "mine"},
		{"space.rename", homeSpaceLabel}} {
		f.reset()
		params := map[string]any{"workspace_id": "w3", "name": tc.name}
		if tc.method == "worktree.rename" {
			params["kind"] = host.Herdr
		}
		if _, err := request(t, n, tc.method, params); !isCode(err, homeSpaceRename) {
			t.Errorf("%s of the home space to %q: err %v, want %s", tc.method, tc.name, err, homeSpaceRename)
		}
		if got := f.trace("workspace.rename"); len(got) != 0 {
			t.Errorf("%s renamed the home space: %v", tc.method, got)
		}
	}

	f.reset()
	res, err := request(t, n, "space.rename", map[string]any{"workspace_id": "w2", "name": homeSpaceLabel})
	if err != nil || res["name"] != "Persona ~" {
		t.Fatalf("rename to the home space's label = %v, %v; want the name Persona ~", res, err)
	}
	if _, err := request(t, n, "worktree.rename", map[string]any{"kind": host.Herdr, "workspace_id": "w2", "name": homeSpaceLabel}); err != nil {
		t.Fatal(err)
	}
	if res, err := request(t, n, "space.rename", map[string]any{"workspace_id": "w1", "name": "proj"}); err != nil || res["name"] != "proj" {
		t.Fatalf("rename of herdr's ~ workspace = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.rename"), []string{
		call("workspace.rename", map[string]any{"workspace_id": "w2", "label": "Persona ~"}),
		call("workspace.rename", map[string]any{"workspace_id": "w2", "label": "Persona ~"}),
		call("workspace.rename", map[string]any{"workspace_id": "w1", "label": "proj"}),
	})
}

// The folder spaces sessions join (#13533) never include the home space, whose shells may sit anywhere: an agy
// conversation on its runtime in the home folder keeps the folder's own space while the home space's shells sit there,
// and an Agent in a home space tab says so by its space role, as the listing marks the workspace.
func TestFolderSpacesLeaveTheHomeSpaceOut(t *testing.T) {
	n, f, home := herdrNode(t)
	realHome, _ := filepath.EvalSymlinks(home)
	conversation := "agy-" + agyOtherTestID
	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready, rt.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, []proto.Session{
		{SessionID: conversation, Agent: agyAgent, Cwd: realHome, Status: proto.StatusIdle, Title: "on the runtime",
			SpaceID: realHome, SpaceName: filepath.Base(realHome)},
	}))
	agent := claudeAgent(sidA, proto.StatusWorking, "w3:p2", "w3:t2", "w3", realHome, "in my terminals")
	f.reply("session.snapshot", snapshot(
		[]any{map[string]any{"workspace_id": "w3", "label": homeSpaceLabel, "number": 3, "cwd": realHome}},
		[]any{map[string]any{"tab_id": "w3:t1", "workspace_id": "w3", "label": "shell", "number": 1},
			map[string]any{"tab_id": "w3:t2", "workspace_id": "w3", "label": "shell-2", "number": 2}},
		[]any{agent}, []any{shellPane("w3:p1", "w3:t1", "w3", realHome, ""), agent}))

	rows := sessionsByID(listSessions(t, n))
	s, ok := rows[conversation]
	if !ok {
		t.Fatalf("%s is not listed", conversation)
	}
	if s.SpaceID != projectSpace+realHome || s.SpaceName != filepath.Base(realHome) || s.SpaceRole != proto.SessionSpaceOrdinary {
		t.Errorf("the runtime's conversation in the home folder: space %q %q, role %q; want its folder's own", s.SpaceID,
			s.SpaceName, s.SpaceRole.PaneSpaceRole())
	}
	if a, ok := rows[sidA]; !ok || a.SpaceID != "w3" || a.SpaceRole != proto.SessionSpaceHome {
		t.Errorf("the Agent in a home space tab: space %q, role %q (listed %v); want w3, home", a.SpaceID,
			a.SpaceRole.PaneSpaceRole(), ok)
	}
}

// A sub-Agent is listed in its root's space, and its space role comes with it: a Persona-started child (in a workspace
// of its own) of an Agent in a home space tab is in the home space, role and all; a child that sits in a home space tab
// under an Agent elsewhere is in its root's ordinary space, with no role.
func TestSubagentsTakeTheirRootsSpaceRole(t *testing.T) {
	n, f, home := herdrNode(t)
	realHome, _ := filepath.EvalSymlinks(home)
	cwd := t.TempDir()
	rootInHome := claudeAgent(sidA, proto.StatusWorking, "w3:p2", "w3:t2", "w3", realHome, "in my terminals")
	childElsewhere := claudeAgent(sidB, proto.StatusWorking, "w1:p1", "w1:t1", "w1", cwd, "child of the home one")
	rootElsewhere := claudeAgent(sidC, proto.StatusWorking, "w2:p1", "w2:t1", "w2", cwd, "in docs")
	childInHome := claudeAgent(sidD, proto.StatusWorking, "w3:p3", "w3:t3", "w3", realHome, "child in my terminals")
	agents := []any{rootInHome, childElsewhere, rootElsewhere, childInHome}
	f.reply("session.snapshot", snapshot(
		[]any{map[string]any{"workspace_id": "w1", "label": "proj", "number": 1, "cwd": cwd},
			map[string]any{"workspace_id": "w2", "label": "docs", "number": 2},
			map[string]any{"workspace_id": "w3", "label": homeSpaceLabel, "number": 3, "cwd": realHome}},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "child", "number": 1},
			map[string]any{"tab_id": "w2:t1", "workspace_id": "w2", "label": "docs", "number": 1},
			map[string]any{"tab_id": "w3:t2", "workspace_id": "w3", "label": "shell-2", "number": 2},
			map[string]any{"tab_id": "w3:t3", "workspace_id": "w3", "label": "shell-3", "number": 3}},
		agents, agents))
	n.recordStartSubagent(&proto.Session{SessionID: sidB, Cwd: cwd}, sidA, "", "test")
	n.recordStartSubagent(&proto.Session{SessionID: sidD, Cwd: realHome}, sidC, "", "test")

	rows := sessionsByID(listSessions(t, n))
	for _, c := range []struct {
		sid, space, name string
		role             proto.SessionSpaceRole
	}{
		{sidA, "w3", homeSpaceLabel, proto.SessionSpaceHome},
		{sidB, "w3", homeSpaceLabel, proto.SessionSpaceHome},
		{sidC, "w2", "docs", proto.SessionSpaceOrdinary},
		{sidD, "w2", "docs", proto.SessionSpaceOrdinary},
	} {
		s, ok := rows[c.sid]
		if !ok || s.SpaceID != c.space || s.SpaceName != c.name || s.SpaceRole != c.role {
			t.Errorf("%s: space %q %q, role %q (listed %v); want %q %q, role %q", c.sid, s.SpaceID, s.SpaceName,
				s.SpaceRole.PaneSpaceRole(), ok, c.space, c.name, c.role.PaneSpaceRole())
		}
	}
	if s := rows[sidB]; !s.IsSubagent || s.RootSessionID != sidA {
		t.Errorf("%s is no sub-Agent of %s: %v %q", sidB, sidA, s.IsSubagent, s.RootSessionID)
	}
}

// The workspace catalog (workspaces.list: the Agents workspace tree, the board, the task and composer pickers) has no
// row for the home space, nor for another "Persona ~/" workspace of the own server that could take over from it;
// every other workspace keeps its row, herdr's own "~" included.
func TestWorkspaceCatalogLeavesTheHomeSpaceOut(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	snap := homeTestSpaces(cwd, true)
	spaces := snap["snapshot"].(map[string]any)["workspaces"].([]any)
	snap["snapshot"].(map[string]any)["workspaces"] = append(spaces,
		map[string]any{"workspace_id": "w9", "label": homeSpaceLabel, "number": 9},
		map[string]any{"workspace_id": "w4", "label": "~", "number": 4},
		map[string]any{"workspace_id": "w5", "label": "Persona ~", "number": 5})
	f.reply("session.snapshot", snap)
	got, err := n.listWorkspaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, w := range got.Workspaces {
		titles[w.ID] = w.Title
	}
	if want := map[string]string{"w1": "proj", "w2": "docs", "w4": "~", "w5": "Persona ~"}; !maps.Equal(titles, want) {
		t.Errorf("catalog = %v, want %v", titles, want)
	}
}

// A label the node is given for a workspace is never the home space's: exactly "Persona ~/" loses its last "/"; every
// other label is kept as it is.
func TestOrdinarySpaceLabelIsNeverTheHomeSpaces(t *testing.T) {
	for _, c := range [][2]string{{homeSpaceLabel, "Persona ~"}, {"~", "~"}, {"Persona ~", "Persona ~"}, {"proj", "proj"},
		{" Persona ~/", " Persona ~/"}, {"", ""}} {
		if got := ordinarySpaceLabel(c[0]); got != c[1] || homeSpaceCandidate(&herdrHost{}, host.Space{ID: "w1", Label: got}) {
			t.Errorf("ordinarySpaceLabel(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

// A worktree asked for by folder alone (the Assistant's, a task's) never takes the home space as its source and parent,
// even when a home shell sits in the repository and no other workspace holds it: herdr makes it from the folder.
func TestWorktreeFromAFolderNeverOpensUnderTheHomeSpace(t *testing.T) {
	w := worktreeNode(t)
	homeSpace := map[string]any{"workspace_id": "w1", "label": homeSpaceLabel, "number": 1}
	panes := []any{map[string]any{"workspace_id": "w1", "tab_id": "w1:t1", "pane_id": "w1:p1", "cwd": w.repo}}
	w.f.reply("workspace.list", map[string]any{"workspaces": []any{homeSpace}})
	w.f.reply("pane.list", map[string]any{"panes": panes})
	w.f.reply("session.snapshot", snapshot([]any{homeSpace},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "shell", "number": 1}}, nil, panes))
	listSessions(t, w.n)
	w.f.reset()
	if _, err := request(t, w.n, "worktree.create", map[string]any{"cwd": w.repo, "branch": "from-folder",
		"path": filepath.Join(w.home, "from-folder")}); err != nil {
		t.Fatal(err)
	}
	createdFromCwd(t, w, w.repo)
}
