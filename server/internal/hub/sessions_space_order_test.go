package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// spaceOrderPage is a page as a client that asked with_space_order=1 reads it.
type spaceOrderPage struct {
	listTestPage
	Counts     *sessionlist.Counts `json:"counts"`
	SpaceOrder []spaceRef          `json:"space_order"`
}

func spaceOrderOf(refs []spaceRef) string {
	var out []string
	for _, r := range refs {
		out = append(out, r.MachineID+"/"+r.ID)
	}
	return strings.Join(out, " ")
}

// A page that asks with_space_order=1 gets the spaces of the computers it covers, every computer's merged by the
// keys their managers told (the hub compares the keys as bytes and ranks nothing itself); the page itself, and its
// counts with with_counts=1, are what they are without it. Without the key nothing is added; a malformed one is
// invalid_query, as with_counts's is; counts and catalog answers carry no order.
func TestRuntimePageWithSpaceOrder(t *testing.T) {
	h := newTestHub(t)
	ma, mb := newMachine(h, MachineConfig{ID: "ma"}), newMachine(h, MachineConfig{ID: "mb"})
	h.machines, h.byID["ma"], h.byID["mb"] = []*Machine{ma, mb}, ma, mb
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "ma",
		Sessions: []proto.Session{{MachineID: "ma", SessionID: "s1", SpaceID: "w1", State: proto.StateWorking}, {MachineID: "ma", SessionID: "s2", State: proto.StateIdle}},
		Spaces:   []assistantwire.FleetSpace{{Group: "w1", Key: "b"}, {Group: "", Key: "d"}}})
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "mb",
		Sessions: []proto.Session{{MachineID: "mb", SessionID: "b1", SpaceID: "x", State: proto.StateNeedsYou}, {MachineID: "mb", SessionID: "b2", SpaceID: "y", State: proto.StateIdle}},
		Spaces:   []assistantwire.FleetSpace{{Group: "y", Key: "c"}, {Group: "x", Key: "a"}}})
	read := func(query string) (int, []byte) {
		w := httptest.NewRecorder()
		h.listSessions(w, httptest.NewRequest("GET", "/api/v1/sessions?"+query, nil))
		return w.Code, w.Body.Bytes()
	}
	ordered := func(query string) spaceOrderPage {
		t.Helper()
		code, body := read(query)
		var p spaceOrderPage
		if err := json.Unmarshal(body, &p); code != 200 || err != nil {
			t.Fatalf("%s: %d %s %v", query, code, body, err)
		}
		if !strings.Contains(string(body), `"space_order":[`) {
			t.Fatalf("%s: no space_order array: %s", query, body)
		}
		return p
	}
	first := runtimePage(t, h, "summary=1&limit=50")
	for query, want := range map[string]string{
		"summary=1&limit=50&with_space_order=1":                                                 "mb/x ma/w1 mb/y ma/",
		"summary=1&limit=50&with_space_order=true&machine_id=ma":                                "ma/w1 ma/",
		"summary=1&limit=1&with_space_order=1&state=idle":                                       "mb/x ma/w1 mb/y ma/", // the order covers the computers, not the filter
		"summary=1&limit=50&with_space_order=1&since=" + neturl.QueryEscape(first.Revision):     "mb/x ma/w1 mb/y ma/",
		"summary=1&limit=50&with_space_order=1&with_counts=1&machine_id=mb":                     "mb/x mb/y",
		"summary=1&limit=50&with_space_order=1&machine_id=nowhere":                              "",
		"limit=50&with_space_order=1&machine_id=ma&session_id=s1":                               "ma/w1 ma/",
		"summary=1&limit=50&with_space_order=1&space=" + neturl.QueryEscape(`["ma","w1"]`):      "mb/x ma/w1 mb/y ma/",
		"summary=1&limit=50&with_space_order=1&roots=1&cross_machine_hierarchy=1&agents_only=1": "mb/x ma/w1 mb/y ma/",
		"summary=1&limit=50&with_space_order=1&cursor=" + neturl.QueryEscape(firstCursor(t, h)): "mb/x ma/w1 mb/y ma/",
	} {
		p := ordered(query)
		if got := spaceOrderOf(p.SpaceOrder); got != want {
			t.Errorf("%s: space_order %q, want %q", query, got, want)
		}
		// The page is the one without the key.
		plain := strings.Replace(strings.Replace(query, "&with_space_order=1", "", 1), "&with_space_order=true", "", 1)
		if strings.Contains(query, "cursor=") || strings.Contains(query, "session_id=") {
			continue // every read freezes a view of its own; a lookup answers one row
		}
		want := runtimePage(t, h, plain)
		got := p.listTestPage
		got.Cursor, want.Cursor = "", ""
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the page changed with with_space_order:\n got %+v\nwant %+v", query, got, want)
		}
		if strings.Contains(query, "with_counts=1") {
			code, body := read("counts=1&machine_id=mb")
			var c sessionlist.Counts
			if err := json.Unmarshal(body, &c); code != 200 || err != nil || p.Counts == nil || !reflect.DeepEqual(*p.Counts, c) {
				t.Errorf("%s: counts %+v, want %s", query, p.Counts, body)
			}
		}
	}
	for _, query := range []string{"summary=1&limit=50", "summary=1&limit=50&with_space_order=0", "summary=1&limit=50&with_space_order=false",
		"counts=1&with_space_order=1"} {
		if code, body := read(query); code != 200 || strings.Contains(string(body), "space_order") {
			t.Errorf("%s: %d %s", query, code, body)
		}
	}
	for _, query := range []string{"summary=1&limit=50&with_space_order=yes", "summary=1&limit=50&with_space_order=1&with_space_order=1",
		"summary=1&limit=50&with_space_order="} {
		if code, body := read(query); code != 400 || !strings.Contains(string(body), "invalid_query") {
			t.Errorf("%s: %d %s, want 400 invalid_query", query, code, body)
		}
	}
	// A computer's next list replaces its spaces; one without them (an older manager, nothing running) has none.
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "mb",
		Sessions: []proto.Session{{MachineID: "mb", SessionID: "b1", SpaceID: "x", State: proto.StateOffline}}})
	if got := spaceOrderOf(ordered("summary=1&limit=50&with_space_order=1").SpaceOrder); got != "ma/w1 ma/" {
		t.Errorf("after mb's list without spaces: %q", got)
	}
	// The scope's computers only: a manager's (by the roster's ownership), an extension token's own when they are not
	// every computer (limited).
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "mb", Sessions: []proto.Session{{MachineID: "mb", SessionID: "b1", SpaceID: "x"}},
		Spaces: []assistantwire.FleetSpace{{Group: "x", Key: "a"}}})
	h.devices.mu.Lock()
	h.devices.kept = map[string]string{"mb": "m-0b0b0b"}
	h.devices.mu.Unlock()
	for _, tc := range []struct {
		name    string
		opts    sessionlist.Options
		own     []string
		limited bool
		want    string
	}{
		{"everyone's", sessionlist.Options{}, nil, false, "mb/x ma/w1 ma/"},
		{"B's", sessionlist.Options{Manager: "m-0b0b0b"}, nil, false, "mb/x"},
		{"A's", sessionlist.Options{Manager: assistantwire.AssistantID}, nil, false, "ma/w1 ma/"},
		{"an extension's own", sessionlist.Options{}, []string{"mb"}, true, "mb/x"},
		{"an extension of every computer", sessionlist.Options{}, []string{"ma", "mb"}, false, "mb/x ma/w1 ma/"},
	} {
		if got := spaceOrderOf(h.spaceOrder(tc.opts, tc.own, tc.limited)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// A computer the hub no longer has is in no order.
	h.machines = []*Machine{ma}
	delete(h.byID, "mb")
	if got := spaceOrderOf(ordered("summary=1&limit=50&with_space_order=1").SpaceOrder); got != "ma/w1 ma/" {
		t.Errorf("a computer gone: %q", got)
	}
}

// A pin moves spaces with no row changing: the list's revision stays, so a list-mode app gets a sessions_list hint
// with space_order, once, which it reads the order again on. Spaces that change with their rows need none (the rows'
// own hint, of a new revision, has the order read again), and a list told again unchanged sends nothing.
func TestSpaceOrderHintWhenNoRowChanged(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "ma"})
	h.machines, h.byID["ma"] = []*Machine{m}, m
	rows := []proto.Session{{MachineID: "ma", SessionID: "s1", SpaceID: "w1", State: proto.StateNeedsYou},
		{MachineID: "ma", SessionID: "s2", SpaceID: "w2", State: proto.StateIdle}}
	tell := func(rows []proto.Session, spaces ...assistantwire.FleetSpace) {
		h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "ma", Sessions: rows, Spaces: spaces})
	}
	tell(rows, assistantwire.FleetSpace{Group: "w1", Key: "1"}, assistantwire.FleetSpace{Group: "w2", Key: "2"})
	h.sessionListIndex()
	c := &client{hub: h, listMode: true, delta: true, out: make(chan []byte, 8), role: roleFull}
	addTestClient(h, c)
	hints := func() []map[string]any {
		var out []map[string]any
		for len(c.out) > 0 {
			var v map[string]any
			if err := json.Unmarshal(<-c.out, &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	revision := h.listRevision()
	// s1 pinned: the manager tells the same rows with w2 first.
	tell(slices.Clone(rows), assistantwire.FleetSpace{Group: "w2", Key: "2"})
	got := hints()
	if len(got) != 1 || got[0]["type"] != "sessions_list" || got[0]["space_order"] != true || got[0]["revision"] != revision {
		t.Fatalf("pin hints: %v", got)
	}
	tell(slices.Clone(rows), assistantwire.FleetSpace{Group: "w2", Key: "2"})
	if got := hints(); len(got) != 0 {
		t.Fatalf("an unchanged list: %v", got)
	}
	// A row changes and the order with it: the rows' hint alone, of a new revision.
	changed := slices.Clone(rows)
	changed[1].State = proto.StateUnread
	tell(changed, assistantwire.FleetSpace{Group: "w2", Key: "1"})
	got = hints()
	if len(got) != 1 || got[0]["space_order"] != nil || got[0]["revision"] == revision {
		t.Fatalf("row change hints: %v", got)
	}
}

// firstCursor is the cursor of a one-row first page of h's list.
func firstCursor(t *testing.T, h *Hub) string {
	t.Helper()
	p := runtimePage(t, h, "summary=1&limit=1")
	if p.Cursor == "" {
		t.Fatalf("one-row page without a cursor: %+v", p)
	}
	return p.Cursor
}

// The order follows how the list is scoped: manager=<id> names only its computers' spaces, and an extension's token
// gets its own manager's computers' only. sessions_space_order is listed only while every manager that carries Agents
// names it, as sessions_side_fold is.
func TestSpaceOrderOfManagers(t *testing.T) {
	h, url, a, b := reachHub(t) // A (assistant) has ma, B (m-0b0b0b) has mb
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "ma", Sessions: []proto.Session{{MachineID: "ma", SessionID: "s3", Title: "A-SESSION"}},
		Spaces: []assistantwire.FleetSpace{{Group: "a1", Key: "2"}}})
	h.takeFleetSessions(assistantwire.FleetSessions{MachineID: "mb", Sessions: []proto.Session{{MachineID: "mb", SessionID: "b1", Title: "B-SESSION"}},
		Spaces: []assistantwire.FleetSpace{{Group: "b1", Key: "1"}, {Group: "b2", Key: "3"}}})
	get := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", url+path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out json.RawMessage
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, string(out)
	}
	order := func(code int, out string) string {
		t.Helper()
		var p spaceOrderPage
		if err := json.Unmarshal([]byte(out), &p); code != 200 || err != nil {
			t.Fatalf("%d %s %v", code, out, err)
		}
		return spaceOrderOf(p.SpaceOrder)
	}
	for query, want := range map[string]string{
		"summary=1&limit=10&with_space_order=1":                                "mb/b1 ma/a1 mb/b2",
		"summary=1&limit=10&with_space_order=1&manager=assistant":              "ma/a1",
		"summary=1&limit=10&with_space_order=1&manager=m-0b0b0b":               "mb/b1 mb/b2",
		"summary=1&limit=10&with_space_order=1&manager=m-0b0b0b&machine_id=ma": "",
	} {
		if got := order(get("/api/v1/sessions?" + query)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	if got := order(extDo(t, url, "GET", "/api/v1/sessions?summary=1&limit=10&with_space_order=1", "", nil)); got != "mb/b1 mb/b2" {
		t.Errorf("B's extension: %q", got)
	}

	hello := func(m *guardManager, order bool) {
		t.Helper()
		caps := []string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilityAgentSessionArchives}
		if order {
			caps = append(caps, assistantwire.CapabilitySessionsSpaceOrder)
		}
		if err := m.call(t, busHello, map[string]any{"id": m.id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
	}
	hello(a, true)
	hello(b, false)
	if slices.Contains(h.features(), featureSessionsSpaceOrder) {
		t.Fatal("mixed manager versions must hide the feature")
	}
	hello(b, true)
	if !slices.Contains(h.features(), featureSessionsSpaceOrder) {
		t.Fatalf("every manager orders its spaces: %v", h.features())
	}
	if err := h.busConnOf(b.id).ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "manager offline", func() bool { return h.busConnOf(b.id) == nil })
	if slices.Contains(h.features(), featureSessionsSpaceOrder) {
		t.Fatal("an offline manager must hide the feature")
	}
}
