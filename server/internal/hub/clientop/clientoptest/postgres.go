package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/clientop"
)

// DeliveryHub binds the public HTTP tests to the Hub's real manager link.
type DeliveryHub struct {
	Handler     http.Handler
	Owner       string
	Devices     assistant.Devices
	RegisterBox func()
	Connect     func(*db.DB, assistant.Devices)
	ManagerLink func() (cut func() error, waitReconnect func())
}

type OpenDelivery func(*testing.T, *db.DB) DeliveryHub

func receiveWithin[T any](t *testing.T, ch <-chan T, limit time.Duration, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(limit):
		t.Fatalf("%s (timeout %v)", what, limit)
	}
	panic("unreachable")
}

// Count actual requests, not just changed rows: a second forward could hit the stale snapshot and change nothing.
// The gate holds the real Service's return to the bus adapter, after its transaction but before the RPC reply.
type groupReplyGate struct {
	assistant.Devices
	calls      atomic.Int32
	moveCalls  atomic.Int32
	afterFirst func()
}

func (g *groupReplyGate) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == grouptest.Rename && g.calls.Add(1) == 1 && g.afterFirst != nil {
			defer g.afterFirst()
		}
		if r.Method == http.MethodPut && r.URL.Path == grouptest.Move {
			g.moveCalls.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}

type storedResult struct {
	Status int
	Body   []byte
}

type groupDeliveryFixture struct {
	DeliveryHub
	store    *db.DB
	manager  *db.DB
	observer *pgx.Conn
	gate     *groupReplyGate
}

func newGroupDeliveryFixture(t *testing.T, open OpenDelivery) *groupDeliveryFixture {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the group delivery test")
	}
	ctx := t.Context()
	dsn, drop, err := dbtest.Own(ctx, base)
	requireNoError(t, err)
	t.Cleanup(drop)
	hubStore, err := db.Open(ctx, dsn, db.HubSet)
	requireNoError(t, err)
	t.Cleanup(hubStore.Close)
	manager, err := db.Open(ctx, dsn, db.ManagerSet)
	requireNoError(t, err)
	t.Cleanup(manager.Close)
	observer, err := pgx.Connect(ctx, dsn)
	requireNoError(t, err)
	t.Cleanup(func() { _ = observer.Close(context.Background()) })
	grouptest.Seed(t, manager, "box")
	hub := open(t, hubStore)
	return &groupDeliveryFixture{hub, hubStore, manager, observer, &groupReplyGate{Devices: hub.Devices}}
}

func (f *groupDeliveryFixture) connect(t *testing.T) {
	t.Helper()
	f.Connect(f.manager, f.gate)
}

func (f *groupDeliveryFixture) rename(ctx context.Context, op, body string) *httptest.ResponseRecorder {
	return f.request(ctx, http.MethodPost, grouptest.Rename, op, body)
}

func (f *groupDeliveryFixture) request(ctx context.Context, method, path, op, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+f.Owner)
	r.Header.Set("X-Persona-Client-Protocol", "2")
	r.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	r.Header.Set("X-Persona-Op-Id", op)
	w := httptest.NewRecorder()
	f.Handler.ServeHTTP(w, r)
	return w
}

func (f *groupDeliveryFixture) readReceipt(t *testing.T, op string) db.ClientOp {
	t.Helper()
	raw := taskHTTP(t, f.Handler, http.MethodGet, "/api/v1/ops/"+op, f.Owner, "", "", "", http.StatusOK)
	var row db.ClientOp
	requireNoError(t, json.Unmarshal([]byte(raw), &row))
	return row
}

func (f *groupDeliveryFixture) receipt(t *testing.T, op, state string, answer *httptest.ResponseRecorder) {
	t.Helper()
	row := f.readReceipt(t, op)
	if row.ID != op || row.Kind != clientop.GroupRename || row.State != state {
		t.Fatalf("receipt for %s: kind=%s id=%s state=%s, want %s", op, row.Kind, row.ID, row.State, state)
	}
	if answer == nil {
		if string(row.Result) != "null" {
			t.Fatalf("pending receipt already has result: %s", row.Result)
		}
		return
	}
	var result storedResult
	requireNoError(t, json.Unmarshal(row.Result, &result))
	if result.Status != answer.Code || string(result.Body) != answer.Body.String() {
		t.Fatalf("receipt = %d %q; first response = %d %q", result.Status, result.Body, answer.Code, answer.Body)
	}
}

func (f *groupDeliveryFixture) replay(t *testing.T, op, body, state string, first *httptest.ResponseRecorder) {
	t.Helper()
	rows, calls := grouptest.ObservedPair(t, f.observer), f.gate.calls.Load()
	f.receipt(t, op, state, first)
	if got := f.rename(t.Context(), op, body); got.Code != first.Code || got.Body.String() != first.Body.String() {
		t.Fatalf("same-ID replay = %d %s; first = %d %s", got.Code, got.Body, first.Code, first.Body)
	}
	changed := strings.Replace(body, `"to":"plans"`, `"to":"later"`, 1)
	if got := f.rename(t.Context(), op, changed); got.Code != http.StatusConflict || strings.TrimSpace(got.Body.String()) != `{"code":"op_id_reused"}` {
		t.Fatalf("changed body with the original ID = %d %s", got.Code, got.Body)
	}
	if f.gate.calls.Load() != calls || grouptest.ObservedPair(t, f.observer) != rows {
		t.Fatal("a replay forwarded another rename or changed the durable rows")
	}
	f.receipt(t, op, state, first)
}

// One independent SQL snapshot proves both parts of the rename were committed (not just installed in a Service cache).
func (f *groupDeliveryFixture) committedRename(t *testing.T, before [2]grouptest.Row) {
	t.Helper()
	after := grouptest.ObservedPair(t, f.observer)
	var profile assistant.Settings
	var members convtags.Records
	requireNoError(t, json.Unmarshal([]byte(after[0].JSON), &profile))
	requireNoError(t, json.Unmarshal([]byte(after[1].JSON), &members))
	a, b := members[grouptest.Main], members[grouptest.Other]
	if after[0].Rev != before[0].Rev+1 || after[1].Rev != before[1].Rev+1 ||
		!slices.Equal(profile.ConversationGroups, []assistantwire.ConversationGroup{{Tag: "plans", Color: "blue"}}) ||
		!slices.Equal(profile.ConversationTagFilters, []string{"plans", "trip"}) || a == nil || b == nil ||
		!slices.Equal(a.Tags, []string{"plans", "misc"}) || !slices.Equal(b.Tags, []string{"plans", "keep"}) {
		t.Fatalf("incomplete rename: revisions %d/%d -> %d/%d, groups=%v filters=%v members=%v", before[0].Rev, before[1].Rev, after[0].Rev, after[1].Rev, profile.ConversationGroups, profile.ConversationTagFilters, members)
	}
}

func CheckDefiniteRefusals(t *testing.T, open OpenDelivery) {
	f := newGroupDeliveryFixture(t, open)
	f.RegisterBox()
	f.connect(t)
	grouptest.Tombstone(t, f.manager, "box")
	for _, tc := range []struct {
		kind, method, path, op, body, code string
		status                             int
		calls                              *atomic.Int32
	}{
		{clientop.GroupRename, http.MethodPost, grouptest.Rename, "44000000-0000-4000-8000-000000000404",
			`{"from":"absent","to":"plans","expected_conversation_groups":` + grouptest.Planning + `}`, "not_found", http.StatusNotFound, &f.gate.calls},
		{clientop.Group, http.MethodPut, grouptest.Move, "44000000-0000-4000-8000-000000000410",
			grouptest.Trip, "conversation_deleted", http.StatusGone, &f.gate.moveCalls},
	} {
		t.Run(tc.code, func(t *testing.T) {
			before := grouptest.ObservedPair(t, f.observer)
			first := f.request(t.Context(), tc.method, tc.path, tc.op, tc.body)
			var refusal struct{ Code string }
			requireNoError(t, json.Unmarshal(first.Body.Bytes(), &refusal))
			if first.Code != tc.status || refusal.Code != tc.code || tc.calls.Load() != 1 {
				t.Fatalf("first %s %s: %d %s; manager calls=%d", tc.method, tc.path, first.Code, first.Body, tc.calls.Load())
			}
			row := f.readReceipt(t, tc.op)
			var result storedResult
			requireNoError(t, json.Unmarshal(row.Result, &result))
			replay := f.request(t.Context(), tc.method, tc.path, tc.op, tc.body)
			after := grouptest.ObservedPair(t, f.observer)
			t.Logf("%s %s %s op=%s: first=%d %q; receipt=%s/%d %q; replay=%d %q; manager calls=%d; profile/book revisions=%d/%d -> %d/%d",
				tc.method, tc.path, tc.body, tc.op, first.Code, first.Body, row.State, result.Status, result.Body, replay.Code, replay.Body, tc.calls.Load(), before[0].Rev, before[1].Rev, after[0].Rev, after[1].Rev)
			if row.ID != tc.op || row.Kind != tc.kind || row.State != "failed" || result.Status != first.Code || string(result.Body) != first.Body.String() || replay.Code != first.Code || replay.Body.String() != first.Body.String() {
				t.Error("the original UUID must retain and replay the manager's definite refusal")
			}
			if tc.calls.Load() != 1 || after != before {
				t.Error("receipt lookup or replay forwarded a second write, or a refusal changed the group rows")
			}
		})
	}
}

func CheckManagerDelivery(t *testing.T, open OpenDelivery) {
	const rename = `{"from":"planning","to":"plans","expected_conversation_groups":` + grouptest.Planning + `}`
	t.Run("commit before lost manager reply", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000010"
		f := newGroupDeliveryFixture(t, open)
		committed, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		defer finish()
		f.gate.afterFirst = func() { close(committed); <-release }
		f.connect(t)
		before := grouptest.ObservedPair(t, f.observer)
		cut, reconnected := f.ManagerLink()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- f.rename(t.Context(), op, rename) }()
		receiveWithin(t, committed, 10*time.Second, "manager did not finish rename")
		f.committedRename(t, before)
		f.receipt(t, op, "pending", nil)
		requireNoError(t, cut()) // the caller stays connected; only the manager's reply is lost
		first := receiveWithin(t, done, 10*time.Second, "Hub did not report the lost manager reply")
		finish()
		var body struct {
			Code, Delivered string
			Retryable       *bool
		}
		requireNoError(t, json.Unmarshal(first.Body.Bytes(), &body))
		if first.Code != http.StatusBadGateway || body.Code != assistantwire.CodeAssistantInDoubt || body.Delivered != "unknown" || body.Retryable == nil || *body.Retryable {
			t.Errorf("after verified commit and lost manager reply: %d %s, want 502 assistant_in_doubt, delivered unknown, retryable false", first.Code, first.Body)
		}
		reconnected()
		if f.gate.calls.Load() != 1 {
			t.Fatal("expected exactly one rename before retry")
		}
		f.replay(t, op, rename, "unknown", first)
	})
	t.Run("not dispatched then connected", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000011"
		f := newGroupDeliveryFixture(t, open)
		before := grouptest.ObservedPair(t, f.observer)
		first := f.rename(t.Context(), op, rename)
		var body struct{ Code string }
		requireNoError(t, json.Unmarshal(first.Body.Bytes(), &body))
		if first.Code != http.StatusServiceUnavailable || body.Code != assistantwire.CodeAssistantOffline || f.gate.calls.Load() != 0 || grouptest.ObservedPair(t, f.observer) != before {
			t.Fatalf("undispatched rename: %d %s, calls=%d", first.Code, first.Body, f.gate.calls.Load())
		}
		row, err := f.store.ClientOp(t.Context(), op)
		requireNoError(t, err)
		if row != nil {
			t.Errorf("undispatched rename kept a %s receipt", row.State)
		}
		f.connect(t)
		retry := f.rename(t.Context(), op, rename)
		if retry.Code != http.StatusOK || f.gate.calls.Load() != 1 {
			t.Fatalf("same ID after reconnect: %d %s, manager calls=%d, want 200 and one", retry.Code, retry.Body, f.gate.calls.Load())
		}
		f.committedRename(t, before)
		f.replay(t, op, rename, "done", retry)
	})
	t.Run("manager refused stale snapshot", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000012"
		// Both clients want the same final group, but the first last saw it named draft, not planning.
		stale := strings.ReplaceAll(rename, `"planning"`, `"draft"`)
		f := newGroupDeliveryFixture(t, open)
		f.connect(t)
		before := grouptest.ObservedPair(t, f.observer)
		first := f.rename(t.Context(), op, stale)
		if first.Code != http.StatusConflict || f.gate.calls.Load() != 1 || grouptest.ObservedPair(t, f.observer) != before {
			t.Fatalf("stale snapshot: %d %s, calls=%d", first.Code, first.Body, f.gate.calls.Load())
		}
		f.receipt(t, op, "failed", first)
		if other := f.rename(t.Context(), "", rename); other.Code != http.StatusOK || f.gate.calls.Load() != 2 {
			t.Fatalf("other caller's rename: %d %s, calls=%d", other.Code, other.Body, f.gate.calls.Load())
		}
		f.committedRename(t, before)
		f.replay(t, op, stale, "failed", first)
	})
}
