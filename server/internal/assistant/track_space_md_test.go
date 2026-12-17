//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
)

func documentService(t *testing.T) (*Service, *fakeHub, *spaceMDNode) {
	s, f, n := spaceMDService(t)
	st := repositorystore.New(todoTestDB(t))
	if err := st.InsertTrack(t.Context(), db.Track{Slug: "qa-plain", Kind: trackKindSpace, Title: "QA plain", Template: trackTemplateSpace}); err != nil {
		t.Fatal(err)
	}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	return s, f, n
}
func waitDocument(t *testing.T, s *Service) {
	if err := s.spaceDocs().Wait(t.Context(), "qa-plain"); err != nil {
		t.Fatal(err)
	}
}

func TestTrackSpaceMDRoutes(t *testing.T) {
	s, f, n := documentService(t)
	trackDir := path.Join(compat.StateDir, "tracks/qa-plain")

	w := serve(s, http.MethodGet, "/api/v1/assistant/tracks/qa-plain/space-md", "")
	got := pureCoreJSON[assistantwire.SpaceMD](t, w.Body.Bytes())
	if w.Code != http.StatusOK || got.Revision != 1 || got.Content != n.content || got.Digest == "" || strings.Contains(w.Body.String(), "refused") {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if c := n.calls[0]; c.Op != assistantwire.SpaceMDGet || c.Dir != trackDir || c.Slug != "qa-plain" {
		t.Errorf("node call: %+v", c)
	}
	for _, slug := range []string{"qa-unknown", "qa-elsewhere", "qa-gone", "qa-health-like", SpaceHealth} {
		if w := serve(s, http.MethodGet, "/api/v1/assistant/tracks/"+slug+"/space-md", ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", slug, w.Code)
		}
	}

	edited := strings.Replace(n.content, "# QA plain\n", "# QA plain\n\nAnswer with sources.\n", 1)
	body, _ := json.Marshal(assistantwire.SpaceMDPut{Content: edited, BaseDigest: got.Digest})
	for _, role := range []string{roleExtension, "scoped"} {
		for method, suffix := range map[string]string{"POST": "/adopt", "PUT": ""} {
			if w := serveAs(s, role, method, "/api/v1/assistant/tracks/qa-plain/space-md"+suffix, string(body)); w.Code != http.StatusForbidden || len(n.calls) != 1 || len(f.prepared) != 0 {
				t.Errorf("%s: %d, want 403", role, w.Code)
			}
		}
	}
	w = serve(s, http.MethodPut, "/api/v1/assistant/tracks/qa-plain/space-md", string(body))
	waitDocument(t, s)
	put := pureCoreJSON[assistantwire.SpaceMD](t, w.Body.Bytes())
	if w.Code != http.StatusOK || put.Content != edited || n.content != edited {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	c := n.calls[len(n.calls)-1]
	if c.Op != assistantwire.SpaceMDPutHuman || c.Dir != trackDir || c.BaseDigest != got.Digest || len(f.prepared) != 1 || f.prepared[0]["dir"] != trackDir {
		t.Errorf("after the write: prepared %v, want the track", f.prepared)
	}
}

func TestSpaceStateUpdateTool(t *testing.T) {
	s, _, n := documentService(t)
	ctx := t.Context()
	if toolListed(s.Tools(ctx), spaceStateTool) || !toolListed(s.ToolsFor(ctx, "server", "plain-00-0000"), spaceStateTool) ||
		!toolListed(s.sessionMCPTools(ctx, "server", "plain-00-0000", true, false), spaceStateTool) {
		t.Fatal("incorrect state tool visibility")
	}
	for _, sid := range []string{"main-0000-0000", "sleep-000-0000"} {
		if toolListed(s.sessionMCPTools(ctx, "server", sid, true, false), spaceStateTool) {
			t.Errorf("%s is offered space_state_update", sid)
		}
	}

	res := s.mcpCall(ctx, "server", "plain-00-0000", spaceStateTool, json.RawMessage(`{"text":"Budget drafted.\n"}`), true)
	waitDocument(t, s)
	if res.IsError || len(n.calls) != 3 {
		t.Fatalf("from the space: %+v, %d calls", res, len(n.calls))
	}
	if c := n.calls[2]; c.Op != assistantwire.SpaceMDPutState || c.State != "Budget drafted." || c.Slug != "qa-plain" ||
		c.Dir != path.Join(compat.StateDir, "tracks/qa-plain") {
		t.Errorf("node call: %+v", c)
	}

	for _, tc := range []struct{ sid, args string }{
		{"main-0000-0000", `{"text":"x"}`},
		{"sleep-000-0000", `{"text":"x"}`},
		{"plain-00-0000", `{"text":"` + strings.Repeat("x", assistantwire.SpaceMDStateMax+1) + `"}`},
		{"plain-00-0000", `{"text":"x","extra":1}`},
		{"plain-00-0000", `{"state":"x"}`},
	} {
		if out, isErr := spaceTool(t, s, tc.sid, spaceStateTool, tc.args); !isErr {
			t.Errorf("%s %.40s: not refused: %s", tc.sid, tc.args, out)
		}
	}
	if res := s.mcpCall(ctx, "server", "main-0000-0000", spaceStateTool, json.RawMessage(`{"text":"x"}`), true); !res.IsError {
		t.Error("the main chat's call: not refused")
	}
	if len(n.calls) != 3 {
		t.Errorf("refused calls reached the node: %+v", n.calls)
	}
}

func TestSpaceStateUpdateFromTheSpaceKindsOwnConversation(t *testing.T) {
	s, _, n := documentService(t)
	ctx := t.Context()
	const sid = "plain-00-0000"
	call := func() (string, bool) {
		out, bad := spaceTool(t, s, sid, spaceStateTool, `{"text":"Migrated: notes and decisions."}`)
		waitDocument(t, s)
		return out, bad
	}

	s.originSet(ctx, "server", sid, OriginExtension, testSpaceKindOwner, testSpaceKindOwner)
	if !s.outwardReader(ctx, "server", sid) {
		t.Fatal("the fixture's conversation is not an outward reader: the test no longer reproduces the refusal")
	}
	if out, isErr := call(); isErr || len(n.calls) != 3 || n.calls[2].Op != assistantwire.SpaceMDPutState || n.calls[2].State != "Migrated: notes and decisions." || n.calls[2].Slug != "qa-plain" {
		t.Fatalf("the space's own conversation: %s, %d node calls", out, len(n.calls))
	}

	for _, tc := range []struct{ name, machine, origin, ext string }{
		{"another extension", "server", OriginExtension, "other-ext"},
		{"a Feishu /agent", "server", OriginLarkAgent, testSpaceKindOwner},
		{"the inbox's twin", "server", OriginInbox, ""},
		{"another machine", "elsewhere", OriginExtension, testSpaceKindOwner},
	} {
		s.originSet(ctx, tc.machine, sid, tc.origin, tc.ext, tc.ext)
		calls := len(n.calls)
		if out, isErr := call(); !isErr || len(n.calls) != calls {
			t.Errorf("%s: not refused: %s", tc.name, out)
		} else if strings.Contains(out, "inside a space") {
			t.Errorf("%s: refused as outside the space: %s", tc.name, out)
		}
	}

	s.originSet(ctx, "server", sid, OriginExtension, testSpaceKindOwner, testSpaceKindOwner)
	s.trackKindsExt = ownerlessTrackKinds{}
	s.tracksChanged()
	calls := len(n.calls)
	if out, isErr := call(); !isErr || len(n.calls) != calls {
		t.Errorf("an ownerless kind: not refused: %s", out)
	}

	installTestTrackKinds(s)
	s.tracksChanged()
	s.originSet(ctx, "server", sid, OriginUser, "", "")
	if out, isErr := call(); isErr || len(n.calls) != calls {
		t.Errorf("the user's conversation: %s", out)
	}
}

func TestIsolatedSpaceTrust(t *testing.T) {
	s, _, _ := spaceMDService(t)
	ctx, id, h := t.Context(), "sleep-000-0000", secondOpinionHost{s: s}
	if h.IsolatedSpace(ctx, "node-b", id) {
		t.Fatal("untrusted review")
	}
	s.originSet(ctx, "node-b", id, OriginUser, "", "")
	if !h.IsolatedSpace(ctx, "node-b", id) {
		t.Fatal("trusted review")
	}
}

func TestSpaceToolsTrust(t *testing.T) {
	s, _, _ := spaceMDService(t)
	ctx, id := t.Context(), "plain-00-0000"
	if toolListed(s.spaceTools(ctx, "node-b", id), spaceStateTool) {
		t.Fatal("untrusted session")
	}
	s.originSet(ctx, "node-b", id, OriginUser, "", "")
	if !toolListed(s.spaceTools(ctx, "node-b", id), spaceStateTool) {
		t.Fatal("trusted session")
	}
}

type ownerlessTrackKinds struct{}

func (ownerlessTrackKinds) DomainTrackKindsJSON(ctx context.Context) (json.RawMessage, error) {
	raw, err := testTrackKinds{}.DomainTrackKindsJSON(ctx)
	return json.RawMessage(strings.ReplaceAll(string(raw), testSpaceKindOwner, "")), err
}

func TestTrackSpaceMDPrepare(t *testing.T) {
	for _, mode := range []string{"work", "oversize", "provisional", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			s, f, n := documentService(t)
			ctx := t.Context()
			n.offline = mode == "provisional" || mode == "malformed"
			switch mode {
			case "work":
				f.hello.Assistant.WorkMachines = []string{"server"}
			case "oversize":
				n.content = strings.Repeat("x", 65537)
			case "malformed":
				if err := s.spaceDocs().PutState(ctx, "qa-plain", "progress"); err != nil {
					t.Fatal(err)
				}
				waitDocument(t, s)
				n.offline, n.content = false, "handwritten"
			}
			if _, err := s.prepareSpace(ctx, "server", "qa-plain"); err != nil || len(f.prepared) != 1 {
				t.Fatal(err, f.prepared)
			}
			waitDocument(t, s)
			for _, c := range n.calls {
				if mode == "work" || c.Op != assistantwire.SpaceMDGet {
					t.Fatal(n.calls)
				}
			}
		})
	}
}
