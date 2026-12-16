package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The assistant's kb tools (kbtools): that kb_get applies the component's bounds on what it hands the model
// (#7316; what FoldPeople and FitKBGet themselves answer is tested in internal/assistant/knowledge, kb_get_fit_test.go),
// and what the tools say of a project's review state and sensitive documents (of the project tree: kbtools's own
// tests). What the knowledge base does underneath is the component's (#22701).

func peopleIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("lark-%019d", 7000000000000000000+i)
	}
	return ids
}

// metaOf is the meta.json printed in a kb_get result (between "meta.json:" and the first blank line), decoded.
func metaOf(t *testing.T, out string) map[string]json.RawMessage {
	t.Helper()
	_, rest, ok := strings.Cut(out, "meta.json:\n")
	if !ok {
		t.Fatalf("no meta.json:\n%s", out)
	}
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("meta.json does not end:\n%s", out)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rest[:end+2]), &m); err != nil {
		t.Fatalf("meta.json: %v\n%s", err, out)
	}
	return m
}

// topKeys is the top-level keys of the JSON object raw starts with, in order.
func topKeys(t *testing.T, raw []byte) string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	var keys []string
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, fmt.Sprint(k))
	}
	return strings.Join(keys, ",")
}

// A project a large group chat was linked to: kb_get shows 20 of its 3,000 people, the ranked ones first, says how many
// there are and where the whole list is, and fits; the file, kb.Engine.Get (what the app and web read) and the rest of
// its meta.json stay as they were.
func TestKBGetFoldsALargeProjectsPeople(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	ids := peopleIDs(3000)
	for _, p := range []*kb.Person{
		{ID: ids[2999], Name: "Example Lead", Tagging: kb.Tagging{Relevance: 90}},
		{ID: ids[1500], Name: "Example Owner", Tagging: kb.Tagging{Importance: "P1"}},
		{ID: ids[7], Name: "Example Member", LastSeen: time.Now()},
	} {
		if err := e.Store.PutPerson(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "big", Name: "Big project", Kind: "long", Status: "active", Goal: "ship it",
		People: ids, Chats: []string{"lark-group"}, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "projects", "id": "big"})
	if err != nil {
		t.Fatal(err)
	}
	path := e.Store.Path(kb.KindProject, "big")
	m := metaOf(t, out)
	var shown []string
	if err := json.Unmarshal(m["people"], &shown); err != nil {
		t.Fatal(err)
	}
	// The entry's links reach the fold, so the people they rank come first; which 20 it then shows, in what order, is
	// the component's (TestFoldPeopleRanksTwentyAndLeavesTheRestOfMetaJSON there).
	if len(shown) != 20 || shown[0] != ids[1500] || shown[1] != ids[2999] {
		t.Errorf("people shown:\n%v", shown)
	}
	note := prompts.RenderKBGetPeople(prompts.KBGetPeople{Shown: 20, Total: 3000, Meta: filepath.Join(path, "meta.json")})
	if !strings.Contains(out, "\n}\n"+note+"\n\n") || !strings.Contains(note, "20 of the project's 3000 people") {
		t.Errorf("no note under meta.json:\n%s", out)
	}
	raw, _ := os.ReadFile(filepath.Join(path, "meta.json"))
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil || len(file) != len(m) {
		t.Fatalf("meta.json's keys: %d, the file's %d (%v)", len(m), len(file), err)
	}
	for k, v := range file {
		var a, b bytes.Buffer
		if k == "people" {
			continue
		}
		if json.Compact(&a, v) != nil || json.Compact(&b, m[k]) != nil || a.String() != b.String() {
			t.Errorf("%s: %s, the file has %s", k, m[k], v)
		}
	}
	if printed, stored := topKeys(t, []byte(out[strings.Index(out, "{"):])), topKeys(t, raw); printed != stored {
		t.Errorf("meta.json's keys reordered: %s, the file has %s", printed, stored)
	}
	if n := knowledge.EstTokens(out); n > 2000 {
		t.Errorf("%d tokens", n)
	}
	var stored, got kb.Project
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.People) != 3000 {
		t.Errorf("the file changed: %d people, %v", len(stored.People), err)
	}
	d, err := e.Get(kb.KindProject, "big", 12000)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(d.Meta, &got); err != nil || len(got.People) != 3000 {
		t.Errorf("kb.Engine.Get changed: %d people, %v", len(got.People), err)
	}
}

// oldKBGet is a kb_get result for an entry with only its meta.json, as kb_get wrote it before the bounds.
func oldKBGet(t *testing.T, e *kb.Engine, kind, id string) string {
	t.Helper()
	d, err := e.Get(kind, id, 12000)
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, bytes.TrimSpace(d.Meta), "", "  "); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("Path: %s\n\nmeta.json:\n%s\n\n", d.Path, indented.Bytes())
}

// A project with up to 20 people reads byte for byte as before; one more and it is folded.
func TestKBGetLeavesASmallProjectAsItWas(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	ids := peopleIDs(21)
	for _, p := range []*kb.Project{
		{Slug: "small", Name: "Small", Kind: "short", Status: "active", People: ids[:20], Created: time.Now()},
		{Slug: "none", Name: "None", Kind: "short", Status: "active", Created: time.Now()},
		{Slug: "edge", Name: "Edge", Kind: "short", Status: "active", People: ids, Created: time.Now()},
	} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"small", "none"} {
		out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "projects", "id": id})
		if want := oldKBGet(t, e, kb.KindProject, id); err != nil || out != want {
			t.Errorf("%s:\n%s\nwant\n%s (%v)", id, out, want, err)
		}
	}
	out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "projects", "id": "edge"})
	if err != nil || !strings.Contains(out, "20 of the project's 21 people") {
		t.Errorf("21 people:\n%s (%v)", out, err)
	}
}

// Any other entry past the ceiling, a chat with thousands of members here, is cut at a line's end under it, with the
// line saying how much is left out and where the files are; just under it, an entry reads as before.
func TestKBGetCutsAResultPastTheCeiling(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	for _, c := range []*kb.Chat{
		{ID: "lark-big", Source: "lark", SourceID: "big", Kind: "group", Name: "Big group", People: peopleIDs(3000), Created: time.Now()},
		{ID: "lark-small", Source: "lark", SourceID: "small", Kind: "group", Name: "Small group", People: peopleIDs(30), Created: time.Now()},
	} {
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "chats", "id": "lark-big"})
	if err != nil {
		t.Fatal(err)
	}
	path := e.Store.Path(kb.KindChat, "lark-big")
	if len(out) > knowledge.DefaultKBGetMaxBytes || !utf8.ValidString(out) ||
		!strings.Contains(out, "Path: "+path) || !strings.Contains(out, "[kb_get omitted ") ||
		!strings.Contains(out, "pass offset=") || !strings.Contains(out, `"name": "Big group"`) {
		t.Fatalf("bounded head+tail kb_get mismatch (len=%d):\n%s", len(out), out)
	}
	if page, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "chats", "id": "lark-big", "offset": 200, "max_bytes": 2048}); err != nil || len(page) > 2048 || !strings.Contains(page, "[kb_get page offset=") {
		t.Fatalf("paginated kb_get: len=%d err=%v\n%s", len(page), err, page)
	}
	if out, err := runTool(s, "c1", "kb_get", map[string]any{"kind": "chats", "id": "lark-small"}); err != nil || out != oldKBGet(t, e, kb.KindChat, "lark-small") {
		t.Errorf("a small chat:\n%s (%v)", out, err)
	}
}

func TestGoldenKBGetLines(t *testing.T) {
	golden(t, "kb_get_people", prompts.RenderKBGetPeople(prompts.KBGetPeople{Shown: 20, Total: 3708,
		Meta: "/home/me/.persona/data/projects/sample-project/meta.json"}))
	golden(t, "kb_get_cut", prompts.RenderKBGetCut(prompts.KBGetCut{Chars: 58231, Tokens: 29116,
		Path: "/home/me/.persona/data/chats/lark-sample"}))
}

func TestKBToolsHideOperationReplayMetadata(t *testing.T) {
	service := newKBService(t, newFakeHub())
	store := kbEng(t, service).Store
	if err := store.PutChat(&kb.Chat{ID: "related", Name: "Related chat"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(&kb.Project{Slug: "source", Name: "Source"}); err != nil {
		t.Fatal(err)
	}
	const marker, opID = "_kb_applied_ops", "private-metadata"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(opID)))
	assertPublic := func(result string) {
		t.Helper()
		for _, token := range []string{marker, opID, digest, "kb-op:"} {
			if strings.Contains(result, token) {
				t.Fatalf("internal replay metadata in result: %s", result)
			}
		}
	}
	tool := func(name, args string) string {
		t.Helper()
		result, err := runTool(service, "example", name, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result
	}
	assertPublic(tool("kb_update", `{"kind":"projects","id":"source","name":"Orchard search","log":"Orchard log","chats":["related"],"op_id":"private-metadata"}`))
	assertPublic(tool("kb_update", `{"kind":"projects","id":"source","milestone":{"title":"Ordinary milestone"}}`))
	assertPublic(tool("kb_update", `{"kind":"chats","id":"related","name":"Ordinary name"}`))
	for _, entity := range []struct{ kind, id, expected string }{
		{kb.KindProject, "source", "Ordinary milestone"},
		{kb.KindChat, "related", "Ordinary name"},
	} {
		raw, err := os.ReadFile(store.Path(entity.kind, entity.id, "meta.json"))
		if err != nil || !bytes.Contains(raw, []byte(marker)) {
			t.Fatalf("missing on-disk replay metadata in %s: %s, %v", entity.id, raw, err)
		}
		result := tool("kb_get", fmt.Sprintf(`{"kind":%q,"id":%q}`, entity.kind, entity.id))
		assertPublic(result)
		if !strings.Contains(result, entity.expected) {
			t.Fatalf("ordinary update missing for %s: %s", entity.id, result)
		}
	}
	matches := func(query string) []kb.Match {
		t.Helper()
		w := httptest.NewRecorder()
		service.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/kb/projects/source?q="+url.QueryEscape(query), nil))
		var response struct {
			Matches []kb.Match `json:"matches"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Matches == nil {
			t.Fatalf("HTTP matches for %q: %d %s", query, w.Code, w.Body)
		}
		assertPublic(w.Body.String())
		return response.Matches
	}
	for _, query := range []string{marker, opID, digest, "kb-op:"} {
		result := tool("kb_search", fmt.Sprintf(`{"kind":"projects","query":%q,"messages":false}`, query))
		if strings.Contains(result, "projects/source") || strings.Contains(result, "Orchard") {
			t.Fatalf("MCP search leaked a match for %q: %s", query, result)
		}
		if got := matches(query); len(got) != 0 {
			t.Fatalf("HTTP leaked matches for %q: %+v", query, got)
		}
	}
	result := tool("kb_search", `{"kind":"projects","query":"Orchard","messages":false}`)
	assertPublic(result)
	if !strings.Contains(result, "Orchard log") || len(matches("Orchard")) != 2 {
		t.Fatalf("search lost visible metadata or log: %s", result)
	}
	result = tool("kb_get", `{"kind":"projects","id":"source","section":"log"}`)
	assertPublic(result)
	if !strings.Contains(result, "Orchard log") {
		t.Fatalf("log pagination lost visible evidence: %s", result)
	}
}

type projectSourceModel struct{}

func (projectSourceModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	return json.Unmarshal([]byte(`{"summary":"Original project summary","one_line":"Original one line"}`), out)
}

// kb_list and kb_get say a project needs review and why, and kb_update refuses a field it does not take and a write a
// reference-only project refuses. Over HTTP and RPC the freshness and the policy are the component's
// (TestKBProjectFreshnessHTTPAndRPC there).
func TestKBProjectFreshnessTools(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	e.Model, e.ModelFor = projectSourceModel{}, nil
	callTool := func(name, raw string) string {
		t.Helper()
		out, err := runTool(s, "example", name, json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	callTool("kb_update", `{"kind":"projects","id":"garden","log":"Original evidence"}`)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refresh = %d", n)
	}
	callTool("kb_update", `{"kind":"projects","id":"garden","summary":"Owner summary","log":"Newer evidence"}`)
	for name, args := range map[string]string{"kb_list": `{"kind":"projects","include_provenance":true}`, "kb_get": `{"kind":"projects","id":"garden"}`} {
		out := callTool(name, args)
		for _, want := range []string{`"needs_review":true`, `"review_reason":"summary_edited"`, `"timeline_through":`, `"review_by":"persona"`, `"uncovered_evidence_count":1`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s is missing %s: %s", name, want, out)
			}
		}
	}
	for _, a := range []string{`{"kind":"projects","id":"garden","one_line":"fake"}`, `{"kind":"projects","id":"garden","writer":"fake"}`} {
		if _, err := runTool(s, "example", "kb_update", json.RawMessage(a)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("unsupported update field accepted: %s (%v)", a, err)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/kb/projects/garden",
		strings.NewReader(`{"project_mode":"reference-only","source_urls":["https://example.org/garden"],"aliases":["Garden notes"]}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("could not set reference-only: %d %s", w.Code, w.Body)
	}
	if _, err := runTool(s, "example", "kb_update", json.RawMessage(`{"kind":"projects","id":"Garden notes","summary":"Forbidden summary"}`)); err == nil || !strings.Contains(err.Error(), "reference-only") {
		t.Fatalf("tool bypassed the boundary: %v", err)
	}
}

// The grants the root gives by an extension's trust (extensionGrantOf, the component's ExtensionGrant) decide which
// sensitive documents it reads: a granted category and no more, and nothing explicitly sensitive without a category
// (kbDocInfoUse, extension_trust.go). The assistant's kb tools gate them by the reader: the owner's own assistant
// finds and reads a sensitive document, an outward reader neither finds nor reads one. The writes and the gating over
// RPC and HTTP are the component's (TestKBPutDocRPCAndHTTPAndSensitivityGating there).
func TestKBSensitiveDocsThroughTheRoot(t *testing.T) {
	store := &trustMemStore{infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}}
	s := kbServiceOn(t, newFakeHub(), store, t.TempDir(), nil)
	ctx := context.Background()
	setTestExtensionTrust(t, ctx, store, "enkeep-memory", assistantwire.ExtensionTrustOwner, nil)
	setTestExtensionTrust(t, ctx, store, "health-reader", assistantwire.ExtensionTrustThirdParty, []string{"health"})
	setTestExtensionTrust(t, ctx, store, "plain-reader", assistantwire.ExtensionTrustThirdParty, nil)
	e := kbEng(t, s)
	for _, d := range []kb.DocWrite{
		{ID: "wearable-weekly-2000-w01", Title: "Wearable Weekly 2000-W01", Summary: "Recovery 50%", Body: "HealthTokenSecret HRV 50ms", Category: "health"},
		{ID: "finance-2026-11", Title: "Monthly Bills 2026-11", Body: "FinanceTokenSecret total 1200", Category: "finance"},
		{ID: "private-note", Title: "Private Reflection", Body: "PrivateTokenSecret personal reflection", Sensitive: true},
		{ID: "public-notes", Title: "Team Notes", Body: "PublicTokenOpen sprint retro", Category: "notes"},
	} {
		if _, err := e.PutUserDoc(d, time.Now()); err != nil {
			t.Fatalf("put %s: %v", d.ID, err)
		}
	}
	reads := func(ext, id string) bool {
		t.Helper()
		_, ok, err := s.knowledge.Request(assistantwire.WithEntriesReader(ctx, ext), assistantwire.MethodKBGet, json.RawMessage(`{"kind":"docs","id":"`+id+`"}`))
		if !ok {
			t.Fatal("kb.get not handled")
		}
		return err == nil
	}
	// private-note is sensitive with no category (kbDocInfoUse: the information is not known): only an owner-trusted
	// extension reads it, a granted third party no more than a plain one.
	for ext, want := range map[string]map[string]bool{
		"plain-reader":  {"wearable-weekly-2000-w01": false, "finance-2026-11": false, "private-note": false, "public-notes": true},
		"health-reader": {"wearable-weekly-2000-w01": true, "finance-2026-11": false, "private-note": false, "public-notes": true},
		"enkeep-memory": {"wearable-weekly-2000-w01": true, "finance-2026-11": true, "private-note": true, "public-notes": true},
	} {
		for id, read := range want {
			if got := reads(ext, id); got != read {
				t.Errorf("kb.get(%s, %s) read %v, want %v", ext, id, got, read)
			}
		}
	}

	if out, err := s.toolKB(ctx, "kb_search", json.RawMessage(`{"query":"HealthTokenSecret","kind":"docs","messages":false}`)); err != nil || !strings.Contains(out, "wearable-weekly-2000-w01") {
		t.Fatalf("user assistant kb_search health: %q %v", out, err)
	}
	if out, err := s.toolKB(ctx, "kb_get", json.RawMessage(`{"kind":"docs","id":"wearable-weekly-2000-w01"}`)); err != nil || !strings.Contains(out, "HealthTokenSecret") || !strings.Contains(out, "Recovery 50%") {
		t.Fatalf("user assistant kb_get health: %q %v", out, err)
	}
	outwardCtx := withOutwardReader(ctx)
	if out, err := s.toolKB(outwardCtx, "kb_search", json.RawMessage(`{"query":"HealthTokenSecret","messages":false}`)); err != nil || strings.Contains(out, "wearable-weekly-2000-w01") {
		t.Fatalf("outward kb_search leaked health doc: %q %v", out, err)
	}
	if out, err := s.toolKB(outwardCtx, "kb_list", json.RawMessage(`{"kind":"docs"}`)); err != nil || strings.Contains(out, "wearable-weekly-2000-w01") || !strings.Contains(out, "public-notes") {
		t.Fatalf("outward kb_list leaked sensitive doc: %q %v", out, err)
	}
	if _, err := s.toolKB(outwardCtx, "kb_get", json.RawMessage(`{"kind":"docs","id":"wearable-weekly-2000-w01"}`)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("outward kb_get health doc = %v, want ErrNotFound", err)
	}
	if out, err := s.toolKB(outwardCtx, "kb_get", json.RawMessage(`{"kind":"docs","id":"public-notes"}`)); err != nil || !strings.Contains(out, "PublicTokenOpen") {
		t.Fatalf("outward kb_get public doc failed: %q %v", out, err)
	}
}
