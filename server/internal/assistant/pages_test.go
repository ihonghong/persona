//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// pagesHub is the fake hub's broadcast and appCall with what the pages' tests read: every message the apps were sent,
// whole, and the hub's web address (the link to a conversation in a page's footer).
type pagesHub struct {
	Hub      Hub
	lock     sync.Mutex
	messages []map[string]any
}

func (h *pagesHub) broadcast(ctx context.Context, b Broadcast) {
	var m map[string]any
	_ = json.Unmarshal(b.Message, &m)
	h.lock.Lock()
	h.messages = append(h.messages, m)
	h.lock.Unlock()
	h.Hub.Broadcast(ctx, b)
}

func (h *pagesHub) appCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if p.AppID == AppFeishu && p.Method == FeishuStatusGet {
		return json.Marshal(FeishuStatus{PublicURL: "https://hub.example.com/"})
	}
	return h.Hub.AppCall(ctx, p)
}

// sent are the messages of type typ the apps were sent.
func (h *pagesHub) sent(typ string) []map[string]any {
	h.lock.Lock()
	defer h.lock.Unlock()
	var out []map[string]any
	for _, m := range h.messages {
		if m["type"] == typ {
			out = append(out, m)
		}
	}
	return out
}

// pagesTestService is a service on a real database with no pages yet, its main conversation main-1 and conversation
// conv-1 on machine "server", and Dashboards on.
func pagesTestService(t *testing.T, also ...func(string, ...any)) (*Service, *pagesHub, *db.DB) {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	// A clean database, as todoTestDB leaves one: not only the pages. A page alert's push reads the Manager's attention
	// digest (tw_attention_prefs), which a test before it may have saved (#21876).
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-1", Assistant: true}, proto.Session{SessionID: "conv-1", Assistant: true})
	hub := &pagesHub{Hub: f}
	st := repositorystore.New(database)
	logf := testLogf(t)
	if len(also) > 0 {
		// one guarded logger for the whole test: a background job that logs after it ended must not reach t
		base := logf
		logf = func(format string, args ...any) {
			base(format, args...)
			also[0](format, args...)
		}
	}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, broadcast: hub.broadcast, appCall: hub.appCall}, Store: func() Store { return st }, Logf: logf}))
	setSettings(t, s, func(v *Settings) {
		on := true
		*v = Settings{MachineID: "server", MainMachineID: "server", Main: "main-1", Timezone: "UTC", Dashboards: &on}
	})
	return s, hub, database
}

// A page with a metric, a table (UI version 3), a form sent by Done today, a confirmed Skip today, a detail page that
// pops, and a link.
const runPageView = `{"fallback":"Morning run","sections":[{"key":"streak","items":[
	{"type":"metric","key":"streak","label":"Streak","value":"12 days"},
	{"type":"table","key":"week","columns":[{"title":"Day"}],"rows":[["Mon"]]},
	{"type":"field","key":"minutes","name":"minutes","label":"Minutes","kind":"number"},
	{"type":"button","key":"done","title":"Done today","action":{"id":"done","reply":"Done today","submit":true}},
	{"type":"button","key":"skip","title":"Skip today","action":{"id":"skip","reply":"Skip today","confirm":"Skip today?"}},
	{"type":"button","key":"history","title":"History","action":{"id":"history","push":{"page":"history"}}},
	{"type":"button","key":"guide","title":"Guide","action":{"id":"guide","open":"https://example.com/guide"}}]}],
	"pages":{"history":{"fallback":"History","sections":[{"key":"h","items":[{"type":"text","key":"h1","text":"Last week"},
	{"type":"button","key":"back","title":"Back","action":{"id":"back","pop":true}}]}]}}}`

// keptPage is a page of conversation conv-1 on server (owner "main": the main conversation's) titled title, drafted at
// at, kept now (pinned when pin).
func keptPage(t *testing.T, database *db.DB, title, owner string, at time.Time, pin bool) *db.AssistantPageRow {
	t.Helper()
	ctx := context.Background()
	id := db.NewAssistantPageID()
	p := db.NewAssistantPage{ID: id, Title: title, Icon: "heart", OwnerKind: db.AssistantPageOwnerConversation, OwnerMachine: "server", OwnerRef: owner,
		CreatedMachine: "server", CreatedSession: "conv-1", OfferView: "view-" + id, View: json.RawMessage(runPageView), At: at}
	if owner == "main" {
		p.OwnerKind, p.OwnerMachine, p.OwnerRef = db.AssistantPageOwnerMain, "", ""
	}
	if _, err := database.CreateAssistantPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	row, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", Pin: pin, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// ui asks the pages for ui as the phone does, at UI version 10 unless the request says.
func pagesUI(t *testing.T, s *Service, ui string, in wire.UIRequest) (extension.ActionResult, error) {
	t.Helper()
	if in.Context == nil {
		in.Context = &wire.UIContext{UIVersion: 10}
	}
	return s.viewsComp().PageUI(context.Background(), i18n.En, ui, in, "phone")
}

func mustPage(t *testing.T, s *Service, ui string, in wire.UIRequest) extension.ActionResult {
	t.Helper()
	res, err := pagesUI(t, s, ui, in)
	if err != nil {
		t.Fatalf("%s %+v: %v", ui, in, err)
	}
	return res
}

func pageState2(p string, v int64) string { return views.PageState{P: p, V: v}.Encode() }

// item is the component keyed key in v ({} when it has none).
func pageItem(v *wire.View, key string) wire.Component {
	item, _ := sectionItemByKey(v, key)
	return item
}

func pagesRefused(err error, status int) bool {
	var pe *extmgr.PagesError
	return errors.As(err, &pe) && pe.Status == status
}

// The owner's actions: at most 3 pinned (a pin puts the sidebar keys in the navigation record), rename (a reserved
// name refused), remove with a line to undo it, restore, and delete.
func TestPagesOwnerActions(t *testing.T) {
	s, hub, database := pagesTestService(t)
	ctx := context.Background()
	day := 25 * time.Hour
	var pages []*db.AssistantPageRow
	for i, title := range []string{"Morning run", "Reading list", "Weekend trip", "Grocery list"} {
		pages = append(pages, keptPage(t, database, title, "main", time.Now().Add(-time.Duration(i+1)*day), false))
	}
	for _, p := range pages[:3] {
		if res := mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.pin", Values: map[string]string{"page": p.ID}}); res.Toast != "Pinned to the sidebar" {
			t.Fatalf("pin %s: %+v", p.Title, res)
		}
	}
	if res := mustPage(t, s, pages[3].ID, wire.UIRequest{Action: "persona.pin"}); res.Toast != "You can pin up to 3 pages" || pageItem(res.View, "persona.pin").Action.ID != "persona.pin" {
		t.Fatalf("a fourth pin: %+v", res)
	}
	if got := s.viewsComp().PagePlaces(ctx, i18n.En); len(got) != 4 {
		t.Fatalf("the index and three pinned pages: %+v", got)
	}
	var nav navprefs.Record
	if _, err := s.store().Setting(ctx, navigationKey, &nav); err != nil || nav.Pages == nil {
		t.Fatalf("%+v %v", nav, err)
	}
	for _, key := range []string{"p:-pages/index", "p:-pages/" + pages[0].ID, "p:-pages/" + pages[2].ID} {
		if !slices.Contains(nav.Pages.Shown, key) {
			t.Fatalf("a pin shows %s in the sidebar: %+v", key, nav.Pages)
		}
	}
	if slices.Contains(nav.Pages.Shown, "p:-pages/"+pages[3].ID) || len(hub.sent("navigation")) != 3 {
		t.Fatalf("navigation: %+v, %d events", nav.Pages, len(hub.sent("navigation")))
	}
	if res := mustPage(t, s, pages[0].ID, wire.UIRequest{Action: "persona.unpin"}); res.Toast != "Unpinned" || pageItem(res.View, "persona.pin").Action.ID != "persona.pin" {
		t.Fatalf("unpin: %+v", res)
	}
	lists := len(hub.sent("assistant_pages"))
	if lists != 4 {
		t.Fatalf("each change of the places is told: %d", lists)
	}

	// rename: the form, a reserved name, one taken, then a new one
	form := mustPage(t, s, pages[1].ID, wire.UIRequest{State: views.PageState{V: pages[1].Version, Form: "rename"}.Encode()}).View
	if f := pageItem(form, "persona.title"); f.Name != "title" || f.Value != "Reading list" || pageItem(form, "persona.save").Action.ID != "persona.rename" {
		t.Fatalf("the rename form: %+v", form)
	}
	rename := func(title string) extension.ActionResult {
		return mustPage(t, s, pages[1].ID, wire.UIRequest{Action: "persona.rename", Values: map[string]string{"title": title}, State: views.PageState{Form: "rename"}.Encode()})
	}
	for title, want := range map[string]string{"Inbox": "That's the name of one of the app's own places. Choose another title.",
		"受信トレイ": "That's the name of one of the app's own places. Choose another title.", "Morning run": "Another page already has this title",
		"": "A title is 1–40 characters on one line", strings.Repeat("x", 41): "A title is 1–40 characters on one line"} {
		if res := rename(title); res.Toast != want || res.View != nil || res.Pop {
			t.Fatalf("rename %q: %+v", title, res)
		}
	}
	if res := rename("Inbox zero books"); !res.Pop || res.Toast != "Renamed" {
		t.Fatalf("the owner may use a place's name inside a title: %+v", res)
	}
	if got, _ := database.AssistantPage(ctx, pages[1].ID); got.Title != "Inbox zero books" || got.Version != pages[1].Version+1 {
		t.Fatalf("renamed: %+v", got)
	}

	// remove from the page: the index, with a line to undo it
	res := mustPage(t, s, pages[2].ID, wire.UIRequest{Action: "persona.remove"})
	if res.View == nil || res.View.Title != "Dashboards" || res.Toast != "Removed" {
		t.Fatalf("removed: %+v", res)
	}
	if undo := pageItem(res.View, "persona.undo"); undo.Action == nil || undo.Action.ID != "persona.restore:"+pages[2].ID ||
		pageItem(res.View, "persona.removed").Text != "Removed “Weekend trip”" {
		t.Fatalf("the line to undo it: %+v", res.View.Sections)
	}
	if got := s.viewsComp().PagePlaces(ctx, i18n.En); len(got) != 2 {
		t.Fatalf("a removed page is no longer pinned: %+v", got)
	}
	if res := mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.restore:" + pages[2].ID}); res.Toast != "Restored" || pageItem(res.View, "page:"+pages[2].ID).Title != "Weekend trip" {
		t.Fatalf("restored: %+v", res)
	}
	// delete for good: only a removed page
	if res := mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.delete:" + pages[3].ID}); res.Toast != "This button can't be used on this page" {
		t.Fatalf("a kept page is not deleted: %+v", res)
	}
	mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.remove", Values: map[string]string{"page": pages[3].ID}})
	if res := mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.delete:" + pages[3].ID}); res.Toast != "Deleted" {
		t.Fatalf("deleted: %+v", res)
	}
	if _, err := database.AssistantPage(ctx, pages[3].ID); !errors.Is(err, db.ErrAssistantPageNotFound) {
		t.Fatalf("gone for good: %v", err)
	}
	if n := len(hub.sent("assistant_pages")); n != lists+5 {
		t.Fatalf("rename, remove, restore, remove, delete: %d more", n-lists)
	}
	// a page's own action ids never reach the hub's
	if _, err := pagesUI(t, s, pages[0].ID, wire.UIRequest{Action: "PERSONA.anything"}); !pagesRefused(err, http.StatusBadRequest) {
		t.Fatalf("an unknown hub action: %v", err)
	}
}

// waitTap waits until tap id is in a state ok accepts.
func waitTap(t *testing.T, database *db.DB, id string, ok func(*db.AssistantPageActionRow) bool) *db.AssistantPageActionRow {
	t.Helper()
	var a *db.AssistantPageActionRow
	waitFor(t, "tap "+id, func() bool {
		var err error
		if a, err = database.AssistantPageAction(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		return a != nil && ok(a)
	})
	return a
}

func lastTap(t *testing.T, database *db.DB, page string) db.AssistantPageActionRow {
	t.Helper()
	taps, err := database.AssistantPageActions(context.Background(), page, 1)
	if err != nil || len(taps) == 0 {
		t.Fatalf("%v %v", taps, err)
	}
	return taps[0]
}

// A tap: checked against the stored page, Received at once, delivered to its conversation as the owner's message
// with the tag, never interrupting the turn under way (whatever the owner's interject setting says), then Persona is
// working and Persona replied in the chat as its turn goes; a confirmed tap on a version the owner did not see is not
// sent.
func TestPageTapDelivery(t *testing.T) {
	s, hub, database := pagesTestService(t)
	ctx := context.Background()
	// The owner moves work aside for their own messages, and conv-1 is on a round another message started: a message
	// of theirs would interrupt it (ownerInterjects). A tap never does.
	setSettings(t, s, func(v *Settings) { yes := true; v.InterjectBackground = &yes })
	s.preempt.Seed("conv-1", "a2a", true, time.Now())
	run := keptPage(t, database, "Morning run", "conv-1", time.Now().Add(-time.Hour), true)
	state := pageState2("", run.Version)

	// what the page does not take
	for name, in := range map[string]wire.UIRequest{
		"a field it does not have":  {Action: "done", Values: map[string]string{"minutes": "30", "note": "x"}, State: state},
		"a value that is no number": {Action: "done", Values: map[string]string{"minutes": "lots"}, State: state},
		"too long":                  {Action: "done", Values: map[string]string{"minutes": strings.Repeat("1", 2001)}, State: state},
		"a form not filled":         {Action: "done", State: state},
	} {
		if _, err := pagesUI(t, s, run.ID, in); !pagesRefused(err, http.StatusBadRequest) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// a confirmed action on another version: the page again, nothing sent
	res := mustPage(t, s, run.ID, wire.UIRequest{Action: "skip", State: pageState2("", run.Version+1)})
	if res.Toast != "This page just changed, confirm again" || res.View == nil {
		t.Fatalf("confirm again: %+v", res)
	}
	if taps, _ := database.AssistantPageActions(ctx, run.ID, 5); len(taps) != 0 {
		t.Fatalf("not recorded: %+v", taps)
	}

	res = mustPage(t, s, run.ID, wire.UIRequest{Action: "done", Values: map[string]string{"minutes": "32"}, State: state})
	if res.Toast != "Received" || pageItem(res.View, "persona.status").Text != "Received" {
		t.Fatalf("received at once: %+v", res)
	}
	tap := lastTap(t, database, run.ID)
	wantTag := `<persona-action view="-pages/` + run.ID + `" action="done">{"values":{"minutes":"32"}}</persona-action>`
	if !strings.HasPrefix(tap.Text, "Done today\nMinutes：32\n") || !strings.HasSuffix(tap.Text, "\n"+wantTag) || tap.Device != "phone" {
		t.Fatalf("the owner's message: %q", tap.Text)
	}
	sent := waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapSent })
	if sent.TargetMachine != "server" || sent.TargetConversation != "conv-1" || sent.Redirected || sent.DeliveredAt == nil {
		t.Fatalf("delivered to its conversation: %+v", sent)
	}
	hub.Hub.(*fakeHub).mu.Lock()
	sends := slices.Clone(hub.Hub.(*fakeHub).sentOnce)
	hub.Hub.(*fakeHub).mu.Unlock()
	if len(sends) != 1 || sends[0]["session_id"] != "conv-1" || sends[0]["text"] != tap.Text || sends[0]["resume_only"] != true ||
		sends[0]["client_msg_id"] != tap.MessageID || sends[0]["interject_background"] != false {
		t.Fatalf("sent as the owner's message, after the turn under way: %+v", sends)
	}
	if s.viewsComp().PagesPreempted() != 0 {
		t.Fatal("a tap preempted a turn")
	}
	footer := func() wire.Component {
		return pageItem(mustPage(t, s, run.ID, wire.UIRequest{}).View, "persona.status")
	}
	if got := footer(); got.Text != "Delivered to Persona" {
		t.Fatalf("delivered: %+v", got)
	}
	// the same tap again within 30 seconds is the first
	mustPage(t, s, run.ID, wire.UIRequest{Action: "done", Values: map[string]string{"minutes": "32"}, State: state})
	if taps, _ := database.AssistantPageActions(ctx, run.ID, 5); len(taps) != 1 {
		t.Fatalf("one tap: %+v", taps)
	}

	// its conversation's turn starts and ends
	waitPending := func(ui string) {
		t.Helper()
		waitFor(t, "an invalidation of "+ui, func() bool {
			waiting, last := s.viewsComp().PageEventWaiting(ui)
			return waiting || !last.IsZero()
		})
	}
	waitPending(run.ID)
	s.viewsComp().PageTurnStarted("server", "conv-1", time.Now())
	waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.TurnStartedAt != nil })
	if got := footer(); got.Text != "Persona is working" {
		t.Fatalf("working: %+v", got)
	}
	s.viewsComp().PageTurnEnded("server", "conv-1", time.Now())
	waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.TurnEndedAt != nil })
	if got := footer(); got.Type != "link" || got.Title != "Persona replied in the chat" || got.URL != "https://hub.example.com/persona/conv-1" {
		t.Fatalf("answered in the chat: %+v", got)
	}
	// a turn that wrote the page clears the line
	if _, err := database.UpdateAssistantPage(ctx, db.AssistantPageUpdate{ID: run.ID, Expected: run.Version, View: json.RawMessage(runPageView),
		By: db.AssistantPageWriter{Kind: db.AssistantPageByAgent, Machine: "server", Session: "conv-1"}, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := footer(); got.Type != "" {
		t.Fatalf("the page answered: %+v", got)
	}
	// the turns of a conversation no tap went to are not followed
	if _, ok := s.viewsComp().PageTurnMachine("server", "main-1"); ok {
		t.Fatal("main-1 is followed")
	}
}

// A page whose conversation is gone goes to the main conversation, and says so; a failed delivery keeps the owner's
// values for Retry; a page of the main conversation goes to whichever conversation is the main one now.
func TestPageTapRedirectAndRetry(t *testing.T) {
	s, hub, database := pagesTestService(t)
	day := 25 * time.Hour
	tapOn := func(p *db.AssistantPageRow) db.AssistantPageActionRow {
		t.Helper()
		mustPage(t, s, p.ID, wire.UIRequest{Action: "done", Values: map[string]string{"minutes": "20"}, State: pageState2("", p.Version)})
		return lastTap(t, database, p.ID)
	}
	// conv-gone is not on its machine
	gone := keptPage(t, database, "Old page", "conv-gone", time.Now().Add(-3*day), false)
	a := waitTap(t, database, tapOn(gone).ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapSent })
	if a.TargetConversation != "main-1" || !a.Redirected {
		t.Fatalf("redirected to the main conversation: %+v", a)
	}
	if got := pageItem(mustPage(t, s, gone.ID, wire.UIRequest{}).View, "persona.status"); got.Text != "Sent to your main conversation instead" {
		t.Fatalf("the page says so: %+v", got)
	}
	// conv-1 is listed, but its machine says the conversation is gone when sent
	hub.Hub.(*fakeHub).mu.Lock()
	hub.Hub.(*fakeHub).failSendOnce = map[string]error{"server/conv-1": errors.New("conversation conv-1 is gone")}
	hub.Hub.(*fakeHub).mu.Unlock()
	listed := keptPage(t, database, "Listed page", "conv-1", time.Now().Add(-2*day), false)
	if a := waitTap(t, database, tapOn(listed).ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapSent }); a.TargetConversation != "main-1" || !a.Redirected {
		t.Fatalf("redirected after the send: %+v", a)
	}
	// the main conversation refuses: not delivered, with Retry
	hub.Hub.(*fakeHub).mu.Lock()
	hub.Hub.(*fakeHub).failSendOnce = map[string]error{"server/main-2": errors.New("model unavailable")}
	hub.Hub.(*fakeHub).mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Main = "main-2" })
	hub.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "main-1", Assistant: true}, proto.Session{SessionID: "main-2", Assistant: true},
		proto.Session{SessionID: "conv-1", Assistant: true})
	mainPage := keptPage(t, database, "Main page", "main", time.Now().Add(-day), false)
	failed := waitTap(t, database, tapOn(mainPage).ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapFailed })
	view := mustPage(t, s, mainPage.ID, wire.UIRequest{}).View
	if pageItem(view, "persona.status").Text != "Not delivered" || pageItem(view, "persona.retry").Action.ID != "persona.retry:"+failed.ID || failed.Values["minutes"] != "20" {
		t.Fatalf("not delivered: %+v", view.Sections)
	}
	hub.Hub.(*fakeHub).mu.Lock()
	hub.Hub.(*fakeHub).failSendOnce = nil
	hub.Hub.(*fakeHub).mu.Unlock()
	if res := mustPage(t, s, mainPage.ID, wire.UIRequest{Action: "persona.retry:" + failed.ID}); pageItem(res.View, "persona.status").Text != "Received" {
		t.Fatalf("retried: %+v", res)
	}
	retried := waitTap(t, database, failed.ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapSent })
	if retried.TargetConversation != "main-2" || retried.Redirected {
		t.Fatalf("the main conversation now: %+v", retried)
	}
	hub.Hub.(*fakeHub).mu.Lock()
	defer hub.Hub.(*fakeHub).mu.Unlock()
	for _, p := range hub.Hub.(*fakeHub).sentOnce {
		if p["interject_background"] != false {
			t.Fatalf("a tap interrupted a turn: %+v", p)
		}
	}
}

// The switch: off until the owner turns it on, from a device with full access; each change tells the apps.
func TestPagesSwitch(t *testing.T) {
	s, hub, _ := pagesTestService(t)
	setSettings(t, s, func(v *Settings) { v.Dashboards = nil })
	request := func(method, body, role string) (int, map[string]any) {
		r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body))
		if role != "" {
			r.Header.Set(RoleHeader, role)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, out := request("GET", "", ""); code != http.StatusOK || out["dashboards"] != false {
		t.Fatalf("off by default: %d %v", code, out["dashboards"])
	}
	if code, _ := request("PUT", `{"dashboards":true}`, "answer"); code != http.StatusForbidden || s.viewsComp().DashboardsOn(context.Background()) {
		t.Fatalf("a device that can only answer: %d", code)
	}
	if code, out := request("PUT", `{"dashboards":true}`, ""); code != http.StatusOK || out["dashboards"] != true || !s.viewsComp().DashboardsOn(context.Background()) {
		t.Fatalf("on: %d %v", code, out["dashboards"])
	}
	if n := len(hub.sent("assistant_pages")); n != 1 {
		t.Fatalf("told once: %d", n)
	}
	request("PUT", `{"dashboards":true}`, "")
	request("PUT", `{"kb_topics":false}`, "")
	if n := len(hub.sent("assistant_pages")); n != 1 {
		t.Fatalf("no change, nothing told: %d", n)
	}
	if code, out := request("PUT", `{"dashboards":false}`, ""); code != http.StatusOK || out["dashboards"] != false || len(hub.sent("assistant_pages")) != 2 {
		t.Fatalf("off: %d %v", code, out["dashboards"])
	}
}

// pagesToolService is pagesTestService with the pages' write window of the hour and the sidebar's arrangement cleared
// (other tests' writes count in them), the owner speaking English, and the conversations the page tool's tests call
// from: main-1 (the main one), conv-1 and conv-2.
func pagesToolService(t *testing.T) (*Service, *pagesHub, *db.DB) {
	t.Helper()
	s, hub, database := pagesTestService(t)
	pageSQL(t, `DELETE FROM settings WHERE key = ANY($1)`, []string{db.AssistantPagesRateKey, navigationKey})
	hub.Hub.(*fakeHub).setLocale("en")
	hub.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "main-1", Assistant: true}, proto.Session{SessionID: "conv-1", Assistant: true},
		proto.Session{SessionID: "conv-2", Assistant: true})
	return s, hub, database
}

// pageSQL runs a statement on the test database (what only the owner's later controls change: a page's pause).
func pageSQL(t *testing.T, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("PERSONA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// callPage calls the page tool as conversation session on machine does.
func callPage(s *Service, machine, session string, args map[string]any) (map[string]any, error) {
	raw, _ := json.Marshal(args)
	res := s.Tool(context.Background(), ToolCall{Name: views.PageToolName, Arguments: raw, MachineID: machine, SessionID: session})
	var text strings.Builder
	for _, c := range res.Content {
		text.WriteString(c.Text)
	}
	if res.IsError {
		return nil, errors.New(text.String())
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(text.String()), &out); err != nil {
		return nil, fmt.Errorf("%v: %s", err, text.String())
	}
	return out, nil
}

func mustCallPage(t *testing.T, s *Service, session string, args map[string]any) map[string]any {
	t.Helper()
	out, err := callPage(s, "server", session, args)
	if err != nil {
		t.Fatalf("page %v from %s: %v", args["action"], session, err)
	}
	return out
}

// pageListed: the page tool is in the list conversation session on machine gets.
func pageListed(s *Service, machine, session string) bool {
	return slices.ContainsFunc(s.ToolsFor(context.Background(), machine, session), func(t proto.Tool) bool { return t.Name == views.PageToolName })
}

func runView() json.RawMessage { return json.RawMessage(runPageView) }

// createPage drafts the Morning run page from session and gives its id and its preview card.
func createPage(t *testing.T, s *Service, database *db.DB, session, title string) (string, string) {
	t.Helper()
	out := mustCallPage(t, s, session, map[string]any{"action": "create", "title": title, "icon": "heart",
		"why": "So you can see your streak at a glance.", "view": runView()})
	if out["status"] != "draft" || out["version"] != float64(1) {
		t.Fatalf("create: %v", out)
	}
	id, _ := out["id"].(string)
	p, err := database.AssistantPage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return id, p.OfferView
}

// postCardAction is the owner's tap on action of card in conversation, from the phone.
func postCardAction(t *testing.T, s *Service, conversation, card, action string) (int, map[string]any) {
	t.Helper()
	return postCardActionValues(t, s, conversation, card, action, nil)
}

// Who gets and may call the page tool: the main conversation and ordinary conversations, while Dashboards are on, on
// the built-in manager. Every other caller neither lists it nor gets a call through, with a sentence that says why.
func TestPageToolCallers(t *testing.T) {
	s, hub, _ := pagesToolService(t)
	ctx := context.Background()
	f := hub.Hub.(*fakeHub)
	f.setSessions("server", proto.Session{SessionID: "main-1", Assistant: true}, proto.Session{SessionID: "conv-1", Assistant: true},
		proto.Session{SessionID: "lead-1", Assistant: true}, proto.Session{SessionID: "inbox-1", Assistant: true},
		proto.Session{SessionID: "lark-1", Assistant: true}, proto.Session{SessionID: "ext-1", Assistant: true},
		proto.Session{SessionID: "opened-1", Assistant: true}, proto.Session{SessionID: "guest-1", Assistant: true},
		proto.Session{SessionID: "bg-1", Assistant: true}, proto.Session{SessionID: "routine-1", Assistant: true},
		proto.Session{SessionID: "trip-1", Assistant: true, Space: "trip"}, proto.Session{SessionID: "health-1", Assistant: true, Space: SpaceHealth})
	f.setSessions("box", proto.Session{SessionID: "work-1", Assistant: true})
	f.setHello(func(h *Hello) { h.Assistant.WorkMachines = []string{"box"} })
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead-1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg-1", "server"
	})
	s.originSet(ctx, "server", "inbox-1", OriginInbox, "item-1", "")
	s.originSet(ctx, "server", "lark-1", OriginLarkAgent, "lark", "lark")
	s.originSet(ctx, "server", "ext-1", OriginExtension, "", "sample-ext")
	s.originSet(ctx, "server", "opened-1", OriginUser, "", "sample-ext") // opened by an extension's token
	s.guests.mu.Lock()
	if err := s.guestsLocked(ctx); err != nil {
		t.Fatal(err)
	}
	s.guests.m["guest-1"] = &guestConv{MachineID: "server", Tools: []string{"lark_agent_reply"}, At: time.Now()}
	s.guests.mu.Unlock()
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sc.Tasks = append(sc.Tasks, schedule.Task{ID: "digest", RunMachineID: "server", RunSessionID: "routine-1"})
	sc.Mu.Unlock()

	for _, writer := range []struct{ machine, session string }{
		{"server", "main-1"},
		{"server", "conv-1"},
		{"server", "lead-1"},
		{"box", "work-1"}, // legacy WorkMachines is treated as personal
		{"server", "trip-1"},
		{"server", "health-1"},
	} {
		if !pageListed(s, writer.machine, writer.session) {
			t.Fatalf("%s/%s may write dashboards but is not given page", writer.machine, writer.session)
		}
		if _, err := callPage(s, writer.machine, writer.session, map[string]any{"action": "list"}); err != nil {
			t.Fatalf("%s/%s: %v", writer.machine, writer.session, err)
		}
	}
	// Health space dashboard writes confirm via privacy.Decide.
	answerOutboundIn(t, s, "health-1", views.PageToolName, "Morning run", "", false)
	if _, err := callPage(s, "server", "health-1", map[string]any{"action": "create", "title": "Morning run", "view": runView()}); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("declined health page create: %v", err)
	}
	refused := map[string]struct{ machine, session, says string }{
		"an Inbox handling chat":            {"server", "inbox-1", "Inbox conversations cannot call page"},
		"Lark /agent":                       {"server", "lark-1", "writes to other people"},
		"an extension's conversation":       {"server", "ext-1", "writes to other people"},
		"one an extension's token opened":   {"server", "opened-1", "writes to other people"},
		"a meeting guest":                   {"server", "guest-1", "meeting guest"},
		"the background supervisor's round": {"server", "bg-1", "background supervisor"},
		"a scheduled routine's run":         {"server", "routine-1", "routine's run"},
	}
	for name, c := range refused {
		if pageListed(s, c.machine, c.session) {
			t.Errorf("%s is given page", name)
		}
		_, err := callPage(s, c.machine, c.session, map[string]any{"action": "create", "title": "Morning run", "view": runView()})
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a supervision round's list never has it
	if slices.Contains(roundToolNames, views.PageToolName) || slices.ContainsFunc(roundTools(s.Tools(ctx)), func(t proto.Tool) bool { return t.Name == views.PageToolName }) {
		t.Fatal("a supervision round lists page")
	}
	// the tool's registry list has it (the hub's goldens measure it), a conversation's only when it may write
	if !slices.ContainsFunc(s.ToolsFor(ctx, "", ""), func(t proto.Tool) bool { return t.Name == views.PageToolName }) {
		t.Fatal("the registry's list lacks page")
	}
	// another manager's conversations: no pages there
	s.id = "m-0d0d0d"
	if pageListed(s, "server", "main-1") {
		t.Fatal("a manager other than the built-in one lists page")
	}
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "list"}); err == nil || !strings.Contains(err.Error(), "built-in assistant") {
		t.Fatalf("another manager: %v", err)
	}
	s.id = ""
	// Dashboards off: nobody; an open conversation's list is made again (its discovery cursor moves)
	on := guardDiscoveryCursorForTest(s, ctx, "server", "main-1", true, "base")
	setSettings(t, s, func(v *Settings) { v.Dashboards = nil })
	if pageListed(s, "server", "main-1") {
		t.Fatal("listed while Dashboards are off")
	}
	// Dashboards on adds the cursor's :page segment; off removes exactly that one (others, such as
	// :external-sources, stay as they are).
	if off := guardDiscoveryCursorForTest(s, ctx, "server", "main-1", true, "base"); off == on || !strings.Contains(on, ":page") || off != strings.Replace(on, ":page", "", 1) {
		t.Fatalf("the discovery cursor: on %q, off %q", on, off)
	}
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "list"}); err == nil || !strings.Contains(err.Error(), "Settings › Assistant") {
		t.Fatalf("off: %v", err)
	}
}

// create drafts a page and puts its preview in the calling conversation: the page read-only (no button, form or
// anything to tap from the page, its first three sections at most), why it exists and the three choices. A kept title
// is refused with the page that has it; bad titles, icons and views are refused with what to fix.
func TestPageCreatePreview(t *testing.T) {
	s, hub, database := pagesToolService(t)
	ctx := context.Background()
	view := `{"fallback":"Morning run: 12 days","sections":[
		{"key":"a","items":[{"type":"metric","key":"streak","label":"Streak","value":"12 days"},
			{"type":"button","key":"done","title":"Done today","action":{"id":"done","reply":"Done today"}}]},
		{"key":"b","items":[{"type":"field","key":"minutes","name":"minutes","label":"Minutes","kind":"number"}]},
		{"key":"c","items":[{"type":"row","key":"mon","title":"Monday","action":{"id":"mon","reply":"Monday"}}]},
		{"key":"d","items":[{"type":"text","key":"t","text":"Keep going"}]},
		{"key":"e","items":[{"type":"text","key":"u","text":"Too far"}]}]}`
	out := mustCallPage(t, s, "conv-1", map[string]any{"action": "create", "title": "Morning run", "icon": "heart",
		"why": "So you can see your streak.", "view": json.RawMessage(view)})
	id := out["id"].(string)
	p, err := database.AssistantPage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != db.AssistantPageDraft || p.OwnerKind != db.AssistantPageOwnerConversation || p.OwnerMachine != "server" ||
		p.OwnerRef != "conv-1" || p.CreatedSession != "conv-1" || p.Why != "So you can see your streak." || p.Icon != "heart" {
		t.Fatalf("the draft: %+v", p)
	}
	card, err := database.AssistantView(ctx, "conv-1", p.OfferView)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := wire.ParseAssistantView(card.View)
	if err != nil {
		t.Fatalf("the preview is a card: %v", err)
	}
	var keys []string
	for _, sec := range preview.Sections {
		keys = append(keys, sec.Key)
	}
	if !slices.Equal(keys, []string{"a", "c", "d", views.PageOfferSection}) || preview.Title != "Morning run" {
		t.Fatalf("the first three sections with anything left, then the choices: %v", keys)
	}
	var ids []string
	for _, a := range wire.Actions(preview) {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []string{views.PageOfferKeep, views.PageOfferKeepPin, views.PageOfferNotNow}) {
		t.Fatalf("only the choices can be tapped: %v", ids)
	}
	if pageItem(preview, "persona.why").Text != "So you can see your streak." || pageItem(preview, views.PageOfferKeep).Title != "Keep in Dashboards" ||
		pageItem(preview, views.PageOfferKeepPin).Title != "Keep and pin to the sidebar" || pageItem(preview, views.PageOfferNotNow).Title != "Not now" {
		t.Fatalf("the choices: %+v", preview.Sections[len(preview.Sections)-1])
	}
	if len(hub.sent("assistant_feed")) == 0 {
		t.Fatal("the card is put in the feed")
	}
	// the preview is the hub's: a view_update of it is refused
	if _, err := runPageTool(s, "conv-1", "view_update", map[string]any{"id": p.OfferView, "view": json.RawMessage(`{"fallback":"x","sections":[]}`)}); err == nil ||
		!strings.Contains(err.Error(), "page update") {
		t.Fatalf("view_update of a preview: %v", err)
	}

	for name, args := range map[string]map[string]any{
		"a reserved title":      {"title": "Inbox (2)"},
		"a title on two lines":  {"title": "Morning\nrun"},
		"a settings icon":       {"title": "Running", "icon": "settings"},
		"html":                  {"title": "Running", "view": json.RawMessage(`{"fallback":"x","sections":[{"items":[{"type":"html","key":"h","html":"<p>x</p>"}]}]}`)},
		"no fallback":           {"title": "Running", "view": json.RawMessage(`{"sections":[]}`)},
		"a why of three lines":  {"title": "Running", "why": "a\nb\nc"},
		"an action of the hubs": {"title": "Running", "view": json.RawMessage(`{"fallback":"x","sections":[{"items":[{"type":"button","key":"b","title":"B","action":{"id":"persona.pin","reply":"Pin"}}]}]}`)},
	} {
		args["action"] = "create"
		if args["view"] == nil {
			args["view"] = runView()
		}
		if _, err := callPage(s, "server", "conv-1", args); err == nil {
			t.Errorf("%s: created", name)
		}
	}
	// titles in Latin letters are refused as whole words only
	for title, refused := range map[string]bool{"Personal budget": false, "Todoist export": false, "Inbox · work": true} {
		_, err := callPage(s, "server", "conv-2", map[string]any{"action": "create", "title": title, "view": runView()})
		if (err != nil) != refused {
			t.Errorf("%q: %v", title, err)
		}
	}

	// a kept page's title: the page that has it
	if code, _ := postCardAction(t, s, "conv-1", p.OfferView, views.PageOfferKeep); code != http.StatusOK {
		t.Fatalf("keep: %d", code)
	}
	exists := mustCallPage(t, s, "main-1", map[string]any{"action": "create", "title": "morning RUN", "view": runView()})
	if exists["error"] != "exists" || exists["id"] != id {
		t.Fatalf("exists: %v", exists)
	}
}

// runPageTool calls another assistant tool from conversation self on server.
func runPageTool(s *Service, self, name string, args map[string]any) (string, error) {
	return callToolText(s, "server", self, name, args)
}

// update, get, list and remove: who may, the version check, the refusals, the taps get gives, and what the main
// conversation reads of the others' pages. A new main conversation writes the old one's pages.
func TestPageUpdateGetListRemove(t *testing.T) {
	s, hub, database := pagesToolService(t)
	ctx := context.Background()
	mainPage, mainCard := createPage(t, s, database, "main-1", "Morning run")
	convPage, convCard := createPage(t, s, database, "conv-1", "Reading list")
	// a draft's update redraws its preview
	before, _ := database.AssistantView(ctx, "conv-1", convCard)
	newer := `{"fallback":"Reading list: 3 books","sections":[{"key":"books","items":[{"type":"text","key":"n","text":"3 books"}]}]}`
	if out := mustCallPage(t, s, "conv-1", map[string]any{"action": "update", "id": convPage, "view": json.RawMessage(newer), "note": "three now"}); out["version"] != float64(2) {
		t.Fatalf("update: %v", out)
	}
	after, _ := database.AssistantView(ctx, "conv-1", convCard)
	if after.Version != before.Version+1 || !strings.Contains(string(after.View), "3 books") {
		t.Fatalf("the preview follows the draft: %s", after.View)
	}
	for _, c := range []struct{ conversation, card string }{{"main-1", mainCard}, {"conv-1", convCard}} {
		if code, out := postCardAction(t, s, c.conversation, c.card, views.PageOfferKeep); code != http.StatusOK {
			t.Fatalf("keep: %d %v", code, out)
		}
	}
	// a conversation writes its own page, not another's
	if _, err := callPage(s, "server", "conv-2", map[string]any{"action": "update", "id": convPage, "view": runView()}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("another conversation's page: %v", err)
	}
	if _, err := callPage(s, "server", "conv-1", map[string]any{"action": "update", "id": mainPage, "view": runView()}); err == nil {
		t.Fatal("conv-1 wrote the main conversation's page")
	}
	// the version check, and the title of a kept page
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": mainPage, "view": runView(), "version": 7}); err == nil ||
		!strings.HasPrefix(err.Error(), "version_conflict") || !strings.Contains(err.Error(), "page get") {
		t.Fatalf("version conflict: %v", err)
	}
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": mainPage, "view": runView(), "title": "Runs"}); err == nil {
		t.Fatal("a kept page's title changed")
	}
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": mainPage,
		"view": json.RawMessage(`{"fallback":"x","sections":[{"items":[{"type":"metric","key":"m"}]}]}`)}); err == nil || !strings.Contains(err.Error(), "invalid view") {
		t.Fatalf("a bad view: %v", err)
	}
	invalidations := len(pageInvalidations(hub, mainPage))
	if out := mustCallPage(t, s, "main-1", map[string]any{"action": "update", "id": mainPage, "view": runView(), "version": 1}); out["version"] != float64(2) {
		t.Fatalf("update: %v", out)
	}
	waitFor(t, "the page told", func() bool { return len(pageInvalidations(hub, mainPage)) > invalidations })
	// paused by the owner: refused, saying to ask
	pageSQL(t, `UPDATE assistant_pages SET paused = true, paused_by = 'owner' WHERE id = $1`, mainPage)
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": mainPage, "view": runView()}); err == nil || !strings.HasPrefix(err.Error(), "paused_by_owner") {
		t.Fatalf("paused: %v", err)
	}
	pageSQL(t, `UPDATE assistant_pages SET paused = false, paused_by = '' WHERE id = $1`, mainPage)

	// get: the page and its latest taps
	mustPage(t, s, mainPage, wire.UIRequest{Action: "done", Values: map[string]string{"minutes": "30"}, State: pageState2("", 2)})
	got := mustCallPage(t, s, "main-1", map[string]any{"action": "get", "id": mainPage})
	taps, _ := got["recent_actions"].([]any)
	if got["title"] != "Morning run" || got["status"] != "active" || got["version"] != float64(2) || got["view"] == nil || len(taps) != 1 ||
		taps[0].(map[string]any)["action"] != "done" || taps[0].(map[string]any)["values"].(map[string]any)["minutes"] != "30" || got["read_only"] != nil {
		t.Fatalf("get: %v", got)
	}
	// the main conversation reads conv-1's page, read only; conv-2 does not
	if ro := mustCallPage(t, s, "main-1", map[string]any{"action": "get", "id": convPage}); ro["read_only"] != true {
		t.Fatalf("main reads another's: %v", ro)
	}
	if _, err := callPage(s, "server", "conv-2", map[string]any{"action": "get", "id": convPage}); err == nil {
		t.Fatal("conv-2 read conv-1's page")
	}
	// list: what the caller writes; the main conversation also the others'
	listed := func(session string) (mine, others []string) {
		out := mustCallPage(t, s, session, map[string]any{"action": "list"})
		for _, e := range out["pages"].([]any) {
			mine = append(mine, e.(map[string]any)["id"].(string))
		}
		if ro, ok := out["read_only"].([]any); ok {
			for _, e := range ro {
				others = append(others, e.(map[string]any)["id"].(string))
			}
		}
		return mine, others
	}
	if mine, others := listed("main-1"); !slices.Equal(mine, []string{mainPage}) || !slices.Equal(others, []string{convPage}) {
		t.Fatalf("main's list: %v %v", mine, others)
	}
	if mine, others := listed("conv-1"); !slices.Equal(mine, []string{convPage}) || others != nil {
		t.Fatalf("conv-1's list: %v %v", mine, others)
	}

	// a new main conversation writes the old one's page; the old one, now an ordinary conversation, does not
	hub.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "main-1", Assistant: true}, proto.Session{SessionID: "main-2", Assistant: true},
		proto.Session{SessionID: "conv-1", Assistant: true}, proto.Session{SessionID: "conv-2", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.Main = "main-2" })
	if out := mustCallPage(t, s, "main-2", map[string]any{"action": "update", "id": mainPage, "view": runView()}); out["version"] != float64(3) {
		t.Fatalf("the new main conversation: %v", out)
	}
	if _, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": mainPage, "view": runView()}); err == nil {
		t.Fatal("the old main conversation still writes the main conversation's page")
	}

	// remove: a reason, then Recently removed, with it
	if _, err := callPage(s, "server", "conv-1", map[string]any{"action": "remove", "id": convPage}); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("no reason: %v", err)
	}
	lists := len(hub.sent("assistant_pages"))
	if out := mustCallPage(t, s, "conv-1", map[string]any{"action": "remove", "id": convPage, "reason": "You finished the list."}); out["status"] != "removed" {
		t.Fatalf("remove: %v", out)
	}
	if len(hub.sent("assistant_pages")) != lists+1 {
		t.Fatal("the places are told")
	}
	index := mustPage(t, s, views.PagesIndex, wire.UIRequest{}).View
	if row := pageItem(index, "removed:"+convPage); !strings.HasPrefix(row.Subtitle, "Removed by Persona ") || !strings.HasSuffix(row.Subtitle, ": You finished the list.") {
		t.Fatalf("Recently removed says why: %+v", row)
	}
	if _, err := callPage(s, "server", "conv-1", map[string]any{"action": "update", "id": convPage, "view": runView()}); err == nil || !strings.HasPrefix(err.Error(), "removed") {
		t.Fatalf("a removed page: %v", err)
	}
	// a draft is withdrawn: its card says so
	draft, draftCard := createPage(t, s, database, "conv-2", "Weekly watch")
	mustCallPage(t, s, "conv-2", map[string]any{"action": "remove", "id": draft, "reason": "Not needed after all."})
	card, _ := database.AssistantView(ctx, "conv-2", draftCard)
	v, _ := wire.ParseAssistantView(card.View)
	if pageItem(v, "persona.closed").Text != "Withdrawn: Persona took this draft back." || len(wire.Actions(v)) != 0 {
		t.Fatalf("the withdrawn draft's card: %s", card.View)
	}
}

// pageInvalidations are the extension_ui invalidations the apps were sent for ui of the pages.
func pageInvalidations(hub *pagesHub, ui string) []map[string]any {
	var out []map[string]any
	for _, m := range hub.sent("extension_ui") {
		if m["extension"] == extmgr.PagesExtension && m["id"] == ui && m["invalidate"] == true {
			out = append(out, m)
		}
	}
	return out
}

// The owner's choice on the preview card is made in its own request: Keep and pin makes the page kept and pinned
// (the places told, its keys shown in the sidebar) at once; Not now declines; a draft that expired says so on its card
// and cannot be kept; a full sidebar keeps without pinning; Dashboards off keeps nothing.
func TestPageOfferChoices(t *testing.T) {
	s, hub, database := pagesToolService(t)
	ctx := context.Background()
	pinned, pinCard := createPage(t, s, database, "main-1", "Morning run")
	code, out := postCardAction(t, s, "main-1", pinCard, views.PageOfferKeepPin)
	if code != http.StatusOK {
		t.Fatalf("keep and pin: %d %v", code, out)
	}
	p, _ := database.AssistantPage(ctx, pinned)
	if p.Status != db.AssistantPageActive || !p.Pinned || p.KeptDevice != "phone" {
		t.Fatalf("kept and pinned: %+v", p)
	}
	places := s.viewsComp().PagePlaces(ctx, i18n.En)
	if len(places) != 2 || places[0].ID != views.PagesIndex || places[1].ID != pinned {
		t.Fatalf("the places: %+v", places)
	}
	if len(hub.sent("assistant_pages")) == 0 || len(hub.sent("navigation")) == 0 {
		t.Fatal("the places and the sidebar's arrangement are told")
	}
	var n navprefs.Record
	if _, err := database.Setting(ctx, navigationKey, &n); err != nil || n.Pages == nil ||
		!slices.Contains(n.Pages.Shown, "p:-pages/index") || !slices.Contains(n.Pages.Shown, "p:-pages/"+pinned) {
		t.Fatalf("shown: %+v %v", n.Pages, err)
	}
	// the answer goes to the conversation as the card's reply, as any card's
	a := waitCardAction(t, database, "main-1", pinCard)
	if a.Action != views.PageOfferKeepPin || !strings.HasPrefix(a.Reply+a.Text, "Keep and pin to the sidebar") {
		t.Fatalf("the card's answer: %+v", a)
	}

	no, noCard := createPage(t, s, database, "conv-1", "Reading list")
	if code, _ := postCardAction(t, s, "conv-1", noCard, views.PageOfferNotNow); code != http.StatusOK {
		t.Fatalf("not now: %d", code)
	}
	if p, _ := database.AssistantPage(ctx, no); p.Status != db.AssistantPageRemoved || p.RemovedBy != db.AssistantPageRemovedByDeclined || p.Listed() {
		t.Fatalf("declined: %+v", p)
	}

	// expired: the card says so, and Keep is refused with the card as it is now
	old, oldCard := createPage(t, s, database, "conv-2", "Weekly watch")
	st, _ := s.viewsComp().PageStore()
	s.viewsComp().CleanPages(ctx, st, time.Now().Add(db.AssistantPageDraftLife+time.Hour))
	card, _ := database.AssistantView(ctx, "conv-2", oldCard)
	v, _ := wire.ParseAssistantView(card.View)
	if pageItem(v, "persona.closed").Text != "Expired: this draft wasn't kept within 7 days." || len(wire.Actions(v)) != 0 {
		t.Fatalf("the expired draft's card: %s", card.View)
	}
	if code, out := postCardAction(t, s, "conv-2", oldCard, views.PageOfferKeep); code != http.StatusConflict || out["code"] != "view_changed" {
		t.Fatalf("keep an expired draft: %d %v", code, out)
	}
	if p, _ := database.AssistantPage(ctx, old); p.Status != db.AssistantPageRemoved {
		t.Fatalf("still expired: %+v", p)
	}

	// Dashboards off: nothing kept, the card not answered
	off, offCard := createPage(t, s, database, "conv-2", "Plants")
	setSettings(t, s, func(v *Settings) { v.Dashboards = nil })
	if code, out := postCardAction(t, s, "conv-2", offCard, views.PageOfferKeep); code != http.StatusConflict || out["code"] != "dashboards_off" {
		t.Fatalf("off: %d %v", code, out)
	}
	if p, _ := database.AssistantPage(ctx, off); p.Status != db.AssistantPageDraft {
		t.Fatalf("not kept while off: %+v", p)
	}
	if a, _ := database.AssistantViewAction(ctx, "conv-2", offCard); a != nil {
		t.Fatalf("the card is not answered: %+v", a)
	}
}

// waitCardAction is the owner's answer on card of conversation once it is stored.
func waitCardAction(t *testing.T, database *db.DB, conversation, card string) *db.AssistantViewActionRow {
	t.Helper()
	var a *db.AssistantViewActionRow
	waitFor(t, "the card's answer", func() bool {
		a, _ = database.AssistantViewAction(context.Background(), conversation, card)
		return a != nil
	})
	return a
}

func TestPagesOfADeletedConversation(t *testing.T) {
	s, hub, database := pagesToolService(t)
	ctx := context.Background()
	id, card := createPage(t, s, database, "conv-1", "Reading list")
	if code, _ := postCardAction(t, s, "conv-1", card, views.PageOfferKeep); code != http.StatusOK {
		t.Fatalf("keep: %d", code)
	}
	if _, _, err := database.SetAssistantPageOverview(ctx, id, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	gid := views.OverviewCardID(id)
	draft, _ := createPage(t, s, database, "conv-1", "Weekly watch")
	lists := len(hub.sent("assistant_pages"))
	if err := s.deleteConversation(ctx, "server", "conv-1"); err != nil {
		t.Fatal(err)
	}
	p, _ := database.AssistantPage(ctx, id)
	if p.Status != db.AssistantPageRemoved || p.RemovedBy != db.AssistantPageRemovedByConversation || !p.Listed() {
		t.Fatalf("in Recently removed: %+v", p)
	}
	if d, _ := database.AssistantPage(ctx, draft); d.Status != db.AssistantPageRemoved || d.Listed() {
		t.Fatalf("its draft goes, unlisted: %+v", d)
	}
	waitFor(t, "Overview removal", func() bool { return len(hub.sent("assistant_pages")) > lists && len(pageInvalidations(hub, gid)) > 0 })
	index := mustPage(t, s, views.PagesIndex, wire.UIRequest{}).View
	if row := pageItem(index, "removed:"+id); row.Title != "Reading list" {
		t.Fatalf("listed in Recently removed: %+v", index.Sections)
	}
	if res := mustPage(t, s, views.PagesIndex, wire.UIRequest{Action: "persona.restore:" + id}); res.Toast != "Restored" {
		t.Fatalf("restore: %+v", res)
	}
	p, _ = database.AssistantPage(ctx, id)
	if p.Status != db.AssistantPageActive || p.OwnerKind != db.AssistantPageOwnerMain || p.OwnerRef != "" {
		t.Fatalf("the main conversation's now: %+v", p)
	}
	if out := mustCallPage(t, s, "main-1", map[string]any{"action": "update", "id": id, "view": runView()}); out["version"] != float64(2) {
		t.Fatalf("main writes it: %v", out)
	}
}

// A thousand writes of one page: past 60 an hour each is refused as rate_limited, and the -pages events stay within
// their budget. Neither drafts nor updates push or count in the card ledger.
func TestPageWritesLimitedQuietAndUncounted(t *testing.T) {
	s, hub, database := pagesToolService(t)
	ctx := context.Background()
	ledger := func() string {
		var m json.RawMessage
		if _, err := database.Setting(ctx, cardLedgerKey, &m); err != nil {
			t.Fatal(err)
		}
		return string(m)
	}
	ledgerBefore := ledger()
	id, card := createPage(t, s, database, "main-1", "Morning run")
	if code, _ := postCardAction(t, s, "main-1", card, views.PageOfferKeep); code != http.StatusOK {
		t.Fatalf("keep: %d", code)
	}
	written, limited := 0, 0
	for i := 0; i < 1000; i++ {
		_, err := callPage(s, "server", "main-1", map[string]any{"action": "update", "id": id, "view": runView()})
		switch {
		case err == nil:
			written++
		case strings.HasPrefix(err.Error(), "rate_limited"):
			limited++
		default:
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if written != db.AssistantPageWritesPerHour-1 || limited != 1000-written { // the draft was the hour's first write
		t.Fatalf("written %d, limited %d", written, limited)
	}
	waitFor(t, "the last write told", func() bool {
		waiting, _ := s.viewsComp().PageEventWaiting(id)
		return !waiting
	})
	var events int
	for _, m := range append(hub.sent("extension_ui"), hub.sent("assistant_pages")...) {
		if m["type"] == "assistant_pages" || m["extension"] == extmgr.PagesExtension {
			events++
		}
	}
	if events == 0 || events > views.PageEventBudget {
		t.Fatalf("%d -pages events for a thousand writes (budget %d in %v)", events, views.PageEventBudget, views.PageEventWindow)
	}
	if p := hub.Hub.(*fakeHub).pushed(); len(p) != 0 {
		t.Fatalf("a draft or an update pushed: %+v", p)
	}
	if after := ledger(); after != ledgerBefore {
		t.Fatalf("the card ledger counted: %s -> %s", ledgerBefore, after)
	}
}

// persona_settings reads the Dashboards switch and never changes it: the owner does, in Settings › Assistant.
func TestDashboardsSettingReadOnly(t *testing.T) {
	s, _, _ := pagesToolService(t)
	get, err := runPageTool(s, "main-1", "persona_settings", map[string]any{"action": "get", "key": dashboardsSettingKey})
	if err != nil || get != "true" {
		t.Fatalf("get: %q %v", get, err)
	}
	if _, err := runPageTool(s, "main-1", "persona_settings", map[string]any{"action": "set", "key": dashboardsSettingKey, "value": false}); err == nil ||
		!strings.Contains(err.Error(), "does not take") {
		t.Fatalf("set: %v", err)
	}
	if !s.viewsComp().DashboardsOn(context.Background()) {
		t.Fatal("changed")
	}
	for _, l := range i18n.Langs {
		if title := i18n.T(l, "assistant-settings_tool.title_dashboards"); title == "" || strings.HasPrefix(title, "assistant-") {
			t.Fatalf("%s: no title", l)
		}
	}
	// the built-in manager names the capability, another manager does not
	if caps := views.WithPages(nil, "", s.viewsComp()); len(caps) != 0 {
		t.Fatalf("not the built-in manager's id: %v", caps)
	}
	if caps := views.WithPages(nil, "assistant", s.viewsComp()); !slices.Equal(caps, []string{"assistant_pages"}) {
		t.Fatalf("the built-in manager: %v", caps)
	}
	if caps := views.WithPages(nil, "m-0d0d0d", s.viewsComp()); len(caps) != 0 {
		t.Fatalf("another manager: %v", caps)
	}
}

// End to end over the real routes (phase 1's acceptance): the main conversation drafts a page, its preview is in the
// feed, the owner keeps it while the computer is offline and the places list it at once, a tap on the page is received
// within its request and delivered after the turn under way as the owner's message with the tag, the footer says
// Delivered and then Persona is working, and the page's update tells the apps and clears the footer at the turn's end.
func TestDashboardsEndToEnd(t *testing.T) {
	s, hub, database := pagesToolService(t)
	f := hub.Hub.(*fakeHub)
	ctx, cancel := context.WithCancel(context.Background())
	ext := extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Store: database, Pages: views.PagesHook(func() *views.Component { return s.viewsComp() })})
	done := make(chan struct{})
	go func() { _ = ext.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the extensions did not stop")
		}
	})
	select {
	case <-ext.Started():
	case <-time.After(10 * time.Second):
		t.Fatal("the extensions did not start")
	}
	extRequest := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(extwire.HeaderDevice, "phone")
		r.Header.Set(extwire.HeaderRole, "full")
		r.Header.Set(extwire.HeaderLang, "en")
		w := httptest.NewRecorder()
		ext.ServeHTTP(w, r)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	pagesListed := func() []string {
		t.Helper()
		code, out := extRequest(http.MethodGet, "/api/v1/extensions/-/ui", "")
		if code != http.StatusOK {
			t.Fatalf("places: %d %v", code, out)
		}
		var ids []string
		for _, p := range out["ui"].([]any) {
			if place := p.(map[string]any); place["extension"] == extmgr.PagesExtension {
				ids = append(ids, place["id"].(string))
			}
		}
		return ids
	}
	if got := pagesListed(); got != nil {
		t.Fatalf("nothing kept, nothing listed: %v", got)
	}

	// 1. the main conversation drafts the page; its preview is in the feed
	created := mustCallPage(t, s, "main-1", map[string]any{"action": "create", "title": "Morning run", "icon": "heart",
		"why": "So you see your streak.", "view": runView()})
	id := created["id"].(string)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/main-1/feed", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var feed struct {
		Items []FeedItem `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &feed); err != nil || w.Code != http.StatusOK {
		t.Fatalf("feed: %d %v", w.Code, err)
	}
	p, _ := database.AssistantPage(context.Background(), id)
	if !slices.ContainsFunc(feed.Items, func(it FeedItem) bool { return it.Kind == assistantwire.FeedView && it.Ref == p.OfferView }) {
		t.Fatalf("the preview is in the feed: %+v", feed.Items)
	}

	// 2. the computer goes offline; the owner's Keep makes the page at once
	f.mu.Lock()
	if f.nodes == nil {
		f.nodes = map[string]nodeAnswer{}
	}
	offline := func(string, json.RawMessage) (any, error) { return nil, fmt.Errorf("server: %w", apierr.ErrOffline) }
	f.nodes[DeviceSessionGet], f.nodes[DeviceSessionSendOnce] = offline, offline
	f.mu.Unlock()
	lists, navs := len(hub.sent("assistant_pages")), len(hub.sent("navigation"))
	code, out := postCardAction(t, s, "main-1", p.OfferView, views.PageOfferKeep)
	if code != http.StatusOK {
		t.Fatalf("keep: %d %v", code, out)
	}
	if got := pagesListed(); !slices.Equal(got, []string{views.PagesIndex}) {
		t.Fatalf("the Dashboards place at once: %v", got)
	}
	if len(hub.sent("assistant_pages")) != lists+1 || len(hub.sent("navigation")) != navs+1 {
		t.Fatal("assistant_pages and navigation are told before the answer")
	}
	answer := waitCardAction(t, database, "main-1", p.OfferView)
	waitFor(t, "the answer waiting for the computer", func() bool {
		answer, _ = database.AssistantViewAction(context.Background(), "main-1", p.OfferView)
		return answer.Status == "pending" && answer.Error != ""
	})
	f.mu.Lock()
	delete(f.nodes, DeviceSessionGet)
	delete(f.nodes, DeviceSessionSendOnce)
	sentBefore := len(f.sentOnce)
	f.mu.Unlock()

	// 3. a tap on the page: Received within its request
	state := views.PageState{V: 1}.Encode()
	code, out = extRequest(http.MethodPost, "/api/v1/extensions/-pages/-/ui/"+id,
		`{"action":"done","values":{"minutes":"32"},"state":`+mustQuote(state)+`,"context":{"ui_version":10}}`)
	if code != http.StatusOK || out["toast"] != "Received" {
		t.Fatalf("the tap: %d %v", code, out)
	}
	tap := lastTap(t, database, id)
	sent := waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.Status == db.AssistantPageTapSent })
	if sent.TargetConversation != "main-1" || sent.Redirected {
		t.Fatalf("delivered to the main conversation: %+v", sent)
	}
	// 4. the owner's message, with the tag the apps hide, after the turn under way
	f.mu.Lock()
	var message map[string]any
	for _, m := range f.sentOnce[sentBefore:] {
		if m["client_msg_id"] == tap.MessageID {
			message = m
		}
	}
	f.mu.Unlock()
	wantTag := `<persona-action view="-pages/` + id + `" action="done">{"values":{"minutes":"32"}}</persona-action>`
	if message == nil || message["session_id"] != "main-1" || !strings.HasSuffix(message["text"].(string), wantTag) || message["interject_background"] != false {
		t.Fatalf("the owner's message: %+v", message)
	}
	footer := func() wire.Component {
		t.Helper()
		code, out := extRequest(http.MethodPost, "/api/v1/extensions/-pages/-/ui/"+id, `{"context":{"ui_version":10}}`)
		if code != http.StatusOK {
			t.Fatalf("the page: %d %v", code, out)
		}
		raw, _ := json.Marshal(out["view"])
		var v wire.View
		_ = json.Unmarshal(raw, &v)
		return pageItem(&v, "persona.status")
	}
	if got := footer(); got.Text != "Delivered to Persona" {
		t.Fatalf("delivered: %+v", got)
	}
	// 5. its turn starts: Persona is working
	s.viewsComp().PageTurnStarted("server", "main-1", time.Now())
	waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.TurnStartedAt != nil })
	if got := footer(); got.Text != "Persona is working" {
		t.Fatalf("working: %+v", got)
	}
	// 6. the turn updates the page: the apps are told to draw it again; at the turn's end the line goes
	told := len(pageInvalidations(hub, id))
	mustCallPage(t, s, "main-1", map[string]any{"action": "update", "id": id, "view": runView(), "note": "32 minutes today"})
	waitFor(t, "the page's invalidation", func() bool { return len(pageInvalidations(hub, id)) > told })
	s.viewsComp().PageTurnEnded("server", "main-1", time.Now())
	waitTap(t, database, tap.ID, func(a *db.AssistantPageActionRow) bool { return a.TurnEndedAt != nil })
	if got := footer(); got.Type != "" {
		t.Fatalf("the page answered, the line goes: %+v", got)
	}
	if s.viewsComp().PagesPreempted() != 0 {
		t.Fatal("a tap preempted a turn")
	}
}

func mustQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
