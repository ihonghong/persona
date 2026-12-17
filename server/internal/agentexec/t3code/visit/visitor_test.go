package t3codevisit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/t3code/visit/t3codevisittest"
)

// standIn is a stand-in T3 Code server on a loopback port, a Visitor for it, and what the Visitor logged.
func standIn(t *testing.T) (*t3codevisittest.StandIn, *Visitor, *[]string) {
	t.Helper()
	s := &t3codevisittest.StandIn{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	logs := &[]string{}
	v := New(srv.URL+"/mcp", s.Run, func(format string, args ...any) { *logs = append(*logs, fmt.Sprintf(format, args...)) })
	t.Cleanup(v.Close)
	return s, v, logs
}

var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// A visit is the command T3 Code's own clients send for a thread on screen, sent with a session of its own that is
// issued once, used for the visits that follow and revoked when the bridge stops.
func TestVisitMovesTheReadMarkWithASessionOfItsOwn(t *testing.T) {
	s, v, logs := standIn(t)
	ctx := context.Background()
	before := time.Now().Truncate(time.Millisecond)
	for _, thread := range []string{"thr-1", "thr-2", "thr-1"} {
		if err := v.Visit(ctx, thread); err != nil {
			t.Fatalf("visiting %s: %v", thread, err)
		}
	}
	if calls := s.Calls(); fmt.Sprint(calls) != "[auth session issue]" {
		t.Fatalf("command line calls = %q, want one session issued for the three visits", calls)
	}
	if want := "auth session issue --scope orchestration:read --scope orchestration:operate --label Persona read marks --ttl 15m --json"; s.Issues()[0] != want {
		t.Fatalf("issue = %q, want %q (an ordinary client's: /ws refuses an MCP client's)", s.Issues()[0], want)
	}
	if s.Auth() != "Bearer synthetic-token-seen-1" {
		t.Fatalf("the socket was opened with %q", s.Auth())
	}
	visits := s.Visits()
	if len(visits) != 3 {
		t.Fatalf("visits = %v", visits)
	}
	ids := map[string]bool{}
	for i, thread := range []string{"thr-1", "thr-2", "thr-1"} {
		p := visits[i]
		at, err := time.Parse("2006-01-02T15:04:05.000Z", fmt.Sprint(p["visitedAt"]))
		if p["type"] != "thread.visit" || p["threadId"] != thread || err != nil || at.Before(before) || at.After(time.Now()) {
			t.Errorf("visit %d = %v (time: %v), want a thread.visit of %s now", i, p, err, thread)
		}
		id := fmt.Sprint(p["commandId"])
		if !uuidForm.MatchString(id) || ids[id] {
			t.Errorf("visit %d has the command id %q, want a new UUID", i, id)
		}
		ids[id] = true
		if len(p) != 4 { // not "opened": that is T3 Code's own clients opening the thread
			t.Errorf("visit %d says more than that the thread was seen: %v", i, p)
		}
	}
	if f := s.Frames()[0]; f["_tag"] != "Request" || f["tag"] != "orchestration.dispatchCommand" || fmt.Sprint(f["headers"]) != "[]" || f["id"] != "1" {
		t.Errorf("request frame = %v", f)
	}

	v.Close()
	if calls := s.Calls(); fmt.Sprint(calls) != "[auth session issue auth session revoke seen-1]" {
		t.Fatalf("command line calls = %q, want the session revoked when the bridge stops", calls)
	}
	if err := v.Visit(ctx, "thr-1"); err == nil {
		t.Fatal("a visit after the bridge stopped was sent")
	}
	v.Close()
	if len(s.Calls()) != 2 || len(s.Visits()) != 3 || s.Live() != 0 || len(*logs) != 0 {
		t.Fatalf("after the bridge stopped: calls %q, %d visits, %d sessions left, logs %q", s.Calls(), len(s.Visits()), s.Live(), *logs)
	}
}

// The visit says when the session was seen, which Visit takes before its turn comes behind the visits ahead of it.
func TestVisitSaysWhenItWasSeen(t *testing.T) {
	s, v, _ := standIn(t)
	seen := time.Date(2026, 12, 4, 10, 0, 0, 123_000_000, time.FixedZone("", 8*3600))
	v.mu.Lock()
	err := v.visit(context.Background(), "thr-1", seen)
	v.mu.Unlock()
	if at := s.Visits()[0]["visitedAt"]; err != nil || at != "2026-12-04T02:00:00.123Z" {
		t.Fatalf("visited at %v (%v), want when it was seen, in UTC", at, err)
	}
}

// A session T3 Code no longer takes (revoked in its settings) and one that is old are replaced, the old one revoked.
func TestVisitIssuesASessionAgainWhenItsOwnIsRefusedOrOld(t *testing.T) {
	s, v, logs := standIn(t)
	ctx := context.Background()
	var want []string
	visit := func(step string, calls ...string) {
		t.Helper()
		want = append(want, calls...)
		if err := v.Visit(ctx, "thr-1"); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := s.Calls(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: command line calls = %q, want %q", step, got, want)
		}
	}
	visit("first", "auth session issue")
	s.RevokeAll()
	visit("its session was revoked in T3 Code", "auth session revoke seen-1", "auth session issue")
	v.issued = v.issued.Add(-sessionFor - time.Second)
	visit("its session is old", "auth session revoke seen-2", "auth session issue")
	v.issued = v.issued.Add(-sessionLasts - time.Second)
	s.RevokeAll()                                      // T3 Code has dropped it by now
	visit("its session is over", "auth session issue") // …so there is nothing to revoke
	if got := s.Threads(); len(got) != 4 {
		t.Fatalf("visits taken: %q, want 4", got)
	}

	// A socket that refuses every session, with either status: one more is tried and revoked too, and none after it
	// for a while.
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		s.Refuse(status)
		n := len(s.Issues())
		want = append(want, fmt.Sprintf("auth session revoke seen-%d", n), "auth session issue", fmt.Sprintf("auth session revoke seen-%d", n+1))
		for range 3 {
			if err := v.Visit(ctx, "thr-1"); !errors.Is(err, errRefused) {
				t.Fatalf("a socket that answers %d: %v", status, err)
			}
			if got := s.Calls(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("a socket that answers %d: command line calls = %q, want %q", status, got, want)
			}
		}
		if s.Live() != 0 {
			t.Fatalf("a socket that answers %d: %d sessions left in T3 Code", status, s.Live())
		}
		// …and tried again after that while.
		s.Refuse(0)
		v.refused = v.refused.Add(-refusedFor - time.Second)
		visit("a while later", "auth session issue")
	}
	if len(*logs) != 0 {
		t.Fatalf("logs = %q", *logs)
	}
}

// What a visit that fails says.
func TestVisitThatFails(t *testing.T) {
	ctx := context.Background()
	exit := func(body string) func(string) string {
		return func(id string) string { return strings.ReplaceAll(body, "ID", id) }
	}
	for _, c := range []struct {
		name   string
		thread string
		set    func(*t3codevisittest.StandIn)
		want   string // in the error, "" when the visit is taken
	}{
		{"a thread T3 Code does not have", t3codevisittest.Gone, nil, "T3 Code did not take the visit: [{\"_tag\":\"Fail\""},
		{"a server of another orchestration protocol", "thr-1", func(s *t3codevisittest.StandIn) { s.Refuse(http.StatusUpgradeRequired) }, "HTTP 426"},
		{"the command line cannot issue a session", "thr-1", func(s *t3codevisittest.StandIn) { s.FailIssue(errors.New("t3 auth: not signed in")) }, "t3 auth: not signed in"},
		{"a defect", "thr-1", func(s *t3codevisittest.StandIn) { s.AnswerWith(exit(`{"_tag":"Defect","defect":"boom"}`)) }, "Defect"},
		{"a protocol error", "thr-1", func(s *t3codevisittest.StandIn) { s.AnswerWith(exit(`[{"_tag":"ClientProtocolError"}]`)) }, "ClientProtocolError"},
		{"an answer that is not the protocol's", "thr-1", func(s *t3codevisittest.StandIn) { s.AnswerWith(exit(`pong`)) }, "not its protocol's"},
		{"a long refusal", "thr-1", func(s *t3codevisittest.StandIn) {
			s.AnswerWith(exit(`{"_tag":"Exit","requestId":"ID","exit":{"_tag":"Failure","cause":"` + strings.Repeat("x", 500) + `"}}`))
		}, strings.Repeat("x", 299) + "…"},
		// Messages that are not the request's exit are passed over.
		{"other messages first", "thr-1", func(s *t3codevisittest.StandIn) {
			s.AnswerWith(exit(`[{"_tag":"Pong"},{"_tag":"Exit","requestId":"9","exit":{"_tag":"Failure"}},{"_tag":"Chunk","requestId":"ID"},` +
				`{"_tag":"Exit","requestId":"ID","exit":{"_tag":"Success"}}]`))
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, v, _ := standIn(t)
			if c.set != nil {
				c.set(s)
			}
			err := v.Visit(ctx, c.thread)
			if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one that says %q", err, c.want)
			}
		})
	}

	// No server to tell: no address, a server that is gone, a visit that is given up, no visitor at all.
	s, v, _ := standIn(t)
	if err := New("", s.Run, t.Logf).Visit(ctx, "thr-1"); err == nil {
		t.Error("a visit to no address was sent")
	}
	given, cancel := context.WithCancel(ctx)
	cancel()
	if err := v.Visit(given, "thr-1"); !errors.Is(err, context.Canceled) {
		t.Errorf("a visit that was given up: %v", err)
	}
	if calls := s.Calls(); len(calls) != 0 {
		t.Errorf("command line calls for no address and a visit given up: %q", calls)
	}
	gone := httptest.NewServer(s)
	gone.Close()
	if err := New(gone.URL+"/mcp", s.Run, t.Logf).Visit(ctx, "thr-1"); err == nil || !strings.Contains(err.Error(), "T3 Code's RPC socket") {
		t.Errorf("a server that is gone: %v", err)
	}
	var none *Visitor
	if err := none.Visit(ctx, "thr-1"); err == nil {
		t.Error("a visit with no visitor was sent")
	}
	none.Close()
}

// The session's token goes to the server it was issued for only: a redirect is not followed.
func TestVisitDoesNotFollowARedirect(t *testing.T) {
	s, v, _ := standIn(t)
	var mu sync.Mutex
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	s.RedirectTo(other.URL + "/ws?orchestrationProtocol=2")
	if err := v.Visit(context.Background(), "thr-1"); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("a socket that redirects: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) != 0 {
		t.Fatalf("the redirect was followed, signed in with %q", elsewhere)
	}
}

// Many sessions seen at once (a list marked read): one visit at a time, one session for all of them.
func TestVisitsAtOnceShareOneSession(t *testing.T) {
	s, v, _ := standIn(t)
	var wg sync.WaitGroup
	errs := make([]error, 40)
	for i := range errs {
		wg.Go(func() { errs[i] = v.Visit(context.Background(), fmt.Sprintf("thr-%d", i)) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if visits, calls := s.Visits(), s.Calls(); len(visits) != len(errs) || fmt.Sprint(calls) != "[auth session issue]" {
		t.Fatalf("%d visits, command line calls %q: want %d visits with one session", len(visits), calls, len(errs))
	}
}
