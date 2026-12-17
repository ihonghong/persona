package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The main chat's picker says what it can't run here and why; hidden launchers stay out, and so does what runs.
func TestMainChatPickerListsWhatItCantRun(t *testing.T) {
	s, _ := pickFixture(t)
	stored := s.StoredLaunchers(context.Background())
	putLaunchers(t, s, append(stored,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "resp", Kind: "api", API: "responses", BaseURL: "https://r.example", Model: "x"}, DisplayName: "Resp API"},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "chat", Kind: "api", API: "chat", BaseURL: "https://c.example", Model: "x"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "msgs", Kind: "api", API: "messages", BaseURL: "https://m.example", Model: "x"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "far-resp", Kind: "api", API: "responses", BaseURL: "https://f.example", Model: "x"}, Share: ShareNone})...)
	if err := s.PutSetting(context.Background(), LaunchersHiddenKey, []string{"traex"}); err != nil {
		t.Fatal(err)
	}
	r := appRequestM8(t, s, "GET", "/api/v1/machines/server/launchers?purpose=assistant", "", "en")
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct {
		Launchers   []assistantwire.ConfiguredLauncher `json:"launchers"`
		Unavailable []UnavailableLauncher              `json:"unavailable"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range out.Unavailable {
		got = append(got, u.Name+":"+u.Kind+":"+u.Agent+":"+u.API+":"+u.Code)
		if u.Reason == "" {
			t.Errorf("%s has no reason", u.Name)
		}
	}
	want := []string{
		"cc-relay:launcher:claude::not_main_chat",
		"far:launcher:::launcher_out_of_scope",
		"own:launcher:::launcher_own_service",
		"resp:api::responses:api_protocol",
		"chat:api::chat:api_protocol",
		"far-resp:api::responses:api_protocol",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unavailable:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, u := range out.Unavailable {
		switch u.Name {
		case "resp":
			if u.DisplayName != "Resp API" || !strings.Contains(u.Reason, "Responses API") {
				t.Errorf("resp: %+v", u)
			}
		case "chat":
			if !strings.Contains(u.Reason, "Chat Completions API") {
				t.Errorf("chat: %+v", u)
			}
		case "far":
			if !strings.Contains(u.Reason, "Settings › Model providers") {
				t.Errorf("far: %+v", u)
			}
		}
	}
	for _, l := range out.Launchers {
		if slices.ContainsFunc(out.Unavailable, func(u UnavailableLauncher) bool { return u.Name == l.Name }) {
			t.Errorf("%s is both listed and unavailable", l.Name)
		}
	}
	if !slices.ContainsFunc(out.Launchers, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == "msgs" }) {
		t.Error("a Messages API provider is not listed")
	}
	// In the request's language. New Agent's picker lists only what its own-service rule leaves out here (#8109): the
	// rest are the main chat's reasons, or a scope the user chose.
	if w := appRequestM8(t, s, "GET", "/api/v1/machines/server/launchers?purpose=assistant", "", "zh-Hans"); !strings.Contains(w.Body.String(), "跑不了助手对话") {
		t.Fatalf("zh-Hans: %s", w.Body.String())
	}
	r = request(s, "GET", "/api/v1/machines/server/launchers?purpose=agent.new", "")
	out.Unavailable = nil
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Unavailable) != 1 || out.Unavailable[0].Name != "own" || out.Unavailable[0].Code != proto.CodeLauncherOwnService {
		t.Fatalf("agent.new: %s", r.Body.String())
	}
}

// The book keeps at most maxModelPicks picks, dropping the oldest.
func TestModelPicksAreBounded(t *testing.T) {
	s, _ := pickFixtureM8(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	for i := range MaxModelPicks + 2 {
		id := "c" + strconv.Itoa(i)
		if err := s.SetModelPick(ctx, id, &ModelPick{MachineID: "server", Launcher: "claude", At: start.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	picks, _ := s.ModelPicksSet()
	if len(picks) != MaxModelPicks {
		t.Fatalf("%d picks", len(picks))
	}
	for _, p := range picks {
		if p.At.Before(start.Add(2 * time.Second)) {
			t.Fatalf("an oldest pick stayed: %v", p.At)
		}
	}
}

// Past maxModelPicks the oldest go, but never the main conversation's, however old.
func TestModelPicksKeepTheMainConversations(t *testing.T) {
	s, _ := pickFixtureM8(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	if err := s.SetModelPick(ctx, "main", &ModelPick{MachineID: "server", Launcher: "cx", At: start}); err != nil {
		t.Fatal(err)
	}
	for i := range MaxModelPicks + 1 {
		if err := s.SetModelPick(ctx, "c"+strconv.Itoa(i), &ModelPick{MachineID: "server", Launcher: "claude", At: start.Add(time.Duration(i+1) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	picks, _ := s.ModelPicksSet()
	if _, ok := picks["main"]; !ok || len(picks) != MaxModelPicks {
		t.Fatalf("main kept: %v, %d picks", ok, len(picks))
	}
	if _, ok := picks["c0"]; ok {
		t.Fatal("the oldest other pick stayed")
	}
}

// The refusals that reach people are in their language.
func TestModelPickErrorsAreTranslated(t *testing.T) {
	s, _ := pickFixtureM8(t)
	if r := appRequestM8(t, s, "PUT", "/api/v1/assistant/conversations/bad%20id/model", `{"launcher":"claude"}`, "zh-Hans"); r.Code != 400 || !strings.Contains(r.Body.String(), "对话") {
		t.Fatalf("bad id: %d %s", r.Code, r.Body.String())
	}
	if r := appRequestM8(t, s, "DELETE", "/api/v1/assistant/conversations/bad%20id/model", "", "zh-Hans"); r.Code != 400 || !strings.Contains(r.Body.String(), "对话") {
		t.Fatalf("bad id (DELETE): %d %s", r.Code, r.Body.String())
	}
	st := s.host.Store().(*platformtest.MemStore)
	st.FailKey(ModelPicksKey, errors.New("database down"))
	s.modelPicks = ModelPickBook{}
	// A pick on main's own connection reaches the book (native claude would leave gw's private profile).
	if r := appRequestM8(t, s, "PUT", "/api/v1/assistant/conversations/main/model", `{"launcher":"gw","model":"m1"}`, "zh-Hans"); r.Code != http.StatusInternalServerError || !strings.Contains(r.Body.String(), "模型") {
		t.Fatalf("unreadable book: %d %s", r.Code, r.Body.String())
	}
}

// gatedStore holds writes of the picks until open is closed, telling entered when one comes.
type gatedStore struct {
	*platformtest.MemStore
	entered, open chan struct{}
}

func (g *gatedStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == ModelPicksKey {
		g.entered <- struct{}{}
		<-g.open
	}
	return g.MemStore.PutSetting(ctx, key, v)
}

// Reading the picks (every snapshot, every message) does not wait on a pick being written to the database.
func TestPicksReadWhileOneIsWritten(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &gatedStore{MemStore: &platformtest.MemStore{}, entered: make(chan struct{}, 1), open: make(chan struct{})}
	s := newServiceOnM8(t, f, st)
	if _, ok := s.ModelPicksSet(); !ok {
		t.Fatal("book unreadable")
	}
	done := make(chan error, 1)
	go func() {
		done <- s.SetModelPick(context.Background(), "main", &ModelPick{MachineID: "server", Launcher: "claude", At: time.Now()})
	}()
	<-st.entered
	read := make(chan struct{})
	go func() {
		s.ModelPicksSet()
		s.ModelPickOf(context.Background(), "server", "main")
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		close(st.open)
		t.Fatal("reading the picks waited on the database write")
	}
	close(st.open)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p, ok := s.ModelPickOf(context.Background(), "server", "main"); !ok || p.Launcher != "claude" {
		t.Fatalf("after the write: %+v %v", p, ok)
	}
}

// writeWatch is a hub that, as each snapshot is published, records whether a pick change still held the book's write
// lock (a publish under it holds up every other change, and anything the publish waits on).
type writeWatch struct {
	*serviceHost
	s    *Component
	held []bool
}

func (h *writeWatch) Publish(ctx context.Context) {
	if h.s != nil {
		free := h.s.modelPicks.Write.TryLock()
		if free {
			h.s.modelPicks.Write.Unlock()
		}
		h.serviceHost.mu.Lock()
		h.held = append(h.held, !free)
		h.serviceHost.mu.Unlock()
	}
	h.serviceHost.Publish(ctx)
}

// A pick change tells the apps after it let go of the book.
func TestModelPickPublishesOutsideTheWriteLock(t *testing.T) {
	f := newFakeHub().withMachine()
	h := &writeWatch{serviceHost: f}
	st := &platformtest.MemStore{}
	s := newServiceOnM8(t, f, st)
	s.host = h
	h.s = s
	if err := s.SetModelPick(context.Background(), "side", &ModelPick{MachineID: "server", Launcher: "claude", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(h.held) == 0 {
		t.Fatal("nothing published")
	}
	for _, held := range h.held {
		if held {
			t.Fatal("published while still holding the book's write lock")
		}
	}
}

// A conversation that never switched segments keeps its pick in the book. A pick out of the managed private profile its
// session runs in is refused as a pick of another engine is, for a switch with a handoff, and the book stays as it was.
func TestModelPickOutOfManagedProfileNeedsHandoff(t *testing.T) {
	s, _ := pickFixtureM8(t) // main runs on gw, a managed connection signed in by its profile
	r := appRequestM8(t, s, "PUT", "/api/v1/assistant/conversations/main/model", `{"launcher":"claude"}`, "en")
	if _, kept := s.ModelPickOf(t.Context(), "server", "main"); r.Code != http.StatusConflict || kept || !strings.Contains(r.Body.String(), `"reason":"explicit_switch_required"`) {
		t.Fatalf("pick out of the managed profile: %d %s, kept %v", r.Code, r.Body.String(), kept)
	}
	if r := appRequestM8(t, s, "PUT", "/api/v1/assistant/conversations/main/model", `{"launcher":"gw","model":"m1"}`, "en"); r.Code != http.StatusOK {
		t.Fatalf("a pick on its own connection: %d %s", r.Code, r.Body.String())
	}
}
