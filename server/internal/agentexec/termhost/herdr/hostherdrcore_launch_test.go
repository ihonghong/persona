package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func appDoc(folder string) map[string]any {
	return map[string]any{"spaces": []any{map[string]any{"id": "S1", "name": "", "folder": folder, "tabs": []any{
		map[string]any{"id": "T1", "name": "", "root": map[string]any{"id": "T1", "type": "row", "children": []any{
			map[string]any{"id": "P1", "type": "block", "content": map[string]any{"terminal": "t1"}},
		}}},
	}}}, "sidebar": map[string]any{"width": 240}}
}

func docOf(t *testing.T, hc *fakeHC) map[string]any {
	t.Helper()
	hc.mu.Lock()
	b, _ := json.Marshal(hc.doc)
	hc.mu.Unlock()
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func layoutSpaces(d map[string]any) []map[string]any {
	var out []map[string]any
	for _, s := range d["spaces"].([]any) {
		out = append(out, s.(map[string]any))
	}
	return out
}

func layoutTabs(space map[string]any) []map[string]any {
	var out []map[string]any
	for _, t := range space["tabs"].([]any) {
		out = append(out, t.(map[string]any))
	}
	return out
}

func TestHerdrCoreNewSpaceAfterAConflict(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/elsewhere")
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 {
			d := appDoc("/elsewhere")
			d["spaces"] = append(d["spaces"].([]any), map[string]any{"id": "S9", "name": "app", "folder": "", "tabs": []any{}})
			hc.doc, hc.docVer = d, hc.docVer+1
			return hcFail{"conflict"}
		}
		if v, _ := p["version"].(float64); v != hc.docVer {
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	h := hcHost(hc)
	ctx := context.Background()
	c, err := h.CreateSpace(ctx, "/work/api", "api")
	if err != nil {
		t.Fatal(err)
	}
	sp := layoutSpaces(docOf(t, hc))
	if sets != 2 || len(sp) != 3 || sp[1]["id"] != "S9" {
		t.Fatalf("doc.set %d times, spaces %v", sets, sp)
	}
	if sp[2]["id"] != c.SpaceID || !strings.HasPrefix(c.SpaceID, "sp") || len(c.SpaceID) != 34 || sp[2]["folder"] != "/work/api" ||
		sp[2]["name"] != "" || len(layoutTabs(sp[2])) != 1 || layoutTabs(sp[2])[0]["id"] != c.SlotID || c.Pane.ID != "t101" {
		t.Errorf("created %+v in %v", c, sp[2])
	}
	if err := h.RenameSlot(ctx, c.SlotID, "review"); err != nil {
		t.Fatal(err)
	}
	if err := h.RenameSpace(ctx, c.SpaceID, "backend"); err != nil {
		t.Fatal(err)
	}
	sp = layoutSpaces(docOf(t, hc))
	if sp[2]["name"] != "backend" || layoutTabs(sp[2])[0]["name"] != "review" || sp[0]["name"] != "" {
		t.Errorf("renamed: %v", sp)
	}
	if err := h.RenameSlot(ctx, "tb-gone", "x"); err == nil {
		t.Error("renamed a tab the app does not have")
	}
	if err := h.RenameSpace(ctx, dirSpace+"/work", "x"); !errors.Is(err, host.ErrUnsupported) {
		t.Errorf("rename of a directory group: %v", err)
	}
}

func TestHerdrCoreUnknownLayoutIsNotWritten(t *testing.T) {
	for name, doc := range map[string]any{
		"none":           nil,
		"spaces not set": map[string]any{"spaces": map[string]any{}},
		"tab without id": map[string]any{"spaces": []any{map[string]any{"id": "S1", "folder": "/x", "tabs": []any{map[string]any{"root": map[string]any{}}}}}},
	} {
		hc := newFakeHC(t)
		hc.doc = doc
		h := hcHost(hc)
		c, err := h.CreateSlot(context.Background(), "", "/work/api", "agent-1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.SpaceID != dirSpace+"/work/api" || c.SlotID != "" || c.Pane.ID != "t101" {
			t.Errorf("%s: created %+v", name, c)
		}
		if r := hc.trace("terminal.run"); len(r) != 1 || strings.Contains(r[0], "labels") {
			t.Errorf("%s: terminal.run %v", name, r)
		}
		if s := hc.trace("doc.set"); len(s) != 0 {
			t.Errorf("%s: wrote %v", name, s)
		}
		if err := h.RenameSpace(context.Background(), "S1", "x"); !errors.Is(err, host.ErrUnsupported) {
			t.Errorf("%s: rename %v", name, err)
		}
	}
}

func TestHerdrCoreStartRefusals(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/x")
	h := hcHost(hc)
	if _, err := h.CreateSlot(context.Background(), "S404", "/x", "agent-1"); !errors.Is(err, host.ErrNotDelivered) {
		t.Errorf("gone space: %v", err)
	}
	if r := hc.trace("terminal.run"); len(r) != 0 {
		t.Errorf("started %v", r)
	}
	hc.handle("doc.set", func(map[string]any) any { return hcFail{"unavailable"} })
	if _, err := h.CreateSlot(context.Background(), "S1", "/x", "agent-1"); err == nil {
		t.Error("a terminal the document did not take")
	}
	if k := hc.trace("terminal.kill"); len(k) != 1 || !strings.Contains(k[0], "t101") {
		t.Errorf("not ended: %v", k)
	}
}

func TestHerdrCoreRunOnlyIntoAShell(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	hc.setTerminals(hcTerminal("t1", "", "", 50, "zsh", "/x", "", "", ""), hcTerminal("t2", "claude-code", "idle", 60, "claude", "/x", "", "", ""))
	ref := func(id string) host.PaneRef { return host.PaneRef{Kind: host.HerdrCore, ID: id} }
	if err := h.Run(context.Background(), ref("t1"), "claude --session-id x"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"t2", "t9"} {
		if err := h.Run(context.Background(), ref(p), "claude"); !errors.Is(err, host.ErrNotDelivered) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if s := hc.trace("terminal.send"); len(s) != 1 || !strings.Contains(s[0], `"terminal":"t1"`) {
		t.Errorf("terminal.send %v", s)
	}
}

func TestHerdrCoreUnknownForegroundRefusesStart(t *testing.T) {
	for _, foreground := range []any{nil, map[string]any{}, map[string]any{"name": "unknown"}} {
		hc := newFakeHC(t)
		term := hcTerminal("t1", "", "", 50, "zsh", "/work", "", "", "")
		term["foreground"] = foreground
		hc.setTerminals(term)
		err := hcHost(hc).Run(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "true start")
		if !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.send")) != 0 {
			t.Errorf("foreground %v: error %v, sends %v", foreground, err, hc.trace("terminal.send"))
		}
	}
}

func TestHerdrCoreExplicitSpaceNeedsLayout(t *testing.T) {
	for name, doc := range map[string]any{"missing": nil, "unknown": map[string]any{"spaces": "new format"}} {
		t.Run(name, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = doc
			created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work/api", "agent")
			if created != nil || !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.run", "doc.set")) != 0 {
				t.Fatalf("created %+v, error %v, calls %v", created, err, hc.trace())
			}
		})
	}
}

func TestHerdrCoreConcurrentSpaceReused(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = map[string]any{"spaces": []any{}}
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 {
			hc.doc, hc.docVer = appDoc("/work/api"), hc.docVer+1
			hc.terms[0]["labels"].(map[string]any)[herdrSeenLabel] = "7"
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	created, err := hcHost(hc).CreateSpace(context.Background(), "/work/api", "api")
	if err != nil {
		t.Fatal(err)
	}
	spaces := layoutSpaces(docOf(t, hc))
	if len(spaces) != 1 || created.SpaceID != "S1" || len(layoutTabs(spaces[0])) != 2 {
		t.Fatalf("created %+v, spaces %v", created, spaces)
	}
	term, err := hcHost(hc).RawTerminal(context.Background(), created.Pane.ID)
	if err != nil {
		t.Fatal(err)
	}
	if term.Labels[herdrSpaceLabel] != "S1" || term.Labels[herdrTabLabel] != created.SlotID || term.Labels[herdrWhereLabel] != "api / 2" || term.Labels[herdrSeenLabel] != "7" {
		t.Errorf("labels %v", term.Labels)
	}
}

func TestHerdrCorePlacementCleanupErrors(t *testing.T) {
	for _, kind := range []string{"unavailable", "still live"} {
		t.Run(kind, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = appDoc("/work")
			hc.handle("doc.set", func(map[string]any) any { return hcFail{"conflict"} })
			hc.handle("terminal.kill", func(map[string]any) any {
				if kind == "still live" {
					return map[string]any{"state": "live"}
				}
				return hcFail{kind}
			})
			created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
			if created != nil || err == nil || !strings.Contains(err.Error(), "conflict") || !strings.Contains(err.Error(), "cleanup of t101 failed") {
				t.Fatalf("created %+v, error %v", created, err)
			}
			if len(hc.trace("doc.set")) != layoutTries || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("terminal.send")) != 0 {
				t.Errorf("calls %v", hc.trace())
			}
		})
	}
}

func TestHerdrCoreUnknownOpenedShellIsClosed(t *testing.T) {
	for _, argv := range [][]string{nil, {"unknown"}} {
		hc := newFakeHC(t)
		hc.doc = appDoc("/work")
		hc.handle("terminal.run", func(map[string]any) any { return map[string]any{"address": "t1", "argv": argv} })
		created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
		if created != nil || !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("terminal.send", "doc.set")) != 0 {
			t.Errorf("argv %v: created %+v, error %v, calls %v", argv, created, err, hc.trace())
		}
	}
}

func TestHerdrCorePlacementChangesBeforeCommit(t *testing.T) {
	for _, scenario := range []string{"space removed", "layout removed", "label refused"} {
		t.Run(scenario, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = appDoc("/work")
			hc.handle("terminal.run", func(p map[string]any) any {
				hc.mu.Lock()
				defer hc.mu.Unlock()
				switch scenario {
				case "space removed":
					hc.doc = map[string]any{"spaces": []any{}}
				case "layout removed":
					hc.doc = nil
				case "label refused":
					layoutSpaces(hc.doc.(map[string]any))[0]["name"] = "Renamed"
				}
				term := hcTerminal("t1", "", "", 50, "zsh", "/work", "", "", "")
				term["labels"] = p["labels"]
				return term
			})
			hc.handle("terminal.label", func(map[string]any) any { return hcFail{"unavailable"} })
			created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work", "agent")
			if created != nil || err == nil || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("doc.set", "terminal.send")) != 0 {
				t.Errorf("created %+v, error %v, calls %v", created, err, hc.trace())
			}
		})
	}
}

func TestHerdrCoreExplicitSpaceStaysSelectedOnConflict(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/elsewhere")
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 {
			doc := appDoc("/work/api")
			layoutSpaces(doc)[0]["id"] = "S2"
			doc["spaces"] = append(doc["spaces"].([]any), layoutSpaces(appDoc("/elsewhere"))[0])
			hc.doc, hc.docVer = doc, hc.docVer+1
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work/api", "agent")
	if err != nil {
		t.Fatal(err)
	}
	spaces := layoutSpaces(docOf(t, hc))
	if created.SpaceID != "S1" || len(layoutTabs(spaces[0])) != 1 || len(layoutTabs(spaces[1])) != 2 {
		t.Fatalf("created %+v, spaces %v", created, spaces)
	}
}
