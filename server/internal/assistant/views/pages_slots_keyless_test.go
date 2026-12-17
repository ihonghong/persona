package views

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// keylessPageView is a dashboard the way assistants draw one: no component has a key. The header and the markdown are
// not display fields; the stat grid, the two charts, the table and the detail page's progress bar are. The bar chart
// and the table have no words of their own; the others do.
const keylessPageView = `{"fallback":"Spending","sections":[
	{"items":[
		{"type":"header","title":"Spending","facts":[{"label":"Month","value":"May"}]},
		{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"},{"label":"Left","value":"$580"}]},
		{"type":"chart","kind":"bar","unit":"USD","series":[{"name":"Food","points":[{"label":"W1","value":120},{"label":"W2","value":90}]}]},
		{"type":"chart","kind":"line","title":"Daily","series":[{"name":"Total","points":[{"label":"Mon","value":30},{"label":"Tue","value":12}]}]}]},
	{"items":[
		{"type":"markdown","text":"Updated **Monday**"},
		{"type":"table","columns":[{"title":"Item"},{"title":"Cost"}],"rows":[["Rent","$300"]]}]}],
	"pages":{"budget":{"fallback":"Budget","sections":[{"items":[
		{"type":"progress","label":"Budget used","ratio":0.42}]}]}}}`

// titledPageView is a keyless dashboard whose every display field has words of its own.
const titledPageView = `{"fallback":"Spending","sections":[{"items":[
	{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"}]},
	{"type":"chart","kind":"line","title":"Daily","series":[{"name":"Total","points":[{"label":"Mon","value":30},{"label":"Tue","value":12}]}]},
	{"type":"table","caption":"Bills","columns":[{"title":"Item"}],"rows":[["Rent"]]}]}]}`

// keylessKinds are keylessPageView's display fields by type, in page order.
var keylessKinds = []string{"stat_grid", "chart", "chart", "table", "progress"}

// viewKeys are view's component keys in page order ("" for a component without one) with their types.
func viewKeys(t *testing.T, raw json.RawMessage) (keys, kinds []string) {
	t.Helper()
	_, items := pageViewItems(raw)
	if items == nil {
		t.Fatalf("not a view: %s", raw)
	}
	for _, item := range items {
		keys, kinds = append(keys, item.key()), append(kinds, item.kind())
	}
	return keys, kinds
}

// generated are view's hub-made keys in page order, with their types.
func generated(t *testing.T, raw json.RawMessage) ([]string, []string) {
	t.Helper()
	keys, kinds := viewKeys(t, raw)
	var outKeys, outKinds []string
	for i, key := range keys {
		if strings.HasPrefix(key, pageFieldKeyPrefix) {
			outKeys, outKinds = append(outKeys, key), append(outKinds, kinds[i])
		}
	}
	return outKeys, outKinds
}

// written is view stored by a write that replaces prior.
func written(view, prior json.RawMessage) json.RawMessage {
	stored, _ := keyNewPageView(view, prior)
	return stored
}

// stripKeys is view without its hub-made keys, as an assistant that forgot them sends it back.
func stripKeys(t *testing.T, view json.RawMessage) string {
	t.Helper()
	root, items := pageViewItems(view)
	for _, item := range items {
		if strings.HasPrefix(item.key(), pageFieldKeyPrefix) {
			delete(item.fields, "key")
		}
	}
	return string(PageJSON(root))
}

// withItem is view with fn applied to its first section's items.
func withItem(t *testing.T, view json.RawMessage, fn func([]any) []any) json.RawMessage {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(view, &root); err != nil {
		t.Fatal(err)
	}
	first := root["sections"].([]any)[0].(map[string]any)
	first["items"] = fn(first["items"].([]any))
	return PageJSON(root)
}

// TestPageKeysWritten: writing a page gives its display components without a key a hub-made key; the assistant can
// neither invent one nor move one to another type or a second component, and a component it sends back without its key
// keeps the key only when its type and words match exactly one component of the page it replaces.
func TestPageKeysWritten(t *testing.T) {
	stored := written(json.RawMessage(keylessPageView), nil)
	keys, kinds := generated(t, stored)
	if !slices.Equal(kinds, keylessKinds) {
		t.Fatalf("keyed %v %v", keys, kinds)
	}
	all, allKinds := viewKeys(t, stored)
	for i, kind := range allKinds {
		if (kind == "header" || kind == "markdown") && all[i] != "" {
			t.Fatalf("a %s got key %q", kind, all[i])
		}
	}
	if again := written(stored, stored); string(again) != string(stored) {
		t.Fatal("writing a keyed page again changed its keys")
	}
	stats, bar, daily, table := keys[0], keys[1], keys[2], keys[3]

	// A new page may not bring a hub-made key of its own.
	invented := strings.Replace(keylessPageView, `{"type":"table",`, `{"type":"table","key":"persona.field.mine",`, 1)
	if got, _ := viewKeys(t, written(json.RawMessage(invented), nil)); slices.Contains(got, "persona.field.mine") {
		t.Fatal("an invented hub-made key was kept")
	}
	// A key put on a component of another type is dropped there.
	moved := strings.Replace(string(stored), `"`+table+`"`, `"`+bar+`"`, 1)
	got, gotKinds := viewKeys(t, written(json.RawMessage(moved), stored))
	for i, key := range got {
		if key == table || key == bar && gotKinds[i] != "chart" {
			t.Fatalf("%s is on a %s after the move: %v", key, gotKinds[i], got)
		}
	}
	// A key used twice is dropped from every copy, even when the copy comes before the original.
	copied := withItem(t, stored, func(items []any) []any {
		return append([]any{maps.Clone(items[3].(map[string]any))}, items...)
	})
	if got, _ := viewKeys(t, written(copied, stored)); slices.Contains(got, daily) {
		t.Fatalf("a key used twice survived: %v", got)
	}
	// An own key is the assistant's and stays as it is.
	own := strings.Replace(keylessPageView, `{"type":"table",`, `{"type":"table","key":"top",`, 1)
	if got, _ := viewKeys(t, written(json.RawMessage(own), nil)); !slices.Contains(got, "top") {
		t.Fatalf("own key lost: %v", got)
	}

	// Sent back without keys: the stat grid ("Spent"), the daily chart and the progress bar keep theirs by type and
	// words; the bar chart and the table have no words and get new keys.
	back, fresh := keyNewPageView(json.RawMessage(stripKeys(t, stored)), stored)
	got, _ = viewKeys(t, back)
	for _, key := range []string{stats, daily, keys[4]} {
		if !slices.Contains(got, key) {
			t.Fatalf("%s not matched: %v", key, got)
		}
	}
	if slices.Contains(got, bar) || slices.Contains(got, table) || len(fresh) != 2 || fresh[stats] != "" {
		t.Fatalf("keys without words: %v, fresh %v", got, fresh)
	}
	// Two components with the same type and words are ambiguous: neither takes the key.
	twins := withItem(t, json.RawMessage(stripKeys(t, stored)), func(items []any) []any {
		return append(items, maps.Clone(items[3].(map[string]any)))
	})
	if got, _ := viewKeys(t, written(twins, stored)); slices.Contains(got, daily) {
		t.Fatalf("an ambiguous match took the key: %v", got)
	}
	// Other words are another component.
	renamed := strings.Replace(stripKeys(t, stored), `"title":"Daily"`, `"title":"Weekly"`, 1)
	if got, _ := viewKeys(t, written(json.RawMessage(renamed), stored)); slices.Contains(got, daily) {
		t.Fatalf("a renamed chart took the key: %v", got)
	}
}

// bigPageView is a page of n keyless texts of size characters each.
func bigPageView(n, size int) json.RawMessage {
	var items []string
	for i := range n {
		items = append(items, fmt.Sprintf(`{"type":"text","text":"%d %s"}`, i, strings.Repeat("x", size)))
	}
	return json.RawMessage(`{"fallback":"Big","sections":[{"items":[` + strings.Join(items, ",") + `]}]}`)
}

// TestPageKeysPastFloor: a page that its keys would take past the page floor gets none (and drops the hub-made keys it
// may not keep), and offers no Refresh now for them.
func TestPageKeysPastFloor(t *testing.T) {
	var view json.RawMessage
	for size := 150; size < 300; size += 2 {
		candidate := bigPageView(250, size)
		if _, err := wire.ParseStoredAgentPage(candidate); err != nil {
			break
		}
		if keyed := keyPageItems(candidate, candidate).keyed; keyed != nil {
			if _, err := wire.ParseStoredAgentPage(keyed); err != nil {
				view = candidate
				break
			}
		}
	}
	if view == nil {
		t.Fatal("no page just under the floor that its keys take past it")
	}
	if keyed, fresh := keyPageView(view, view); keyed != nil || fresh != nil {
		t.Fatalf("keyed past the floor: %d bytes, %d keys", len(keyed), len(fresh))
	}
	if pageHasKeylessFields(&db.AssistantPageRow{View: view}) {
		t.Fatal("Refresh now offered for keys the page cannot take")
	}
	if keyed, grant, err := FillPageKeys(view, json.RawMessage(`{"items":{},"reading":false}`)); keyed != nil || grant != nil || err != nil {
		t.Fatal("filled past the floor")
	}
	invented := json.RawMessage(strings.Replace(string(view), `{"type":"text",`, `{"type":"text","key":"persona.field.mine",`, 1))
	stored, fresh := keyNewPageView(invented, nil)
	if strings.Contains(string(stored), "persona.field.mine") || fresh != nil {
		t.Fatal("an invented key kept on a page past the floor")
	}
}

// TestPageKeysFill: the first fill of a page kept without keys keys its display fields and rewrites the empty grant Keep
// wrote to name exactly those fields; NULL and listed grants, and a page with a display field of its own key, are not
// widened; a second fill changes nothing.
func TestPageKeysFill(t *testing.T) {
	empty := json.RawMessage(`{"items":{},"reading":false}`)
	view, grant, err := FillPageKeys(json.RawMessage(keylessPageView), empty)
	if err != nil || view == nil || grant == nil {
		t.Fatalf("fill: %s %s %v", view, grant, err)
	}
	keys, _ := generated(t, view)
	var rewritten pageSlots
	if err := json.Unmarshal(grant, &rewritten); err != nil || rewritten.Reading || len(rewritten.Items) != len(keylessKinds) {
		t.Fatalf("rewritten grant %s", grant)
	}
	for _, key := range keys {
		if rewritten.Items[key] == "" {
			t.Fatalf("grant %s lacks %s", grant, key)
		}
	}
	page := &db.AssistantPageRow{View: view}
	if slots, err := EffectivePageSlots(page, grant); err != nil || !maps.Equal(slots.Items, rewritten.Items) {
		t.Fatalf("the rewritten grant: %+v, %v", slots, err)
	}
	if again, regrant, err := FillPageKeys(view, grant); again != nil || regrant != nil || err != nil {
		t.Fatalf("a second fill: %s %s %v", again, regrant, err)
	}

	for name, other := range map[string]json.RawMessage{"NULL": nil, "listed": json.RawMessage(`{"items":{"total":"metric"}}`), "reading": json.RawMessage(`{"reading":true}`)} {
		view, grant, err := FillPageKeys(json.RawMessage(keylessPageView), other)
		if err != nil || view == nil || grant != nil {
			t.Fatalf("%s grant: %s %s %v", name, view, grant, err)
		}
	}

	// A chart page kept before charts could refresh, its fields keyed by the assistant, keeps its empty grant, even
	// when one keyless text on it is keyed now.
	keyed := `{"fallback":"Spend","sections":[{"items":[
		{"type":"chart","key":"spend","kind":"bar","series":[{"name":"A","points":[{"label":"W1","value":1}]}]},
		{"type":"table","key":"top","columns":[{"title":"A"}],"rows":[["1"]]}]}]}`
	if view, grant, err := FillPageKeys(json.RawMessage(keyed), empty); view != nil || grant != nil || err != nil {
		t.Fatalf("keyed page: %s %s %v", view, grant, err)
	}
	withText := strings.Replace(keyed, `{"type":"table",`, `{"type":"text","text":"Note"},{"type":"table",`, 1)
	if view, grant, err := FillPageKeys(json.RawMessage(withText), empty); view == nil || grant != nil || err != nil {
		t.Fatalf("keyed page with a keyless text: %s %s %v", view, grant, err)
	}
	if _, err := EffectivePageSlots(&db.AssistantPageRow{View: json.RawMessage(keyed)}, empty); err == nil {
		t.Fatal("an empty grant reaches the keyed chart page")
	}

	// An empty grant on a page whose watch came after Keep names the keyed fields, not the readings.
	page = &db.AssistantPageRow{Watch: json.RawMessage(`{"display":"number","question":"Spent"}`)}
	page.View, grant, _ = FillPageKeys(json.RawMessage(keylessPageView), empty)
	slots, err := EffectivePageSlots(page, grant)
	if err != nil || slots.Reading || len(slots.Items) != len(keylessKinds) {
		t.Fatalf("watch page: %+v %v", slots, err)
	}
}

// TestPageFieldNames: the owner's menu names a field by its own words, else as the nth of its type, never by its key;
// two fields of a type with the same words are named by their place.
func TestPageFieldNames(t *testing.T) {
	view, _, _ := FillPageKeys(json.RawMessage(keylessPageView), nil)
	order, names := pageFieldNames(&db.AssistantPageRow{View: view})
	var titles []string
	for _, key := range order {
		titles = append(titles, names[key].title(i18n.En))
	}
	want := []string{"Allow only Spent (stats)", "Allow only chart 1", "Allow only Daily (chart)", "Allow only table 1", "Allow only Budget used (progress bar)"}
	if !slices.Equal(titles, want) {
		t.Fatalf("titles %q, want %q", titles, want)
	}
	if got := names[order[1]].title(i18n.ZhHans); got != "仅允许刷新第 1 个图表" { // i18n-ignore
		t.Fatalf("zh-Hans %q", got)
	}
	twins := strings.Replace(keylessPageView, `"kind":"bar","unit":"USD",`, `"kind":"bar","title":"Daily","unit":"USD",`, 1)
	view, _, _ = FillPageKeys(json.RawMessage(twins), nil)
	order, names = pageFieldNames(&db.AssistantPageRow{View: view})
	if a, b := names[order[1]].title(i18n.En), names[order[2]].title(i18n.En); a != "Allow only chart 1" || b != "Allow only chart 2" {
		t.Fatalf("same-named charts: %q %q", a, b)
	}
}

// keylessRoutinePage is view kept before drafts were given keys, bound to routine "routine", with the empty grant Keep
// wrote then.
func keylessRoutinePage(t *testing.T, database *db.DB, view string) *db.AssistantPageRow {
	t.Helper()
	ctx := context.Background()
	page := keptOverviewPage(t, database, "Spending", "main", view)
	if _, _, err := database.BindAssistantPageRoutine(ctx, page.ID, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, db.AssistantPageGrantRow{
		PageID: page.ID, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: "routine", GrantedBy: "owner",
		CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{},"reading":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := database.AssistantPage(ctx, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// pageGrant is the routine's grant on page id.
func pageGrant(t *testing.T, database *db.DB, id string) pageSlots {
	t.Helper()
	grants, err := database.AssistantPageGrants(context.Background(), id)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants %+v %v", grants, err)
	}
	var slots pageSlots
	if err := json.Unmarshal(grants[0].Slots, &slots); err != nil {
		t.Fatalf("grant %s: %v", grants[0].Slots, err)
	}
	return slots
}

// keylessFixture is a page kept without keys, its routine and the owner conversation that writes it.
type keylessFixture struct {
	t        *testing.T
	ctx      context.Context
	owner    *Component
	routine  *Component
	database *db.DB
	id       string
}

func newKeylessFixture(t *testing.T, view string) *keylessFixture {
	owner, host, database := pagesTestService(t)
	page := keylessRoutinePage(t, database, view)
	return &keylessFixture{t: t, ctx: t.Context(), owner: owner, routine: New(slotHost{host, page.ID}), database: database, id: page.ID}
}

func (f *keylessFixture) call(fields map[string]any) (string, error) {
	fields["id"] = f.id
	return f.routine.ToolPage(f.ctx, "server", "slot-run", PageJSON(fields))
}

func (f *keylessFixture) update(view string) error {
	caller := PageCaller{machine: "server", session: "main-1", main: true}
	_, err := f.owner.pageUpdate(f.ctx, f.database, caller, pageToolInput{ID: f.id, View: json.RawMessage(view)})
	return err
}

func (f *keylessFixture) stored() *db.AssistantPageRow {
	f.t.Helper()
	p, err := f.database.AssistantPage(f.ctx, f.id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// TestPageKeysLayoutChanges: once its fields have keys, a page's routine refreshes the components the owner allowed
// whatever the owning conversation does to the layout. Keys carried through an update follow their components; a
// component sent back without its key keeps it only by an unambiguous match of type and words; an update that would
// drop a granted key while a component of its type comes without one is refused with what to do; removing a
// component is not refused and ends only its own grant.
func TestPageKeysLayoutChanges(t *testing.T) {
	f := newKeylessFixture(t, keylessPageView)
	page := f.stored()

	// The routine's first get keys the page and names its fields in the grant, once.
	got, err := f.call(map[string]any{"action": "get"})
	if err != nil {
		t.Fatal(err)
	}
	filled := f.stored()
	keys, kinds := generated(t, filled.View)
	if !slices.Equal(kinds, keylessKinds) || filled.Version != page.Version {
		t.Fatalf("filled %v %v, version %d → %d", keys, kinds, page.Version, filled.Version)
	}
	for _, key := range keys {
		if !strings.Contains(got, `"`+key+`"`) {
			t.Fatalf("get lacks %s: %s", key, got)
		}
	}
	if grant := pageGrant(t, f.database, f.id); grant.Reading || len(grant.Items) != len(keys) {
		t.Fatalf("grant %+v", grant)
	}
	if _, err := f.call(map[string]any{"action": "get"}); err != nil || string(f.stored().View) != string(filled.View) {
		t.Fatalf("a second get changed the page: %v", err)
	}
	stats, bar, daily, table := keys[0], keys[1], keys[2], keys[3]

	// The owner's conversation inserts a component first and swaps the two charts, carrying their keys.
	if err := f.update(string(withItem(t, f.stored().View, func(items []any) []any {
		items[2], items[3] = items[3], items[2]
		return append([]any{map[string]any{"type": "metric", "label": "New", "value": "1"}}, items...)
	}))); err != nil {
		t.Fatal(err)
	}
	newKeys, _ := generated(t, f.stored().View)
	if len(newKeys) != len(keys)+1 || pageGrant(t, f.database, f.id).Items[newKeys[0]] != "" {
		t.Fatalf("keys after the insert %v, grant %+v", newKeys, pageGrant(t, f.database, f.id))
	}
	// The routine's patch by the daily chart's key reaches the daily chart, wherever it is now.
	if _, err := f.call(map[string]any{"action": "patch", "items": json.RawMessage(
		`[{"type":"chart","key":"` + daily + `","kind":"line","title":"Daily","series":[{"name":"Total","points":[{"label":"Mon","value":30},{"label":"Tue","value":12},{"label":"Wed","value":9}]}]}]`)}); err != nil {
		t.Fatal(err)
	}
	patched, err := wire.ParseStoredAgentPage(f.stored().View)
	if err != nil {
		t.Fatal(err)
	}
	if line := pageItem(patched, daily); line.Title != "Daily" || len(line.Series[0].Points) != 3 {
		t.Fatalf("the daily chart: %+v", line)
	}
	if other := pageItem(patched, bar); other.Kind != "bar" || len(other.Series[0].Points) != 2 {
		t.Fatalf("the other chart changed: %+v", other)
	}
	if _, err := f.call(map[string]any{"action": "patch", "items": json.RawMessage(
		`[{"type":"metric","key":"` + newKeys[0] + `","label":"New","value":"2"}]`)}); err == nil {
		t.Fatal("the routine patched a component the owner never allowed")
	}

	// The conversation forgets the keys: the bar chart and the table have no words to match by, so the update is
	// refused, says what to do, and the page stays.
	before := f.stored()
	err = f.update(stripKeys(t, before.View))
	if err == nil || !strings.Contains(err.Error(), "keys_lost") || !strings.Contains(err.Error(), "page get") {
		t.Fatalf("an update without keys: %v", err)
	}
	if after := f.stored(); after.Version != before.Version || string(after.View) != string(before.View) {
		t.Fatal("a refused update changed the page")
	}

	// The conversation deletes the table (no table comes without a key): allowed; the table's grant ends with it.
	var root map[string]any
	if err := json.Unmarshal(before.View, &root); err != nil {
		t.Fatal(err)
	}
	root["sections"] = root["sections"].([]any)[:1]
	if err := f.update(string(PageJSON(root))); err != nil {
		t.Fatalf("deleting the table: %v", err)
	}
	if _, err := f.call(map[string]any{"action": "patch", "items": json.RawMessage(
		`[{"type":"table","key":"` + table + `","columns":[{"title":"Item"}],"rows":[["Rent"]]}]`)}); err == nil {
		t.Fatal("the deleted table's key reached something")
	}

	// The conversation drops the bar chart too and sends the rest without keys: the stat grid, the daily chart and
	// the progress bar match by type and words and keep their keys, so the routine still refreshes them.
	withoutBar := withItem(t, f.stored().View, func(items []any) []any {
		return slices.DeleteFunc(items, func(item any) bool { return item.(map[string]any)["key"] == bar })
	})
	if err := f.update(stripKeys(t, withoutBar)); err != nil {
		t.Fatalf("an update matched by words: %v", err)
	}
	if got, _ := viewKeys(t, f.stored().View); !slices.Contains(got, stats) || !slices.Contains(got, daily) || slices.Contains(got, bar) {
		t.Fatalf("keys after the matched update: %v", got)
	}
	if _, err := f.call(map[string]any{"action": "patch", "items": json.RawMessage(
		`[{"type":"stat_grid","key":"` + stats + `","stats":[{"label":"Spent","value":"$610"},{"label":"Left","value":"$390"}]}]`)}); err != nil {
		t.Fatalf("the matched stat grid: %v", err)
	}

	// Two daily charts without keys are ambiguous: neither keeps the key, and the update is refused.
	twins := withItem(t, f.stored().View, func(items []any) []any {
		for _, item := range items {
			if item.(map[string]any)["key"] == daily {
				return append(items, maps.Clone(item.(map[string]any)))
			}
		}
		return items
	})
	if err := f.update(stripKeys(t, twins)); err == nil || !strings.Contains(err.Error(), "keys_lost") {
		t.Fatalf("two daily charts without keys: %v", err)
	}
}

// TestPageKeysMenu: on a page kept without keys, the owner's menu keys the page, names its fields by their words, and a
// single field chosen there is all the routine may then update.
func TestPageKeysMenu(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keylessRoutinePage(t, database, keylessPageView)
	id := page.ID
	service := New(slotHost{host, id})
	defer service.cancelPageRefresh(page.ID)

	v := mustPage(t, service, id, wire.UIRequest{}).View
	if b := pageItem(v, "persona.refresh"); b.Type != wire.ComponentButton {
		t.Fatalf("a keyless dashboard does not offer Refresh now: %+v", b)
	}
	menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
	var daily string
	var titles []string
	for _, button := range menu.Sections[0].Items {
		titles = append(titles, button.Title)
		if strings.Contains(button.Title, pageFieldKeyPrefix) {
			t.Fatalf("the menu shows a key: %q", button.Title)
		}
		if button.Title == "Allow only Daily (chart)" {
			daily = button.Action.ID
		}
	}
	if daily == "" || !slices.Contains(titles, "Allow only chart 1") {
		t.Fatalf("menu %q", titles)
	}
	mustPage(t, service, id, wire.UIRequest{Action: daily, State: menu.State})
	grant := pageGrant(t, database, id)
	if len(grant.Items) != 1 {
		t.Fatalf("grant %+v", grant)
	}
	var key string
	for k, kind := range grant.Items {
		key = k
		if kind != "chart" {
			t.Fatalf("grant %+v", grant)
		}
	}
	got, err := service.ToolPage(ctx, "server", "slot-run", PageJSON(map[string]any{"action": "get", "id": id}))
	if err != nil || !strings.Contains(got, key) || strings.Contains(got, "stat_grid") || strings.Contains(got, "Budget") {
		t.Fatalf("get after the menu: %s %v", got, err)
	}
}

// TestPageKeysUpdateBeforeFill: the owner conversation's get, and its update, of a page kept without keys key it
// first, so an update before the routine's first run keeps what the empty Keep grant meant.
func TestPageKeysUpdateBeforeFill(t *testing.T) {
	f := newKeylessFixture(t, titledPageView)
	caller := PageCaller{machine: "server", session: "main-1", main: true}
	got, err := f.owner.pageGet(f.ctx, f.database, caller, pageToolInput{ID: f.id})
	if err != nil || !strings.Contains(got, pageFieldKeyPrefix) {
		t.Fatalf("the conversation's get: %s %v", got, err)
	}
	keys, _ := generated(t, f.stored().View)
	// The update sends the page back without keys and with a new value: every field matches by its words.
	if err := f.update(strings.Replace(titledPageView, `"$420"`, `"$450"`, 1)); err != nil {
		t.Fatal(err)
	}
	if after, _ := generated(t, f.stored().View); !slices.Equal(after, keys) {
		t.Fatalf("keys %v → %v", keys, after)
	}
	grant := pageGrant(t, f.database, f.id)
	for _, key := range keys {
		if grant.Items[key] == "" {
			t.Fatalf("grant %+v lacks %s", grant, key)
		}
	}
	if _, err := f.call(map[string]any{"action": "get"}); err != nil {
		t.Fatalf("the routine after the update: %v", err)
	}

	// An update that is the first thing to reach the page (no get) keys it first too.
	g := newKeylessFixture(t, titledPageView)
	if err := g.update(strings.Replace(titledPageView, `"$420"`, `"$450"`, 1)); err != nil {
		t.Fatal(err)
	}
	if grant := pageGrant(t, g.database, g.id); len(grant.Items) != 3 {
		t.Fatalf("an update first: grant %+v", grant)
	}
	if _, err := g.call(map[string]any{"action": "get"}); err != nil {
		t.Fatalf("an update first, then the routine: %v", err)
	}
}

// createHost is the pages host with no routine to describe on a draft's preview and nobody to tell of its card.
type createHost struct{ *pagesHost }

func (createHost) PageRoutineRule(context.Context, string, i18n.Lang) string { return "" }

func (createHost) BroadcastFeedItem(context.Context, string, assistantwire.FeedItem) {}

func (createHost) ConversationEvent(context.Context, string, any) {}

// TestPageCreateKeysDisplayFields: a draft the assistant writes without component keys is stored with hub-made keys on
// its display fields; a hub-made key the assistant brings is not kept.
func TestPageCreateKeysDisplayFields(t *testing.T) {
	_, host, database := pagesTestService(t)
	owner := New(createHost{host})
	view := `{"fallback":"Spending","sections":[{"items":[
		{"type":"markdown","text":"Mostly shopping"},
		{"type":"stat_grid","stats":[{"label":"Spent","value":"$420"}]},
		{"type":"chart","key":"persona.field.mine","kind":"bar","series":[{"name":"Spent","points":[{"label":"Nov","value":1317}]}]}]}]}`
	caller := PageCaller{machine: "server", session: "main-1", main: true}
	out, err := owner.pageCreate(t.Context(), database, "server", caller, pageToolInput{Action: "create", Title: "Spending", View: json.RawMessage(view)})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.ID == "" {
		t.Fatalf("create: %s %v", out, err)
	}
	p, err := database.AssistantPage(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys, kinds := viewKeys(t, p.View)
	if keys[0] != "" || !strings.HasPrefix(keys[1], pageFieldKeyPrefix) || !strings.HasPrefix(keys[2], pageFieldKeyPrefix) ||
		keys[2] == "persona.field.mine" || keys[1] == keys[2] || kinds[2] != "chart" {
		t.Fatalf("stored keys %q", keys)
	}
}
