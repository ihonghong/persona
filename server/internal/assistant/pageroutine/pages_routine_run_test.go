package pageroutine

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(main *testing.M) { os.Exit(dbtest.Main(main)) }

type promptHost struct {
	*fakeHost
	component *views.Component
}

func (host promptHost) Views() *views.Component { return host.component }

type promptViewsHost struct {
	views.Host
	store platform.Store
}

func (host promptViewsHost) AssistantID() string   { return "" }
func (host promptViewsHost) Store() platform.Store { return host.store }
func (host promptViewsHost) Logf(string, ...any)   {}

func TestPageRoutineBindingChangedDuringApproval(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is unset")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	id := db.NewAssistantPageID()
	if _, err := database.CreateAssistantPage(ctx, db.NewAssistantPage{
		ID: id, Title: "Summary", OwnerKind: db.AssistantPageOwnerMain, CreatedMachine: "server",
		CreatedSession: "main-1", OfferView: "view-" + id, At: time.Now(),
		Watch: []byte(`{"display":"number","question":"Count"}`),
		View:  []byte(`{"fallback":"Summary","sections":[{"items":[{"type":"text","key":"summary","text":"Count"}]}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	page, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	target := writablePage{store: database, page: page, granter: "owner"}
	if !target.Current(ctx, "") {
		t.Fatal("new routine cannot be approved on an unbound page")
	}
	if _, _, err := database.BindAssistantPageRoutineWithGrant(ctx, id, "other", time.Now(), "owner"); err != nil {
		t.Fatal(err)
	}
	if target.Current(ctx, "") || !target.Current(ctx, "other") {
		t.Fatal("approval did not recheck the saved binding")
	}
	if _, _, err := target.Bind(ctx, "new", time.Now(), true); err == nil || !strings.Contains(err.Error(), `pass id="other"`) {
		t.Fatalf("competing bind did not identify the existing routine: %v", err)
	}
	if granted, err := database.HasAssistantPageDataGrant(ctx, id, db.AssistantPageGrantRoutine, "new"); err != nil || granted {
		t.Fatalf("losing routine got access: granted=%t, err=%v", granted, err)
	}
}

func TestPageRoutineSlotPrompt(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is unset")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	_, fake := newFake(t)
	service := New(promptHost{fake, views.New(promptViewsHost{store: repositorystore.New(database)})})
	for _, watch := range []map[string]any{
		{"question": "Private total", "display": "number", "unit": "unit-xyz"},
		{"question": "Private report", "display": "table", "columns": []string{"private-column"}},
	} {
		display := watch["display"].(string)
		id := db.NewAssistantPageID()
		title := "Summary " + display
		if _, err := database.CreateAssistantPage(ctx, db.NewAssistantPage{
			ID: id, Title: title, Icon: "heart", OwnerKind: db.AssistantPageOwnerMain,
			CreatedMachine: "server", CreatedSession: "main-1", OfferView: "view-" + id, At: time.Now(),
			Watch: views.PageJSON(watch), View: json.RawMessage(`{"fallback":"Summary","sections":[{"key":"summary","items":[{"type":"metric","key":"streak","label":"Streak","value":"12 days"},{"type":"text","key":"h1","text":"Last week"}]}]}`),
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		task := schedule.Task{ID: "rt_" + display, PageID: id, Title: title, Prompt: "Update dashboard.", Repeat: schedule.RepeatDaily}
		page, _, err := database.BindAssistantPageRoutine(ctx, id, task.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		grant := db.AssistantPageGrantRow{PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: task.ID, CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{"streak":"metric","h1":"metric","gone":"text"}}`)}
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		task.PageHeader, err = service.PrepareRun(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		full := schedule.TaskPrompt(task, time.Now(), time.Now(), time.UTC, false, true, false)
		for _, forbidden := range []string{"Private total", "Private report", "unit-xyz", "private-column", "`reading`", "alert_text", "\"h1\"", "\"gone\""} {
			if strings.Contains(full, forbidden) {
				t.Errorf("unauthorized %q in run prompt", forbidden)
			}
		}
		for _, required := range []string{id, `"streak":"metric"`, `action: "patch"`, `items`} {
			if !strings.Contains(full, required) {
				t.Errorf("missing %q in header %s", required, task.PageHeader)
			}
		}
		grant.Slots = json.RawMessage(`{"reading":true}`)
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		header, err := service.PrepareRun(ctx, task)
		if err != nil || !strings.Contains(header, watch["question"].(string)) || strings.Contains(header, "`items`") {
			t.Errorf("reading only: %s %v", header, err)
		}
		grant.Slots = json.RawMessage(`{"items":{"streak":"text"}}`)
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		if header, err := service.PrepareRun(ctx, task); err == nil || header != "" {
			t.Errorf("no matching slots: %s %v", header, err)
		}
	}
}

// TestPageRoutineKeylessPageRuns: a dashboard drawn without component keys and kept with its routine holds the empty
// grant Keep recorded then. Its scheduled run gives the page its keys, rewrites that grant once to name exactly them, and
// is prepared with them rather than skipped for lack of permission; the next run changes nothing.
func TestPageRoutineKeylessPageRuns(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is unset")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	_, fake := newFake(t)
	service := New(promptHost{fake, views.New(promptViewsHost{store: repositorystore.New(database)})})
	id := db.NewAssistantPageID()
	if _, err := database.CreateAssistantPage(ctx, db.NewAssistantPage{
		ID: id, Title: "Spending", Icon: "heart", OwnerKind: db.AssistantPageOwnerMain,
		CreatedMachine: "server", CreatedSession: "main-1", OfferView: "view-" + id, At: time.Now(),
		View: json.RawMessage(`{"fallback":"Spending","sections":[{"items":[{"type":"header","title":"Spending"},{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"}]},{"type":"markdown","text":"Updated Monday"}]}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	task := schedule.Task{ID: "rt_spending", PageID: id, Title: "Spending", Prompt: "Update dashboard.", Repeat: schedule.RepeatDaily}
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, task.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, db.AssistantPageGrantRow{
		PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: task.ID, GrantedBy: "owner",
		CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{},"reading":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	before, err := database.AssistantPage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	header, err := service.PrepareRun(ctx, task)
	if err != nil {
		t.Fatalf("run skipped: %v", err)
	}
	if !strings.Contains(header, `"persona.field.`) || !strings.Contains(header, `":"stat_grid"`) || strings.Contains(header, "markdown") {
		t.Fatalf("run header: %s", header)
	}
	state := func() (string, string, int64) {
		t.Helper()
		page, err := database.AssistantPage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		grants, err := database.AssistantPageGrants(ctx, id)
		if err != nil || len(grants) != 1 {
			t.Fatalf("grants %+v %v", grants, err)
		}
		return string(page.View), string(grants[0].Slots), page.Version
	}
	view, grant, version := state()
	if version != before.Version || !strings.Contains(grant, "persona.field.") || !strings.Contains(grant, `"stat_grid"`) {
		t.Fatalf("after the first run: version %d → %d, grant %s", before.Version, version, grant)
	}
	if _, err := service.PrepareRun(ctx, task); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if v2, g2, n2 := state(); v2 != view || g2 != grant || n2 != version {
		t.Fatalf("the second run changed the page or its grant: %s %s %d", v2, g2, n2)
	}
	if _, err := database.RevokeAssistantPageData(ctx, id, db.AssistantPageGrantRoutine, task.ID); err != nil {
		t.Fatal(err)
	}
	if header, err := service.PrepareRun(ctx, task); err == nil || header != "" {
		t.Fatalf("revoked grant: %s %v", header, err)
	}
}

// TestPageRoutineKeylessPausedOrRevoked: a paused page's run is skipped before anything is keyed, and is keyed and run
// once resumed; a page whose grant was revoked before its first run is keyed without a grant appearing, and skipped.
func TestPageRoutineKeylessPausedOrRevoked(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is unset")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	_, fake := newFake(t)
	service := New(promptHost{fake, views.New(promptViewsHost{store: repositorystore.New(database)})})
	keyless := func(name string) (string, schedule.Task) {
		t.Helper()
		id := db.NewAssistantPageID()
		if _, err := database.CreateAssistantPage(ctx, db.NewAssistantPage{
			ID: id, Title: name, Icon: "heart", OwnerKind: db.AssistantPageOwnerMain,
			CreatedMachine: "server", CreatedSession: "main-1", OfferView: "view-" + id, At: time.Now(),
			View: json.RawMessage(`{"fallback":"Spending","sections":[{"items":[{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"}]}]}]}`),
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		task := schedule.Task{ID: "rt_" + id, PageID: id, Title: name, Prompt: "Update dashboard.", Repeat: schedule.RepeatDaily}
		if _, _, err := database.BindAssistantPageRoutine(ctx, id, task.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := database.GrantAssistantPageData(ctx, db.AssistantPageGrantRow{
			PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: task.ID, GrantedBy: "owner",
			CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{},"reading":false}`),
		}); err != nil {
			t.Fatal(err)
		}
		return id, task
	}
	view := func(id string) string {
		t.Helper()
		page, err := database.AssistantPage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return string(page.View)
	}

	paused, task := keyless("Paused")
	if _, _, err := database.PauseAssistantPage(ctx, paused, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if header, err := service.PrepareRun(ctx, task); err == nil || header != "" || strings.Contains(view(paused), "persona.field.") {
		t.Fatalf("paused: %s %v %s", header, err, view(paused))
	}
	if _, _, err := database.PauseAssistantPage(ctx, paused, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if header, err := service.PrepareRun(ctx, task); err != nil || !strings.Contains(header, "persona.field.") {
		t.Fatalf("resumed: %s %v", header, err)
	}

	revoked, task := keyless("Revoked")
	if _, err := database.RevokeAssistantPageData(ctx, revoked, db.AssistantPageGrantRoutine, task.ID); err != nil {
		t.Fatal(err)
	}
	if header, err := service.PrepareRun(ctx, task); err == nil || header != "" {
		t.Fatalf("revoked: %s %v", header, err)
	}
	grants, err := database.AssistantPageGrants(ctx, revoked)
	if err != nil || len(grants) != 0 || !strings.Contains(view(revoked), "persona.field.") {
		t.Fatalf("revoked: grants %+v %v, view %s", grants, err, view(revoked))
	}
}
