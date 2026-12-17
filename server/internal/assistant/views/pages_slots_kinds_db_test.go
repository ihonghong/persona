package views

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// chartPageView is a dashboard that shows its data as charts: every refreshable kind, a button that is not, and a graph
// on a detail page.
const chartPageView = `{"fallback":"Cloud spend","sections":[
	{"key":"summary","items":[
		{"type":"metric","key":"total","label":"Spend this month","value":"$980","detail":"Checked Monday","spark":{"values":[700,820,980]}},
		{"type":"progress","key":"budget","label":"Budget used","ratio":0.49,"detail":"$980 of $2,000"},
		{"type":"stat_grid","key":"stats","stats":[{"label":"Services","value":"7"},{"label":"Alerts","value":"0"}]},
		{"type":"button","key":"why","title":"Why so high?","action":{"id":"why","reply":"Why so high?"}}]},
	{"key":"charts","items":[
		{"type":"chart","key":"spend","kind":"bar","unit":"USD","series":[{"name":"Compute","points":[{"label":"W1","value":200},{"label":"W2","value":260}]}]},
		{"type":"table","key":"top","columns":[{"title":"Service"},{"title":"Cost","align":"end"}],"rows":[["Compute","$460"]]}]}],
	"pages":{"flow":{"fallback":"Pipeline","sections":[{"key":"flow","items":[
		{"type":"graph","key":"flow","nodes":[{"id":"ingest","title":"Ingest"},{"id":"bill","title":"Bill"}],"edges":[{"from":"ingest","to":"bill"}]}]}]}}}`

// chartRefresh is the bound routine's refresh of chartPageView: new data in every slot, the same keys and types.
const chartRefresh = `[
	{"type":"metric","key":"total","label":"Spend this month","value":"$1,240","detail":"Up 27% on last check","tone":"caution","spark":{"values":[700,820,980,1240],"fill":true}},
	{"type":"progress","key":"budget","label":"Budget used","ratio":0.62,"detail":"$1,240 of $2,000","tone":"caution"},
	{"type":"stat_grid","key":"stats","stats":[{"label":"Services","value":"8","spark":{"values":[7,7,8]}},{"label":"Alerts","value":"1","tone":"caution"}]},
	{"type":"chart","key":"spend","kind":"bar","unit":"USD","series":[
		{"name":"Compute","points":[{"label":"W1","value":200},{"label":"W2","value":260},{"label":"W3","value":410}]},
		{"name":"Storage","points":[{"label":"W1","value":40},{"label":"W2","value":45},{"label":"W3","value":52}]}]},
	{"type":"table","key":"top","columns":[{"title":"Service"},{"title":"Cost","align":"end"}],"rows":[["Compute","$870"],["Storage","$137"],["Network",""]]},
	{"type":"graph","key":"flow","nodes":[{"id":"ingest","title":"Ingest","tone":"positive","progress":1},{"id":"bill","title":"Bill","subtitle":"Running","progress":0.4}],"edges":[{"from":"ingest","to":"bill"}]}]`

func TestPageSlotChartRefresh(t *testing.T) {
	_, host, database := pagesTestService(t)
	ctx := t.Context()
	page := keptOverviewPage(t, database, "Cloud spend", "main", chartPageView)
	id := page.ID
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	service := New(slotHost{host, id})
	web := &wire.UIContext{UIVersion: 10, Platform: "web"}
	mustPage(t, service, id, wire.UIRequest{Action: "persona.overview", Values: map[string]string{"overview": "true"}, Context: web})

	// The owner's menu names each field by its own words, or as the nth of its type, never by its key, and offers them all.
	menu := mustPage(t, service, id, wire.UIRequest{Action: "persona.slots"}).View
	var titles []string
	var all string
	for _, button := range menu.Sections[0].Items {
		titles = append(titles, button.Title)
		if strings.Contains(button.Title, "Allow all") {
			all = button.Action.ID
		}
	}
	for _, want := range []string{"Spend this month (number)", "Budget used (progress bar)", "Services (stats)", "Allow only chart 1", "Allow only table 1", "Allow only diagram 1"} {
		if !strings.Contains(strings.Join(titles, "\n"), want) {
			t.Fatalf("menu %q lacks %q", titles, want)
		}
	}
	if strings.Contains(strings.Join(titles, "\n"), "Why") || all == "" {
		t.Fatalf("menu %q", titles)
	}
	mustPage(t, service, id, wire.UIRequest{Action: all, State: menu.State})

	call := func(fields map[string]any) (string, error) {
		return service.ToolPage(ctx, "server", "slot-run", PageJSON(fields))
	}
	got, err := call(map[string]any{"action": "get", "id": id})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"spend"`, `"flow"`, `"budget"`, `"rows"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("get lacks %s: %s", want, got)
		}
	}
	if strings.Contains(got, `"why"`) {
		t.Fatalf("get shows a button: %s", got)
	}

	before := mustPage(t, service, id, wire.UIRequest{Context: web}).View
	gid := OverviewCardID(id)
	cardBefore := mustPage(t, service, gid, wire.UIRequest{Context: web}).View
	if _, err := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(chartRefresh)}); err != nil {
		t.Fatal(err)
	}
	after := mustPage(t, service, id, wire.UIRequest{Context: web}).View
	cardAfter := mustPage(t, service, gid, wire.UIRequest{Context: web}).View
	logJSON := func(name string, v any) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		t.Logf("%s:\n%s", name, raw)
	}
	logJSON("page before", before)
	logJSON("page after", after)
	logJSON("overview card before", cardBefore)
	logJSON("overview card after", cardAfter)

	if spend := pageItem(after, "spend"); len(spend.Series) != 2 || len(spend.Series[0].Points) != 3 || spend.Series[0].Points[2].Value != 410 {
		t.Fatalf("chart not refreshed: %+v", spend)
	}
	if budget := pageItem(after, "budget"); budget.Ratio == nil || *budget.Ratio != 0.62 || budget.Tone != wire.ToneCaution {
		t.Fatalf("progress not refreshed: %+v", budget)
	}
	if top := pageItem(after, "top"); len(top.Rows) != 3 || top.Rows[0][1] != "$870" || top.Rows[2][1] != "" {
		t.Fatalf("table not refreshed: %+v", top)
	}
	if stats := pageItem(after, "stats"); len(stats.Stats) != 2 || stats.Stats[0].Value != "8" || stats.Stats[0].Spark == nil {
		t.Fatalf("stat grid not refreshed: %+v", stats)
	}
	if total := pageItem(after, "total"); total.Value != "$1,240" || total.Detail != "Up 27% on last check" || total.Spark == nil || len(total.Spark.Values) != 4 {
		t.Fatalf("metric not refreshed: %+v", total)
	}
	if why := pageItem(after, "why"); why.Action == nil || why.Action.ID != "why" {
		t.Fatalf("button changed: %+v", why)
	}
	stored, err := database.AssistantPage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := wire.ParseStoredAgentPage(stored.View)
	if err != nil {
		t.Fatal(err)
	}
	flowPage := detail.Pages["flow"]
	if flow := pageItem(&flowPage, "flow"); len(flow.Nodes) != 2 || flow.Nodes[1].Subtitle != "Running" {
		t.Fatalf("graph not refreshed: %+v", flow)
	}
	// The Overview card draws the refreshed root, read-only, at UI version 10.
	if spend := overviewItem(cardAfter, "spend"); len(spend.Series) != 2 || spend.Series[0].Points[2].Value != 410 {
		t.Fatalf("Overview chart not refreshed: %+v", cardAfter)
	}
	if budget := overviewItem(cardAfter, "budget"); budget.Ratio == nil || *budget.Ratio != 0.62 {
		t.Fatalf("Overview progress not refreshed: %+v", cardAfter)
	}
	if top := overviewItem(cardAfter, "top"); len(top.Rows) != 3 {
		t.Fatalf("Overview table not refreshed: %+v", cardAfter)
	}
	if why := overviewItem(cardAfter, "why"); why.Type != "" {
		t.Fatalf("Overview card has a button: %+v", why)
	}

	// Refused writes leave the page as it is.
	deny := func(name string, items string) error {
		t.Helper()
		_, refused := call(map[string]any{"action": "patch", "id": id, "items": json.RawMessage(items)})
		if refused == nil {
			t.Fatalf("%s: allowed", name)
		}
		current, err := database.AssistantPage(ctx, id)
		if err != nil || current.Version != stored.Version || string(current.View) != string(stored.View) {
			t.Fatalf("%s: page changed on refusal (%v)", name, err)
		}
		return refused
	}
	deny("danger series", `[{"type":"chart","key":"spend","kind":"bar","series":[{"name":"Compute","tone":"danger","points":[{"label":"W1","value":1}]}]}]`)
	deny("link in a cell", `[{"type":"table","key":"top","columns":[{"title":"Service"}],"rows":[["see https://example.com"]]}]`)
	deny("red node", `[{"type":"graph","key":"flow","nodes":[{"id":"ingest","title":"Ingest","color":"red"},{"id":"bill","title":"Bill"}],"edges":[{"from":"ingest","to":"bill"}]}]`)
	deny("node action", `[{"type":"graph","key":"flow","nodes":[{"id":"a","title":"A","action":{"id":"a","open":"https://example.com"}}]}]`)
	deny("chart for a table", `[{"type":"chart","key":"top","kind":"bar","series":[{"points":[{"label":"W1","value":1}]}]}]`)
	deny("button key", `[{"type":"text","key":"why","text":"Why?"}]`)
	// A table within the slot shape and the arguments' size, but past the page floor's 64 KB.
	cell := strings.Repeat("x", 90)
	var rows []string
	for range 100 {
		rows = append(rows, `["`+strings.Repeat(cell+`","`, 7)+cell+`"]`)
	}
	columns := strings.Repeat(`{"title":"C"},`, 7) + `{"title":"C"}`
	big := fmt.Sprintf(`[{"type":"table","key":"top","columns":[%s],"rows":[%s]}]`, columns, strings.Join(rows, ","))
	if len(big) >= 262144 {
		t.Fatalf("the oversized table is past the arguments' own limit (%d bytes)", len(big))
	}
	if err := deny("past the page floor", big); !strings.Contains(err.Error(), "page floor") {
		t.Fatalf("refused for another reason: %v", err)
	}
}
