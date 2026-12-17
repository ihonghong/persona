// Package t3codevisittest stands in for the parts of T3 Code a Visitor talks to (node/t3codevisit): the sessions its
// command line issues and revokes, and the server's RPC socket, which takes a live session's token and a thread.visit.
//
//persona:layer testkit
package t3codevisittest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/agentjson"
)

// Gone is a thread the stand-in does not have: a visit of it is refused as T3 Code refuses one.
const Gone = "thr-gone"

// StandIn is a T3 Code server's RPC socket (ServeHTTP) and its command line's sessions (Run). Its zero value has
// issued no session and taken no visit.
type StandIn struct {
	mu       sync.Mutex
	calls    []string           // the command line's, without their flags
	issues   []string           // …and each issue in full
	live     map[string]string  // token by session
	visits   []agentjson.Object // the payload of each visit taken
	frames   []agentjson.Object // each request frame, as sent
	auth     string             // what the last socket request signed in with
	status   int
	redirect string
	answer   func(id string) string
	noIssue  error
}

// Refuse makes the socket answer status instead of an upgrade (0: take sessions again).
func (s *StandIn) Refuse(status int) { s.set(func() { s.status = status }) }

// RedirectTo makes the socket redirect to url instead of an upgrade.
func (s *StandIn) RedirectTo(url string) { s.set(func() { s.redirect = url }) }

// AnswerWith makes the socket answer a request with the frame answer gives for its id, and take no visit.
func (s *StandIn) AnswerWith(answer func(id string) string) { s.set(func() { s.answer = answer }) }

// FailIssue makes `auth session issue` fail with err.
func (s *StandIn) FailIssue(err error) { s.set(func() { s.noIssue = err }) }

// RevokeAll revokes every session, as their owner does in T3 Code's settings.
func (s *StandIn) RevokeAll() { s.set(func() { clear(s.live) }) }

func (s *StandIn) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// Run is the stand-in's t3 command line: `auth session issue` and `auth session revoke`.
func (s *StandIn) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	joined := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(joined, "auth session issue "):
		s.calls, s.issues = append(s.calls, "auth session issue"), append(s.issues, joined)
		if s.noIssue != nil {
			return nil, s.noIssue
		}
		if s.live == nil {
			s.live = map[string]string{}
		}
		id := fmt.Sprintf("seen-%d", len(s.issues))
		s.live[id] = "synthetic-token-" + id
		return json.Marshal(agentjson.Object{"sessionId": id, "token": s.live[id]})
	case strings.HasPrefix(joined, "auth session revoke ") && len(args) == 4:
		s.calls = append(s.calls, joined)
		delete(s.live, args[3])
		return []byte("{}"), nil
	}
	return nil, errors.New("t3: unexpected command " + joined)
}

// ServeHTTP is the RPC socket: it takes one request from a live session and answers it.
func (s *StandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	status, redirect, answer := s.status, s.redirect, s.answer
	s.auth = r.Header.Get("Authorization")
	signedIn := false
	for _, token := range s.live {
		signedIn = signedIn || s.auth == "Bearer "+token
	}
	s.mu.Unlock()
	switch {
	case r.URL.Query().Get("orchestrationProtocol") != "2": // as T3 Code answers a client of another protocol
		w.WriteHeader(http.StatusUpgradeRequired)
		return
	case redirect != "":
		http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
		return
	case status != 0:
		w.WriteHeader(status)
		return
	case !signedIn:
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return
	}
	var frame struct {
		ID      string           `json:"id"`
		Payload agentjson.Object `json:"payload"`
	}
	var whole agentjson.Object
	if json.Unmarshal(raw, &frame) != nil || json.Unmarshal(raw, &whole) != nil {
		return
	}
	s.set(func() { s.frames = append(s.frames, whole) })
	switch thread, _ := frame.Payload["threadId"].(string); {
	case answer != nil:
		_ = conn.Write(ctx, websocket.MessageText, []byte(answer(frame.ID)))
	case thread == Gone:
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"_tag":"Exit","requestId":"`+frame.ID+`","exit":{"_tag":"Failure",`+
			`"cause":[{"_tag":"Fail","error":{"message":"No orchestration projection exists for thread `+Gone+`."}}]}}`))
	default:
		s.set(func() { s.visits = append(s.visits, frame.Payload) })
		// As T3 Code answers: a list of messages, the request's exit among them.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`[{"_tag":"Exit","requestId":"`+frame.ID+`","exit":{"_tag":"Success","value":{"sequence":7}}}]`))
	}
	_, _, _ = conn.Read(ctx) // until the client closes
}

// Calls are the command line's calls so far: "auth session issue", "auth session revoke <session>".
func (s *StandIn) Calls() []string { return get(s, func() []string { return slices.Clone(s.calls) }) }

// Issues are the `auth session issue` commands so far, in full.
func (s *StandIn) Issues() []string { return get(s, func() []string { return slices.Clone(s.issues) }) }

// Visits are the payloads of the visits taken so far.
func (s *StandIn) Visits() []agentjson.Object {
	return get(s, func() []agentjson.Object { return slices.Clone(s.visits) })
}

// Threads are the threads of the visits taken so far.
func (s *StandIn) Threads() []string {
	return get(s, func() (threads []string) {
		for _, v := range s.visits {
			threads = append(threads, fmt.Sprint(v["threadId"]))
		}
		return threads
	})
}

// Frames are the request frames the socket was sent so far.
func (s *StandIn) Frames() []agentjson.Object {
	return get(s, func() []agentjson.Object { return slices.Clone(s.frames) })
}

// Auth is what the last request to the socket signed in with.
func (s *StandIn) Auth() string { return get(s, func() string { return s.auth }) }

// Live is how many sessions are issued and not revoked.
func (s *StandIn) Live() int { return get(s, func() int { return len(s.live) }) }

func get[T any](s *StandIn, read func() T) T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return read()
}
