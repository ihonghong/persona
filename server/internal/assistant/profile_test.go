package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

func probeProfileWrite(t *testing.T, store Store) func() Settings {
	t.Helper()
	type probe struct {
		Settings
		Future  json.RawMessage `json:"future_policy"`
		Retired *bool           `json:"retired_choice"`
	}
	var before Settings
	if _, err := store.Setting(t.Context(), settingsKey, &before); err != nil {
		t.Fatal(err)
	}
	const future = `{"steps":[null,false,9007199254740993]}`
	mustDo(t, store.PutSetting(t.Context(), settingsKey, probe{before, json.RawMessage(future), new(false)}))
	return func() Settings {
		t.Helper()
		var after probe
		if _, err := store.Setting(t.Context(), settingsKey, &after); err != nil || string(mustJSON(after.Future)) != future || after.Retired == nil || *after.Retired {
			t.Fatalf("profile write changed unknown fields: future=%s retired=%v err=%v", after.Future, after.Retired, err)
		}
		return after.Settings
	}
}

func TestProfilePreservesCheckedDigestSave(t *testing.T) {
	store := &memStore{}
	service := newServiceOn(t, newFakeHub().withMachine(), store)
	service.savedSettings(t.Context())
	store.SetRaw(settingsKey, []byte(`{"todos_v2_digest_window_minutes":30}`))
	readBack := probeProfileWrite(t, store)
	before := store.Puts()
	if _, err := service.updateAttentionDigest(t.Context(), 60, false, new(0)); !errors.Is(err, approvalops.ErrStale) || store.Puts() != before {
		t.Fatalf("stale approval: err=%v, writes=%d", err, store.Puts()-before)
	}
	_, err := service.updateAttentionDigest(t.Context(), 60, false, new(30))
	mustDo(t, err)
	if got := readBack().todosV2DigestWindowMinutes(); got != 60 {
		t.Fatalf("profile digest = %d, want 60", got)
	}
}

// Assistant settings: hub defaults, a vanished saved machine is ignored, and every snapshot carries the profile.
func TestSettingsAndTheProfile(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.hello.Assistant.Launcher, f.hello.OwnerNotes = "hub-l", "  hub.json 的备注 "
	s := newTestService(t, f)
	if v := s.settings(ctx); v.MachineID != "server" || v.Launcher != "hub-l" || s.notes(ctx) != "hub.json 的备注" || !s.mainTasksQuiet(ctx) {
		t.Fatalf("defaults: %+v %q", v, s.notes(ctx))
	}
	notes := "我自己写的"
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main, v.Notes, v.Timezone = "gone", "main-1", &notes, "Asia/Shanghai"
		v.Former = []FormerMain{{MachineID: "box", SessionID: "old-1"}}
	})
	if v := s.settings(ctx); v.MachineID != "server" || s.notes(ctx) != notes || s.location(ctx).String() != "Asia/Shanghai" {
		t.Fatalf("saved: %+v", v)
	}
	s.publish(ctx)
	p := f.lastSnapshot().Profile
	want := []SessionRef{{MachineID: "server", SessionID: "main-1"}, {MachineID: "box", SessionID: "old-1"}}
	if p == nil || p.MachineID != "server" || p.Main != "main-1" || p.Launcher != "hub-l" || p.Timezone != "Asia/Shanghai" ||
		!slices.Equal(p.Keep, want) {
		t.Fatalf("profile: %+v", p)
	}
	// The main conversation is "Persona" on the lists the apps get.
	if i := slices.IndexFunc(f.lastSnapshot().Sessions, func(v SessionView) bool { return v.SessionID == "main-1" }); i < 0 ||
		f.lastSnapshot().Sessions[i].Title != mainTitle {
		t.Fatalf("sessions: %+v", f.lastSnapshot().Sessions)
	}
}

// PUT validates machine/timezone/launcher, mirrors the main-chat model choice and answers the view.
func TestPutSettings(t *testing.T) {
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Name: "server", Kind: "local", Home: "/home/me"}}
	f.hello.Assistant.Machines = []string{"server"}
	s := newTestService(t, f)
	put := func(body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant?manager=assistant", strings.NewReader(body)))
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for _, bad := range []string{`{"machine_id":"nowhere"}`, `{"timezone":"Mars/Base"}`, `{"launcher":"gemini-l"}`, `{"approval_plain_explain":"true"}`, `{"memory_entity_non_main":"yes"}`, `{"memory_applicability":"yes"}`, `{"memory_handoff_standing":"yes"}`} {
		if code, out := put(bad); code != http.StatusBadRequest {
			t.Fatalf("%s: %d %v", bad, code, out)
		}
	}
	code, out := put(`{"launcher":"codex-l","timezone":"Asia/Shanghai","main":"m1","main_tasks_quiet":false,"approval_mirror_main":false,"memory_entity_non_main":true,"memory_applicability":true,"memory_handoff_standing":true,"notes":"关于我"}`)
	if code != http.StatusOK || out["launcher"] != "codex-l" || out["timezone"] != "Asia/Shanghai" || out["main"] != "m1" ||
		out["main_tasks_quiet"] != false || out["approval_mirror_main"] != false || out["memory_entity_non_main"] != true || out["memory_applicability"] != true || out["memory_handoff_standing"] != true || out["notes_effective"] != "关于我" || out["cwd"] != "/home/me/.persona/assistant" {
		t.Fatalf("PUT: %d %v", code, out)
	}
	if r := modelRecordOf(t, s, "assistant"); r.Binding.Provider != "launcher.codex-l" {
		t.Fatalf("模型配置 › 主对话: %+v", r)
	}
	if p := f.lastSnapshot().Profile; p == nil || p.Main != "m1" || p.Timezone != "Asia/Shanghai" {
		t.Fatalf("the hub is told: %+v", p)
	}
	if code, out := put(`{}`); code != http.StatusOK || out["main_background_folded"] != true {
		t.Fatalf("main_background_folded default: %d %v", code, out["main_background_folded"])
	}
	if code, out := put(`{"main_background_folded":false}`); code != http.StatusOK || out["main_background_folded"] != false {
		t.Fatalf("main_background_folded off: %d %v", code, out["main_background_folded"])
	}
	// Unset opt-ins default off. Patching another setting keeps both opted-in values.
	const explainKey = "approval_plain_explain"
	if code, out := put(`{}`); code != http.StatusOK || out["recent_task_chats"] != false || out[explainKey] != false {
		t.Fatalf("assistant opt-ins default: %d %v", code, out)
	}
	if code, out := put(`{"recent_task_chats":true,"approval_plain_explain":true}`); code != http.StatusOK || out["recent_task_chats"] != true || out[explainKey] != true {
		t.Fatalf("assistant opt-ins on: %d %v", code, out)
	}
	if code, out := put(`{"main_background_folded":true}`); code != http.StatusOK || out["recent_task_chats"] != true || out[explainKey] != true {
		t.Fatalf("assistant opt-ins kept by another write: %d %v", code, out)
	}
	if code, out := put(`{"recent_task_chats":false,"approval_plain_explain":false}`); code != http.StatusOK || out["recent_task_chats"] != false || out[explainKey] != false {
		t.Fatalf("assistant opt-ins off: %d %v", code, out)
	}
	if code, out := put(`{"main":"-"}`); code != http.StatusOK || out["main"] != nil {
		t.Fatalf("clear main: %d %v", code, out)
	}
}

func profilePutter(t *testing.T, service *Service) func(string) map[string]any {
	return func(body string) map[string]any {
		t.Helper()
		rec := putAssistantSettingsReq(service, body, false)
		out := map[string]any{}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
		return out
	}
}

func TestPutApprovalMirrorTools(t *testing.T) {
	put := profilePutter(t, newTestService(t, newFakeHub().withMachine()))
	out := put(`{"approval_mirror_tools":[" Read ","mcp__persona__Read","Read",""]}`)
	if got := out["approval_mirror_tools"]; !reflect.DeepEqual(got, []any{"Read"}) {
		t.Fatalf("normalized allowlist = %#v", got)
	}
	if got := put(`{}`)["approval_mirror_tools"]; !reflect.DeepEqual(got, []any{"Read"}) {
		t.Fatalf("an unrelated write replaced the allowlist: %#v", got)
	}
	if got := put(`{"approval_mirror_tools":[]}`)["approval_mirror_tools"]; !reflect.DeepEqual(got, []any{}) {
		t.Fatalf("empty allowlist = %#v, want []", got)
	}
}

// A hand-picked zone stays against older device syncs; a new pick or returning to the device zone lands (#1855).
func TestPickedTimezoneStays(t *testing.T) {
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Name: "server", Kind: "local", Home: "/home/me"}}
	f.hello.Assistant.Machines = []string{"server"}
	s := newTestService(t, f)
	put := profilePutter(t, s)
	steps := []struct {
		body, zone string
		picked     any // the answer's timezone_picked (nil: not there)
	}{
		{`{"timezone":"America/New_York"}`, "America/New_York", nil},                     // never picked: a device's sync lands
		{`{"timezone":"Europe/Berlin","timezone_picked":true}`, "Europe/Berlin", true},   // picked on Android
		{`{"timezone":"America/New_York"}`, "Europe/Berlin", true},                       // an iPhone's sync: kept
		{`{"notes":"关于我"}`, "Europe/Berlin", true},                                       // another setting: kept
		{`{"timezone":"Asia/Tokyo","timezone_picked":true}`, "Asia/Tokyo", true},         // another pick lands
		{`{"timezone_picked":true}`, "Asia/Tokyo", true},                                 // a pick without a zone keeps it
		{`{"timezone":"Asia/Shanghai","timezone_picked":false}`, "Asia/Shanghai", false}, // Match phone again
		{`{"timezone":"America/New_York"}`, "America/New_York", false},                   // the devices' syncs land again
	}
	for _, st := range steps {
		out := put(st.body)
		if out["timezone"] != st.zone || out["timezone_picked"] != st.picked {
			t.Fatalf("%s: timezone %v, timezone_picked %v; want %s, %v", st.body, out["timezone"], out["timezone_picked"], st.zone, st.picked)
		}
		if got := s.settings(context.Background()).Timezone; got != st.zone {
			t.Fatalf("%s: the hub reads %s", st.body, got)
		}
	}
}

// Read-only devices may GET but every settings/memory mutation answers 403; no-role and full requests still work.
func TestSettingsAndMemoryRequireFullRole(t *testing.T) {
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Name: "server", Kind: "local", Home: "/home/me"}}
	f.hello.Assistant.Machines = []string{"server"}
	s := newTestService(t, f)
	do := func(method, path, role, body string) int {
		return serveAs(s, role, method, path, body).Code
	}
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPut, "/api/v1/assistant", `{}`},
		{http.MethodPut, "/api/v1/assistant/memory/note-1", `{"content":"x"}`},
		{http.MethodPatch, "/api/v1/assistant/memory/note-1", `{"revision":"rev","title":"Travel"}`},
		{http.MethodDelete, "/api/v1/assistant/memory/note-1", ``},
	} {
		// Read-only devices and extensions are stopped by the role; full devices go through (the fake services all requests, so they answer 200 rather than failing somewhere past the gate).
		for _, role := range []string{"answer", roleExtension} {
			if code := do(tc.method, tc.path, role, tc.body); code != http.StatusForbidden {
				t.Fatalf("%s %s as %s: %d, want 403", tc.method, tc.path, role, code)
			}
		}
		if code := do(tc.method, tc.path, "full", tc.body); code != http.StatusOK {
			t.Fatalf("%s %s as full: %d, want 200", tc.method, tc.path, code)
		}
	}
	// No role header is a full-role request; the empty PUT is a valid no-op settings change.
	if code := do(http.MethodPut, "/api/v1/assistant", "", `{}`); code != http.StatusOK {
		t.Fatalf("PUT without a role header: %d, want 200", code)
	}
	// Reading the settings and memory stays open to a read-only device.
	for _, path := range []string{"/api/v1/assistant", "/api/v1/assistant/memory"} {
		if code := do(http.MethodGet, path, "answer", ""); code != http.StatusOK {
			t.Fatalf("GET %s as answer: %d, want 200", path, code)
		}
	}
}

// A transient read failure keeps the last good settings; only never-read settings use defaults.
func TestRecordingDaysKeepsLastGoodOnReadFailure(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	expire := func() {
		s.prefs.profile.Expire()
	}
	days := func(n int) *int { return &n }

	// Never successfully read, and the read fails: there is no good value to keep.
	expire()
	st.FailSettings(errors.New("database locked"))
	if _, ok := s.settingsLastGood(ctx); ok {
		t.Fatal("never read + failure: want !ok")
	}
	if d := s.recordingAudioDaysNow(); d != kb.DefaultRecordingDays {
		t.Fatalf("never read + failure: days=%d, want %d", d, kb.DefaultRecordingDays)
	}
	if d := s.recordingTextDaysNow(); d != 0 { // the text is never pruned on a value that could not be read
		t.Fatalf("never read + failure: text days=%d, want forever", d)
	}

	// The user picked 365; a failure past the 5s freshness keeps serving 365 instead of falling back to 14.
	st.FailSettings(nil)
	setSettings(t, s, func(v *Settings) { v.RecordingDays = days(365) })
	expire()
	st.FailSettings(errors.New("database locked"))
	if v, ok := s.settingsLastGood(ctx); !ok || v.RecordingDays == nil || *v.RecordingDays != 365 {
		t.Fatalf("failure with last-good: ok=%v days=%v", ok, v.RecordingDays)
	}
	if d := s.recordingAudioDaysNow(); d != 365 {
		t.Fatalf("failure with last-good: days=%d, want 365", d)
	}

	// Plain savedSettings still reports the failure (kbZone must not move the archive on a value it could not re-read).
	if _, ok := s.savedSettings(ctx); ok {
		t.Fatal("savedSettings still reports a failed read")
	}

	// A successful refresh still picks up a value another hub wrote (the 5s freshness behaviour is unchanged).
	st.FailSettings(nil)
	if err := st.PutSetting(ctx, settingsKey, Settings{RecordingDays: days(30)}); err != nil {
		t.Fatal(err)
	}
	expire()
	if d := s.recordingAudioDaysNow(); d != 30 {
		t.Fatalf("successful refresh: days=%d, want 30", d)
	}

	// Failing again serves the new last-good value (30); once the database recovers the read works again.
	expire()
	st.FailSettings(errors.New("database busy"))
	if d := s.recordingAudioDaysNow(); d != 30 {
		t.Fatalf("failure after refresh: days=%d, want 30", d)
	}
	st.FailSettings(nil)
	expire()
	if d := s.recordingAudioDaysNow(); d != 30 {
		t.Fatalf("recovered: days=%d, want 30", d)
	}
}

// Conversation launcher/model resolution: unknown non-main keeps its runtime, main follows main, a gone launcher is refused, a dropped model falls back, and a fresh main carries the old runtime once.
func TestSendParams(t *testing.T) {
	fastLauncherRecovery(t)
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "side", Launcher: "gone-l", Model: "m", Assistant: true},
		proto.Session{SessionID: "side2", Launcher: "side-l", Model: "dropped", Assistant: true})
	// gone-l is no launcher of the machine's any more; side-l does not offer "dropped" now.
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "conv"}, {Name: "side-l"}}
	f.agentModels = map[string][]proto.AgentModel{"side-l": {{ID: "m"}}}
	s := newTestService(t, f)
	setLauncherRecovery(f, 1, nil)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.conv"})
	p, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "unlisted", Params: map[string]any{"text": "hi"}})
	_, attested := p["origin_known"]
	if err != nil || len(p) != 4 || p["is_main"] != false || p["supervision_instructions"] != "" || attested ||
		p["model_source"] != (modelhttp.Source{Role: "main", Session: "unlisted"}) {
		t.Fatalf("unlisted and not yet backfilled must stay unknown: %v %v", p, err)
	}
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi"}})
	if err == nil || p["launcher"] != nil {
		t.Fatalf("a gone launcher used an implicit substitute: %v %v", p, err)
	}
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side2", Params: map[string]any{"text": "hi"}})
	if err != nil || p["launcher"] != "side-l" || p["model"] != nil {
		t.Fatalf("a dropped model: %v %v", p, err)
	}

	// The main conversation put away, the next one started empty: its first message carries the old one's summary.
	setSettings(t, s, func(v *Settings) { v.Main = "main-0" })
	f.setSessions("server", proto.Session{SessionID: "main-0", Assistant: true, Status: proto.StatusIdle})
	if old, carried, err := s.newMain(ctx, false, "main-0"); err != nil || old != "main-0" || carried {
		t.Fatalf("new main: %q %v %v", old, carried, err)
	}
	sess, err := s.start(ctx, StartParams{Main: true})
	if err != nil || s.settings(ctx).Main != sess.SessionID || !slices.Contains(s.settings(ctx).Former, FormerMain{MachineID: "server", SessionID: "main-0",
		Until: s.settings(ctx).Former[0].Until}) {
		t.Fatalf("started: %+v %v %+v", sess, err, s.settings(ctx))
	}
	first, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sess.SessionID, Params: map[string]any{"text": "你好"}})
	if text, _ := first["text"].(string); err != nil || !strings.Contains(text, "main-0") || !strings.HasSuffix(text, "你好") || first["launcher"] != "conv" {
		t.Fatalf("the first message: %v %v", first, err)
	}
	if again, _ := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sess.SessionID, Params: map[string]any{"text": "再来"}}); again["text"] != "再来" {
		t.Fatalf("taken once: %v", again)
	}
}

// Renaming one of its conversations: not the main one (400), a Codex one only in the assistant's titles.
func TestRename(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "cx", Agent: "codex", Assistant: true}, proto.Session{SessionID: "cl", Assistant: true})
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main = "main-1" })
	if _, err := s.Rename(ctx, RenameParams{MachineID: "server", SessionID: "main-1", Params: map[string]any{"title": "x"}}); err == nil ||
		!strings.Contains(err.Error(), "主对话") {
		t.Fatalf("main: %v", err)
	}
	if _, err := s.Rename(ctx, RenameParams{MachineID: "server", SessionID: "cx", Params: map[string]any{"title": "codex 的"}}); err != nil || f.sent() != 0 {
		t.Fatalf("codex: %v, %d node calls", err, f.sent())
	}
	if _, err := s.Rename(ctx, RenameParams{MachineID: "server", SessionID: "cl", Params: map[string]any{"title": "claude 的"}}); err != nil || f.sent() != 1 {
		t.Fatalf("claude: %v, %d node calls", err, f.sent())
	}
	s.publish(ctx)
	titles := map[string]string{}
	for _, v := range f.lastSnapshot().Sessions {
		titles[v.SessionID] = v.Title
	}
	if titles["cx"] != "codex 的" || titles["cl"] != "claude 的" {
		t.Fatalf("titles: %v", titles)
	}
}

// The filtered list includes assistant and Hub settings. Setting changes still use their owning handler.
func TestSettingsTool(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "fast", Model: "m-fast"}}
	f.answerApp(AppSettings, assistantwire.SettingsListFiltered, func(json.RawMessage) (any, error) {
		return assistantwire.SettingsCatalog{Settings: []Setting{{Key: "notifications.low_distraction"}}}, nil
	})
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.SettingsV2.state = labsOff })
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "chosen", Effort: "high"})
	tool := func(args string) string {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text
	}
	if out := tool(`{"action":"list","query":"assistant.launcher"}`); !strings.Contains(out, "- assistant.launcher [assistant]") {
		t.Fatalf("list assistant setting:\n%s", out)
	}
	if out := tool(`{"action":"list","query":"notifications.low_distraction"}`); !strings.Contains(out, "- notifications.low_distraction [notifications]") {
		t.Fatalf("list Hub setting:\n%s", out)
	}
	if out := tool(`{"action":"get","key":"inbox.rules"}`); !strings.HasPrefix(out, "the hub's: ") {
		t.Fatalf("a hub setting: %s", out)
	}
	answer := func(allow bool) {
		q, ok := awaitCard(s)
		if !ok {
			t.Error("no card on the phone")
			return
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if q.Kind != proto.IxPermission || q.ToolName != "persona_settings" || q.SessionID != "c1" {
			t.Errorf("card: %+v", q)
		}
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}
	go answer(false)
	if out := tool(`{"action":"set","key":"assistant.notes","value":"示例备注"}`); !strings.Contains(out, "declined") || s.notes(ctx) != "" {
		t.Fatalf("declined: %s", out)
	}
	go answer(true)
	if out := tool(`{"action":"set","key":"assistant.notes","value":"示例备注"}`); !strings.Contains(out, "updated") || s.notes(ctx) != "示例备注" {
		t.Fatalf("approved: %s", out)
	}
	if saved, _ := s.savedSettings(ctx); saved.Launcher != "" {
		t.Fatal("notes changed legacy model inheritance")
	}
	go answer(true)
	if out := tool(`{"action":"set","key":"assistant.launcher","value":"fast"}`); !strings.Contains(out, "fast") ||
		modelRecordOf(t, s, "assistant").Binding != (ModelBinding{Provider: "launcher.fast"}) {
		t.Fatalf("launcher: %s %+v", out, modelRecordOf(t, s, "assistant"))
	}
	if out := tool(`{"action":"set","key":"assistant.launcher","value":"nope"}`); !strings.Contains(out, "no launcher") {
		t.Fatalf("unknown launcher: %s", out)
	}
	if out := tool(`{"action":"get","key":"assistant.main_tasks_quiet"}`); out != "true" {
		t.Fatalf("quiet: %s", out)
	}
	if key := modapi.OwnerWordsTriageEnabledKey; slices.Contains(ownSettingKeys(s), key) {
		get := `{"action":"get","key":"` + key + `"}`
		if out := tool(get); out != "false" {
			t.Fatalf("triage default: %s", out)
		}
		for _, step := range []struct{ proposed, want string }{{"true", "true"}, {"null", "false"}} {
			go answer(true)
			if out := tool(`{"action":"set","key":"` + key + `","value":` + step.proposed + `}`); !strings.Contains(out, "updated") || tool(get) != step.want {
				t.Fatalf("triage setting %s: %s", step.proposed, out)
			}
		}
	}
}

// persona_settings bool switches: same value is a no-op; a change asks on the phone and saves after approval; non-bool is refused.
func TestBoolSettingsSet(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	s.noBackground = false // assistant.main_supervises_own_tasks is the setting's own, as on a hub
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text, r.IsError
	}
	word := map[bool]string{true: i18n.T(i18n.Default, "assistant-settings_tool.on"), false: i18n.T(i18n.Default, "assistant-settings_tool.off")}
	// answer approves (or not) the one card, which must say card.
	answer := func(allow bool, card string) {
		q, ok := awaitCard(s)
		if !ok {
			t.Error("no card on the phone")
			return
		}
		if cardChange(q.Summary) != card {
			t.Errorf("card %q, want %q", q.Summary, card)
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []struct {
		name string
		def  bool
	}{{"main_tasks_quiet", true}, {"promise_check", true}, {"approval_mirror_main", true}, {"approval_plain_explain", false}, {"start_requested_tasks", true}, {"interject_background", false}, {"agent_tasks", false}, {"task_lessons", false}, {"memory_dreaming", false}, {"close_ended_terminals", false}, {"main_background_folded", true}, {"fold_routine_relay_replies", false}, {"recent_task_chats", false}, {"inbox_signals", false}, {"main_supervises_own_tasks", false}, {"memory_entity_non_main", false}, {"memory_applicability", false}, {"memory_handoff_standing", false}} {
		key := "assistant." + c.name
		get := func() string { out, _ := tool(`{"action":"get","key":"` + key + `"}`); return out }
		set := func(value string) (string, bool) {
			return tool(`{"action":"set","key":"` + key + `","value":` + value + `}`)
		}
		if out := get(); out != fmt.Sprint(c.def) {
			t.Fatalf("%s default: %s", key, out)
		}
		if out, isErr := set(fmt.Sprint(c.def)); isErr || !(strings.Contains(out, "没有变化") || strings.Contains(out, "is unchanged")) || len(s.pendingQuestions()) != 0 {
			t.Fatalf("%s set to what it is: %s", key, out)
		}
		if out, isErr := set(`"yes"`); !isErr || !strings.Contains(out, "true or false") {
			t.Fatalf("%s set to a string: %s", key, out)
		}
		card := i18n.T(i18n.Default, "assistant-settings_tool.change_"+c.name, i18n.Args{"before": word[c.def], "after": word[!c.def]})
		go answer(false, card)
		if out, _ := set(fmt.Sprint(!c.def)); !strings.Contains(out, "declined") || get() != fmt.Sprint(c.def) {
			t.Fatalf("%s declined: %s", key, out)
		}
		go answer(true, card)
		if out, _ := set(fmt.Sprint(!c.def)); !strings.HasPrefix(out, key+" is "+fmt.Sprint(!c.def)) || get() != fmt.Sprint(!c.def) {
			t.Fatalf("%s approved: %s", key, out)
		}
	}
	// Legacy assistant.done_needs_delivery aliases the 3-tier delivery_gate (true->live, false->off); from the default merged tier, setting false disables the gate to off instead of reporting unchanged.
	{
		const key = "assistant.done_needs_delivery"
		get := func() string { out, _ := tool(`{"action":"get","key":"` + key + `"}`); return out }
		set := func(value string) (string, bool) {
			return tool(`{"action":"set","key":"` + key + `","value":` + value + `}`)
		}
		if out := get(); out != "false" {
			t.Fatalf("%s default: %s", key, out)
		}
		if out, isErr := set(`"yes"`); !isErr || !strings.Contains(out, "true or false") {
			t.Fatalf("%s set to a string: %s", key, out)
		}
		if out, isErr := set(`null`); !isErr || !strings.Contains(out, "true or false") || len(s.pendingQuestions()) != 0 || s.deliveryGate(ctx) != deliveryGateMerged {
			t.Fatalf("%s set to null: err=%v out=%q pending=%d gate=%s", key, isErr, out, len(s.pendingQuestions()), s.deliveryGate(ctx))
		}
		mergedToOff := i18n.T(i18n.Default, "assistant-settings_tool.change_delivery_gate", i18n.Args{
			"before": i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_merged"),
			"after":  i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_off"),
		})
		go answer(true, mergedToOff)
		if out, _ := set("false"); !strings.HasPrefix(out, key+" is false") || s.deliveryGate(ctx) != deliveryGateOff {
			t.Fatalf("%s disable from merged: %s (gate=%s)", key, out, s.deliveryGate(ctx))
		}
		if out, isErr := set("false"); isErr || !strings.Contains(out, "没有变化") || len(s.pendingQuestions()) != 0 {
			t.Fatalf("%s set to false while already off: %s", key, out)
		}
		card := i18n.T(i18n.Default, "assistant-settings_tool.change_done_needs_delivery", i18n.Args{"before": word[false], "after": word[true]})
		go answer(false, card)
		if out, _ := set("true"); !strings.Contains(out, "declined") || get() != "false" {
			t.Fatalf("%s declined: %s", key, out)
		}
		go answer(true, card)
		if out, _ := set("true"); !strings.HasPrefix(out, key+" is true") || get() != "true" || s.deliveryGate(ctx) != deliveryGateLive {
			t.Fatalf("%s approved: %s (gate=%s)", key, out, s.deliveryGate(ctx))
		}
	}
}

// The approval card names the new relay preference in the owner's language, rather than falling back to the English description shown to the assistant. Declining each card leaves the setting ready for the next language case.
func TestFoldRoutineRelayRepliesApprovalTitleLocalized(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	const key = "assistant.fold_routine_relay_replies"
	var setting ownSetting
	for _, candidate := range s.ownSettings(t.Context()) {
		if candidate.Key == key {
			setting = candidate
			break
		}
	}
	if setting.Key != key {
		t.Fatalf("%s is not an own setting", key)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			f.mu.Lock()
			f.hello.Locale = string(lang)
			f.mu.Unlock()
			done := make(chan error, 1)
			go func() {
				_, err := s.ownSettingAction(ctx, ToolCall{MachineID: "server", SessionID: "c1"}, setting, "set", json.RawMessage(`true`))
				done <- err
			}()
			card, ok := awaitCard(s)
			if !ok {
				t.Fatal("the setting change did not wait for approval")
			}
			var shown struct{ Setting string }
			if err := json.Unmarshal(card.ToolInput, &shown); err != nil {
				t.Fatal(err)
			}
			allow := false
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the declined setting change did not finish")
			}
			want := i18n.T(lang, "assistant-settings_tool.title_fold_routine_relay_replies")
			if shown.Setting != want {
				t.Errorf("approval setting title = %q, want %q", shown.Setting, want)
			}
		})
	}
}

// Open-todo agents stay listed despite quietness; done-todo and released agents do not (#4510).
func TestProfileKeepsOpenTodoAgents(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.Main = "main-1" })
	f.setSessions("box", proto.Session{SessionID: "a1", Status: proto.StatusIdle}, proto.Session{SessionID: "a2", Status: proto.StatusIdle},
		proto.Session{SessionID: "a3", Status: proto.StatusIdle})
	e := &todoEnv{t: t, s: s, f: f}
	open, done, released := e.create("Open"), e.create("Done"), e.create("Released")
	e.must("PUT", "/api/v1/todos/"+open.ID+"/agents/box/a1", "")
	e.must("PUT", "/api/v1/todos/"+done.ID+"/agents/box/a2", "")
	e.must("PUT", "/api/v1/todos/"+released.ID+"/agents/box/a3", "")
	e.must("PATCH", "/api/v1/todos/"+done.ID, `{"done":true}`)
	e.must("DELETE", "/api/v1/todos/"+released.ID+"/agents/box/a3", "")
	s.publish(ctx)
	p := f.lastSnapshot().Profile
	want := []SessionRef{{MachineID: "server", SessionID: "main-1"}, {MachineID: "box", SessionID: "a1"}}
	if p == nil || !slices.Equal(p.Keep, want) {
		t.Fatalf("keep: %+v", p)
	}
}

type labsSeenHub struct {
	*fakeHub
	events chan json.RawMessage
}

func (h labsSeenHub) Broadcast(ctx context.Context, b Broadcast) {
	h.fakeHub.Broadcast(ctx, b)
	h.events <- b.Message
}

func readLabsSeen(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var view struct {
		Seen []string `json:"labs_seen"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != http.StatusOK || err != nil || view.Seen == nil {
		t.Fatalf("want a successful view with a labs_seen array, got %d %s", w.Code, w.Body)
	}
	return view.Seen
}

func TestLabsSeenSettingsRouteAndBroadcast(t *testing.T) {
	f := newFakeHub().withMachine()
	h := labsSeenHub{f, make(chan json.RawMessage, 8)}
	s := withSettings(t, f, New(Options{Hub: h, Logf: testLogf(t)}))
	e := &todoEnv{t: t, s: s, f: f}
	const path = "/api/v1/assistant"
	w, view := permissionSettingsRequest(t, s, "GET", path, s.managerIdentity(), "full", "")
	if seen := readLabsSeen(t, w); len(seen) != 0 {
		t.Fatalf("initial seen IDs = %v", seen)
	}
	assertProfileWireAbsent(t, w, "todos_v2", "integrations_v2", "settings_v2")
	if !view.WorkGuide {
		t.Fatalf("expected work guide graduated Labs on before any receipts: work guide=%t", view.WorkGuide)
	}
	if w := e.doAs(roleAnswer, "PUT", path, `{"labs_seen":["terminal"]}`); w.Code != http.StatusForbidden {
		t.Fatalf("answer role: %d %s", w.Code, w.Body)
	}
	for _, body := range []string{`{"labs_seen":"terminal"}`, `{"labs_seen":[42]}`, `{"labs_seen":[null]}`} {
		if w := e.do("PUT", path, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid receipt %s: %d %s", body, w.Code, w.Body)
		}
	}
	want := []string{"settings_v2", "terminal", "work_guide"}
	for _, body := range []string{`{"labs_seen":["settings_v2"," work_guide ","terminal","work_guide"]}`, `{"labs_seen":["terminal"]}`, `{"labs_seen":[]}`} {
		if got := readLabsSeen(t, e.doAs(roleFull, "PUT", path, body)); !slices.Equal(got, want) {
			t.Fatalf("PUT %s: %v, want %v", body, got, want)
		}
	}
	select {
	case raw := <-h.events:
		var event assistantwire.LabsSeenEvent
		if err := json.Unmarshal(raw, &event); err != nil || event.Type != assistantwire.LabsSeenEventType || !slices.Equal(event.LabsSeen, want) {
			t.Fatalf("broadcast = %s", raw)
		}
	default:
		t.Fatal("receipt was not broadcast")
	}
	if len(h.events) != 0 || len(f.pushed()) != 0 || len(f.lastSnapshot().Interactions) != 0 {
		t.Fatal("duplicate receipts broadcast or marking seen asked for approval")
	}
	want = []string{"settings_v2", "terminal", "todos_v2", "work_guide"}
	seq := f.lastSnapshot().Seq
	w, _ = permissionSettingsRequest(t, s, http.MethodPatch, path, s.managerIdentity(), "full", `{"labs_seen":["settings_v2","todos_v2"]}`)
	if got := readLabsSeen(t, w); !slices.Equal(got, want) || f.lastSnapshot().Seq != seq {
		t.Fatalf("receipt update: got %v, want %v without publishing a profile change", got, want)
	}
	if got := readLabsSeen(t, e.do("PUT", path, `{"labs_seen":["settings_v2"],"recent_task_chats":true}`)); !slices.Equal(got, want) {
		t.Fatalf("mixed settings update: %v, want %v", got, want)
	}
	if got := readLabsSeen(t, e.do("PUT", path, `{"main_tasks_quiet":false}`)); !slices.Equal(got, want) {
		t.Fatalf("unrelated settings update lost receipts: %v, want %v", got, want)
	}
	if v := s.settings(context.Background()); v.RecentTaskChats == nil || !*v.RecentTaskChats {
		t.Fatal("mixed update did not apply the other setting")
	}
}

func TestLabsSeenConcurrentUnionAndPersistence(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		const path = "/api/v1/assistant"
		var wg sync.WaitGroup
		start := make(chan struct{})
		var want []string
		for i := range 12 {
			id := fmt.Sprintf("trial-%02d", i)
			want = append(want, id)
			wg.Go(func() {
				<-start
				body := fmt.Sprintf(`{"labs_seen":[%q]}`, id)
				if w := e.do("PUT", path, body); w.Code != http.StatusOK {
					t.Errorf("PUT %s: %d %s", body, w.Code, w.Body)
				}
			})
		}
		close(start)
		wg.Wait()
		if got := readLabsSeen(t, e.do("GET", path, "")); !slices.Equal(got, want) {
			t.Fatalf("concurrent writes: %v, want %v", got, want)
		}
		if database != nil {
			reloaded := newTodoEnv(t, database)
			if got := readLabsSeen(t, reloaded.do("GET", path, "")); !slices.Equal(got, want) {
				t.Fatalf("on a restarted manager: %v, want %v", got, want)
			}
		}
	})
}
