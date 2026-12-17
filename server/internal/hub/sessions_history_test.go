package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// historyNode is a machine of h whose node answers over real rpc lines with answer; asked records the methods.
func historyNode(t *testing.T, h *Hub, id string, answer func(method string, params json.RawMessage) (any, error)) (*Machine, func() []string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hp, np := rpc.New("h", h2nW), rpc.New("n", n2hW)
	m := newMachine(h, MachineConfig{ID: id, Name: id, Kind: "local"})
	m.peer = hp
	var mu sync.Mutex
	var asked []string
	np.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		mu.Lock()
		asked = append(asked, method)
		mu.Unlock()
		return answer(method, params)
	}
	done := make(chan struct{}, 2)
	go func() { defer func() { done <- struct{}{} }(); _ = hp.Serve(ctx, n2hR) }()
	go func() { defer func() { done <- struct{}{} }(); _ = np.Serve(ctx, h2nR) }()
	t.Cleanup(func() {
		cancel()
		for _, c := range []io.Closer{h2nR, h2nW, n2hR, n2hW} {
			_ = c.Close()
		}
		for range 2 {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("rpc cleanup timed out")
			}
		}
	})
	h.fleet.mu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleet.mu.Unlock()
	return m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// historyRows reads sessions as a node's history rows from source, through the JSON a node sends: each session's own
// JSON plus history_source.
func historyRows(t *testing.T, source string, sessions ...proto.Session) []historywire.Row {
	t.Helper()
	raw := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err := json.Unmarshal(b, &row); err != nil {
			t.Fatal(err)
		}
		row["history_source"] = source
		raw = append(raw, row)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []historywire.Row
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func sortHistoryRows(rows []historywire.Row) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].At().UnixMilli(), rows[j].At().UnixMilli()
		if a != b {
			return a > b
		}
		return rows[i].NodeKey() < rows[j].NodeKey()
	})
}

// nodeHistory answers sessions.history from rows as a node does (window and order by the row's time, an offset cursor).
func nodeHistory(rows []historywire.Row) func(string, json.RawMessage) (any, error) {
	sortHistoryRows(rows)
	return func(method string, params json.RawMessage) (any, error) {
		if method != "sessions.history" {
			return nil, fmt.Errorf("unknown method %s", method)
		}
		var p struct {
			Since, Until, Cursor string
			Limit                int
		}
		_ = json.Unmarshal(params, &p)
		since, _ := time.Parse(time.RFC3339Nano, p.Since)
		until, _ := time.Parse(time.RFC3339Nano, p.Until)
		var in []historywire.Row
		for _, r := range rows {
			if t := r.At().UnixMilli(); t >= since.UnixMilli() && t < until.UnixMilli() {
				in = append(in, r)
			}
		}
		from, _ := strconv.Atoi(p.Cursor)
		to := min(len(in), from+p.Limit)
		ans := historywire.Answer{Rows: in[from:to], Complete: true, Sources: []historywire.SourceState{
			{Source: historywire.SourceClaude, Honored: true, Complete: true},
			{Source: historywire.SourceRuntime, Runtime: "toy", Reason: historywire.ReasonUnsupported},
		}}
		if to < len(in) {
			ans.NextCursor = strconv.Itoa(to)
		}
		return ans, nil
	}
}

func historyGet(t *testing.T, srv *httptest.Server, token, path string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// The hub merges every machine's history pages newest first until each row came once, stamps the machine on each,
// keeps history fields and reports unserved sources. Namespaced offline ids stay opaque; unread rows never enter live.
func TestSessionsHistoryMergesMachinesPageByPage(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC().Add(-time.Minute) // the newest row before the window's end (until: now)
	rowsOf := func(prefix string, n int, every time.Duration) []historywire.Row {
		var out []historywire.Row
		for i := 0; i < n; i++ {
			r := historywire.Row{Session: proto.Session{SessionID: fmt.Sprintf("%s.ext.ses_retired_%03d", prefix, i), Status: proto.StatusOffline, State: proto.StateUnread,
				UpdatedAt: now.Add(-time.Duration(i) * every)}, Source: historywire.SourceClaude}
			if i%10 == 0 { // archived just now, last active where it was
				r.ActiveAt, r.Session.UpdatedAt, r.Session.Archived = r.Session.UpdatedAt, now.Add(-time.Second), true
			}
			out = append(out, r)
		}
		return out
	}
	_, askedA := historyNode(t, h, "ma", nodeHistory(rowsOf("a", 300, 5*time.Hour)))
	_, askedB := historyNode(t, h, "mb", nodeHistory(rowsOf("b", 100, 13*time.Hour)))
	historyNode(t, h, "mc", func(method string, _ json.RawMessage) (any, error) {
		return nil, fmt.Errorf("unknown method %s", method)
	})
	off := newMachine(h, MachineConfig{ID: "md", Name: "md", Kind: "local"}) // no node connected
	h.machines, h.byID["md"] = append(h.machines, off), off
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)

	since := now.Add(-90 * 24 * time.Hour).Format(time.RFC3339Nano)
	var got []historywire.Row
	cursor, pages := "", 0
	for {
		path := "/api/v1/sessions?include_inactive=1&limit=150&since=" + since
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		code, body := historyGet(t, srv, h.cfg.Token, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		var resp historyResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		pages++
		got = append(got, resp.Sessions...)
		if pages == 1 {
			reasons := map[string]string{}
			for _, s := range resp.History.Sources {
				if !s.Honored {
					reasons[s.Machine+"/"+s.Runtime] = s.Reason
				}
			}
			want := map[string]string{"ma/toy": "unsupported", "mb/toy": "unsupported", "mc/": "node_unsupported", "md/": "offline"}
			if fmt.Sprint(reasons) != fmt.Sprint(want) {
				t.Errorf("sources not honored: %v, want %v", reasons, want)
			}
			if resp.History.Complete || resp.History.Since == "" {
				t.Errorf("history meta: %+v", resp.History)
			}
		}
		if resp.History.NextCursor == "" {
			break
		}
		cursor = resp.History.NextCursor
		if pages > 20 {
			t.Fatal("no last page")
		}
	}
	// 300 every 5 hours is 62 days; 100 every 13 hours 54: all in 90 days.
	if pages != 3 || len(got) != 400 {
		t.Fatalf("%d pages, %d rows; want 3 pages of 400", pages, len(got))
	}
	seen := map[string]bool{}
	for i, r := range got {
		key := r.Session.MachineID + "/" + r.Session.SessionID
		if seen[key] {
			t.Fatalf("%s twice", key)
		}
		seen[key] = true
		if want := "m" + r.Session.SessionID[:1]; r.Session.MachineID != want {
			t.Fatalf("%s stamped %q", r.Session.SessionID, r.Session.MachineID)
		}
		if i > 0 && r.At().After(got[i-1].At()) {
			t.Fatalf("row %d (%s) is newer than the one before: newest first by active_at", i, key)
		}
		if strings.HasSuffix(r.Session.SessionID, "0") != (r.Session.Archived && !r.ActiveAt.IsZero()) {
			t.Fatalf("%s: archived %v active_at %v; every tenth is archived with its active_at kept", key, r.Session.Archived, r.ActiveAt)
		}
	}
	for _, asked := range [][]string{askedA(), askedB()} {
		for _, m := range asked {
			if m != "sessions.history" || runtimePage(t, h, "summary=1&limit=50").Total != 0 {
				t.Fatalf("history caused node method %s or unread rows entered the live list", m)
			}
		}
	}
}

// Without include_inactive the list is as it was (the nodes are not asked); a malformed history request is refused.
func TestSessionsWithoutIncludeInactiveAreUnchanged(t *testing.T) {
	h := newTestHub(t)
	m, asked := historyNode(t, h, "ma", nodeHistory(nil))
	m.mu.Lock()
	m.sessions = []proto.Session{{MachineID: "ma", SessionID: "live-1", Status: proto.StatusWorking}}
	m.mu.Unlock()
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	for _, path := range []string{"/api/v1/sessions", "/api/v1/sessions?include_inactive=0", "/api/v1/sessions?machine_id=ma"} {
		code, body := historyGet(t, srv, h.cfg.Token, path)
		if code != http.StatusOK || strings.Contains(string(body), `"history"`) || !strings.Contains(string(body), `"sessions"`) {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
	for _, path := range []string{"/api/v1/sessions?include_inactive=1", "/api/v1/sessions?include_inactive=yes&since=2026-01-01T00:00:00Z",
		"/api/v1/sessions?include_inactive=1&since=yesterday", "/api/v1/sessions?include_inactive=1&since=2026-01-01T00:00:00Z&limit=0",
		"/api/v1/sessions?include_inactive=1&since=2026-01-01T00:00:00Z&cursor=%25%25"} {
		if code, body := historyGet(t, srv, h.cfg.Token, path); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if got := asked(); len(got) != 0 {
		t.Fatalf("the node was asked %v", got)
	}
}

// blockedNode answers sessions.history as a node does when its newest rows are left out (a blocked folder): it pages
// past them with its own key cursor, sending only the visible ones.
func blockedNode(rows []historywire.Row, hidden func(historywire.Row) bool) func(string, json.RawMessage) (any, error) {
	sortHistoryRows(rows)
	return func(_ string, params json.RawMessage) (any, error) {
		var p struct {
			Since, Until, Cursor string
			Limit                int
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		q, err := historywire.Parse(p.Since, p.Until, p.Cursor, p.Limit, time.Time{})
		if err != nil {
			return nil, err
		}
		ans := historywire.Answer{Rows: []historywire.Row{}, Complete: true}
		read := 0
		for _, r := range rows {
			k := historywire.Cursor{T: r.At().UnixMilli(), K: r.NodeKey()}
			if !q.In(r.At()) || q.After != nil && (k.T > q.After.T || k.T == q.After.T && k.K <= q.After.K) {
				continue
			}
			if read == q.Limit {
				return ans, nil
			}
			read++
			if !hidden(r) {
				ans.Rows = append(ans.Rows, r)
			}
			if read == q.Limit {
				ans.NextCursor = historywire.EncodeCursor(k)
			}
		}
		ans.NextCursor = ""
		return ans, nil
	}
}

// A machine whose node leaves out more of its newest rows than the hub reads for a page still has its older visible
// rows listed, before another machine's older ones and without ending the pages early (#10053).
func TestSessionsHistoryPagesPastAMachinesRowsLeftOut(t *testing.T) {
	h := newTestHub(t)
	now := time.Now().UTC()
	row := func(id string, at time.Time) historywire.Row {
		return historywire.Row{Session: proto.Session{SessionID: id, Status: proto.StatusOffline, UpdatedAt: at}, Source: historywire.SourceRuntime, Runtime: "dsh"}
	}
	var rows []historywire.Row
	at := now.Add(-time.Minute)
	for i := 0; i < 1100; i++ {
		rows = append(rows, row(fmt.Sprintf("auto%04d", i), at))
		at = at.Add(-10 * time.Second)
	}
	rows = append(rows, row("a0", at.Add(-time.Minute)), row("a1", at.Add(-2*time.Minute)))
	historyNode(t, h, "ma", blockedNode(rows, func(r historywire.Row) bool { return strings.HasPrefix(r.Session.SessionID, "auto") }))
	historyNode(t, h, "mb", nodeHistory([]historywire.Row{row("b0", now.Add(-20*time.Hour)), row("b1", now.Add(-21*time.Hour))}))
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)

	var ids []string
	cursor := ""
	for page := 0; ; page++ {
		if page > 40 {
			t.Fatalf("no last page; so far %v", ids)
		}
		path := "/api/v1/sessions?include_inactive=1&limit=1&since=" + now.Add(-48*time.Hour).Format(time.RFC3339Nano)
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		code, body := historyGet(t, srv, h.cfg.Token, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		var resp historyResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		for _, r := range resp.Sessions {
			ids = append(ids, r.Session.SessionID)
		}
		if cursor = resp.History.NextCursor; cursor == "" {
			break
		}
	}
	if strings.Join(ids, ",") != "a0,a1,b0,b1" {
		t.Fatalf("rows %v; want a0,a1,b0,b1", ids)
	}
}

// nodeHistoryAnswer is a node's sessions.history answer as the node sends it, built as JSON: each session is a Claude
// row (its own JSON plus history_source), then the cursor, whether the node read everything, and its sources' states.
func nodeHistoryAnswer(t *testing.T, sessions []proto.Session, next string, complete bool, sources ...map[string]any) json.RawMessage {
	t.Helper()
	rows := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err := json.Unmarshal(b, &row); err != nil {
			t.Fatal(err)
		}
		row["history_source"] = historywire.SourceClaude
		rows = append(rows, row)
	}
	out, err := json.Marshal(map[string]any{"rows": rows, "next_cursor": next, "complete": complete, "sources": sources})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// historySource is one source's state in a node's answer.
func historySource(source, runtime string, honored, complete bool, reason string) map[string]any {
	return map[string]any{"source": source, "runtime": runtime, "honored": honored, "complete": complete, "reason": reason}
}

func TestSessionsHistoryMergesLaterPageSourceFailures(t *testing.T) {
	t.Run("later page degraded source updates sources and marks history incomplete", func(t *testing.T) {
		h := newTestHub(t)
		now := time.Now().UTC().Add(-time.Minute)
		// Page 1 has only a deleted row so Collect fetches page 2.
		page1 := nodeHistoryAnswer(t, []proto.Session{{
			SessionID: "del-1",
			Status:    proto.StatusOffline,
			UpdatedAt: now,
			Hierarchy: &proto.SessionHierarchy{Deleted: true},
		}}, "page-2", true,
			historySource(historywire.SourceClaude, "", true, true, ""),
			historySource(historywire.SourceRuntime, "r1", true, true, ""))
		page2 := nodeHistoryAnswer(t, []proto.Session{{SessionID: "vis-1", Status: proto.StatusOffline, UpdatedAt: now.Add(-time.Minute)}}, "", false,
			historySource(historywire.SourceClaude, "", true, true, ""),
			historySource(historywire.SourceRuntime, "r1", false, false, historywire.ReasonFailed))
		historyNode(t, h, "ma", func(method string, params json.RawMessage) (any, error) {
			if method != "sessions.history" {
				return nil, fmt.Errorf("unknown method %s", method)
			}
			var p struct{ Cursor string }
			_ = json.Unmarshal(params, &p)
			if p.Cursor == "" {
				return page1, nil
			}
			return page2, nil
		})
		srv := httptest.NewServer(h.routes())
		t.Cleanup(srv.Close)

		path := "/api/v1/sessions?include_inactive=1&limit=10&since=" + now.Add(-time.Hour).Format(time.RFC3339Nano)
		code, body := historyGet(t, srv, h.cfg.Token, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		var resp historyResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Sessions) != 1 || resp.Sessions[0].Session.SessionID != "vis-1" {
			t.Fatalf("sessions = %+v, want [vis-1]", resp.Sessions)
		}
		if resp.History.Complete {
			t.Fatalf("history.complete = true, want false after page 2 runtime source failed (sources=%+v)", resp.History.Sources)
		}
		var foundRuntime *historywire.SourceState
		for i := range resp.History.Sources {
			s := &resp.History.Sources[i]
			if s.Source == historywire.SourceRuntime && s.Runtime == "r1" {
				foundRuntime = s
			}
		}
		if foundRuntime == nil || foundRuntime.Honored || foundRuntime.Complete || foundRuntime.Reason != historywire.ReasonFailed {
			t.Fatalf("runtime r1 source state = %+v, want honored=false complete=false reason=%q", foundRuntime, historywire.ReasonFailed)
		}
	})

	t.Run("later page top-level Complete=false marks history incomplete", func(t *testing.T) {
		h := newTestHub(t)
		now := time.Now().UTC().Add(-time.Minute)
		page1 := nodeHistoryAnswer(t, []proto.Session{{
			SessionID: "del-2",
			Status:    proto.StatusOffline,
			UpdatedAt: now,
			Hierarchy: &proto.SessionHierarchy{Deleted: true},
		}}, "page-2", true, historySource(historywire.SourceClaude, "", true, true, ""))
		page2 := nodeHistoryAnswer(t, []proto.Session{{SessionID: "vis-2", Status: proto.StatusOffline, UpdatedAt: now.Add(-time.Minute)}}, "", false,
			historySource(historywire.SourceClaude, "", true, true, ""))
		historyNode(t, h, "ma", func(method string, params json.RawMessage) (any, error) {
			var p struct{ Cursor string }
			_ = json.Unmarshal(params, &p)
			if p.Cursor == "" {
				return page1, nil
			}
			return page2, nil
		})
		srv := httptest.NewServer(h.routes())
		t.Cleanup(srv.Close)

		path := "/api/v1/sessions?include_inactive=1&limit=10&since=" + now.Add(-time.Hour).Format(time.RFC3339Nano)
		code, body := historyGet(t, srv, h.cfg.Token, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		var resp historyResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.History.Complete {
			t.Fatalf("history.complete = true, want false when page 2 returned Complete=false (sources=%+v)", resp.History.Sources)
		}
	})
}

// historyReads must keep granting the sessions a large backfill just gave: at capacity it evicts the oldest
// grants instead of resetting the whole map (which would 404 the extension's item reads for earlier rows).
func TestHistoryReadsEvictsOldestAtCapacity(t *testing.T) {
	oldMax := historyReadMax
	historyReadMax = 4
	t.Cleanup(func() { historyReadMax = oldMax })

	r := &historyReads{}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	// Four fresh grants, oldest first.
	r.remember("m", "oldest", now.Add(-4*time.Hour))
	r.remember("m", "second", now.Add(-3*time.Hour))
	r.remember("m", "third", now.Add(-2*time.Hour))
	r.remember("m", "fourth", now.Add(-1*time.Hour))
	if len(r.at) != 4 {
		t.Fatalf("map size = %d, want 4", len(r.at))
	}
	// A fifth grant makes room by evicting the oldest only.
	r.remember("m", "newest", now)
	if len(r.at) != 4 {
		t.Fatalf("map size after eviction = %d, want 4", len(r.at))
	}
	if r.readable("m", "oldest", now) {
		t.Error("the oldest grant must be evicted")
	}
	for _, sid := range []string{"second", "third", "fourth", "newest"} {
		if !r.readable("m", sid, now) {
			t.Errorf("grant for %s must survive", sid)
		}
	}
	// Refreshing an existing key at capacity must not evict anything.
	r.remember("m", "second", now)
	if !r.readable("m", "second", now) || !r.readable("m", "third", now) || !r.readable("m", "newest", now) {
		t.Error("refreshing an existing grant must keep the map stable")
	}
	// Expired grants are swept before the oldest-eviction path.
	r.remember("m", "expired", now.Add(-historyReadKeep-time.Hour))
	r.remember("m", "fresher", now)
	if r.readable("m", "expired", now) {
		t.Error("an expired grant must not be readable")
	}
}

// A history grant expires after historyReadKeep; the live-list path is unaffected by the map.
func TestHistoryReadsExpiry(t *testing.T) {
	r := &historyReads{}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	r.remember("m", "sid", now)
	if !r.readable("m", "sid", now.Add(historyReadKeep-time.Minute)) {
		t.Error("grant inside the keep window must be readable")
	}
	if r.readable("m", "sid", now.Add(historyReadKeep+time.Minute)) {
		t.Error("grant past the keep window must not be readable")
	}
	if r.readable("other-machine", "sid", now) {
		t.Error("grants are keyed by machine")
	}
}
