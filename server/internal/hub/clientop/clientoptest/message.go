// Package clientoptest exercises real Hub handlers across retries and lost
// responses. Only the Hub test package constructs its private stores and bus.
//
//persona:layer testkit
package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func CheckMessage(t *testing.T, wrap func(http.HandlerFunc) http.HandlerFunc, read <-chan struct{}) {
	const id = "00000000-0000-4000-8000-000000000001"
	const body = "{ \"ok\": true }\n"
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	handler := wrap(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var params map[string]any
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil || params["client_msg_id"] != id {
			t.Error("message id was not forwarded")
		}
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(body))
	})
	request := func(ctx context.Context, params string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/sessions/m/s/messages", strings.NewReader(params)).WithContext(ctx)
		r.Header.Set("X-Persona-Op-Id", id)
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request(ctx, `{"text":"hello","options":{"b":2,"a":1}}`) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("handler did not start")
	}
	duplicate := make(chan *httptest.ResponseRecorder, 1)
	go func() { duplicate <- request(ctx, ` { "options": {"a":1,"b":2}, "text":"hello" } `) }()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal("duplicate did not wait on the persisted operation")
	}
	select {
	case <-duplicate:
		t.Fatal("pending operation returned before completion")
	default:
	}
	close(release)
	for _, ch := range []chan *httptest.ResponseRecorder{first, duplicate} {
		select {
		case w := <-ch:
			if w.Code != http.StatusCreated || w.Body.String() != body {
				t.Fatalf("replay = %d %q", w.Code, w.Body.String())
			}
		case <-ctx.Done():
			t.Fatal("operation did not complete")
		}
	}
	// A new hub shares the receipt, without sharing any in-memory execution state.
	replayed := wrap(func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	r := httptest.NewRequest("POST", "/api/v1/sessions/m/s/messages", strings.NewReader(`{"text":"hello","options":{"a":1,"b":2},"client_msg_id":"`+id+`"}`))
	r.Header.Set("X-Persona-Op-Id", id) // receipts are only for clients that send the header
	w := httptest.NewRecorder()
	replayed(w, r)
	if w.Code != http.StatusCreated || w.Body.String() != body || calls.Load() != 1 {
		t.Fatalf("persisted replay = %d %q, executions = %d", w.Code, w.Body.String(), calls.Load())
	}
	w = request(ctx, `{"text":"changed"}`)
	if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"code":"op_id_reused"}` || calls.Load() != 1 {
		t.Fatalf("different digest = %d %s, executions = %d", w.Code, w.Body.String(), calls.Load())
	}
}

// CheckSessionSendSteer exercises both routes against the same operation receipt.
func CheckSessionSendSteer(t *testing.T, open func(*testing.T, proto.Session, chan<- json.RawMessage) (http.Handler, string)) {
	const sendPath = "/api/v1/sessions/box/s1/messages"
	post := func(h http.Handler, token, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Persona-Client-Protocol", "2")
		req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:12345"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const machinePath = "/api/v1/machines/box/sessions/s1/send"
	for _, tc := range []struct {
		name, path, fields string
		row                proto.Session
		want               any
	}{
		{"omitted", sendPath, "", proto.Session{}, nil},
		{"queue", machinePath, `,"steer":false`, proto.Session{}, false},
		{"steer", machinePath, `,"steer":true`, proto.Session{}, true},
		{"existing route", sendPath, `,"steer":true`, proto.Session{}, true},
		{"normalized key", sendPath, `,"Steer":true`, proto.Session{}, true},
		{"needs you", machinePath, `,"steer":true`, proto.Session{State: proto.StateNeedsYou}, false},
		{"approval", sendPath, `,"steer":true,"interject_background":true`, proto.Session{PendingInteractions: 1}, false},
		{"card with legacy send", sendPath, "", proto.Session{PendingInteractions: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.SessionID = "s1"
			sends := make(chan json.RawMessage, 2)
			mux, token := open(t, tc.row, sends)
			for _, path := range []string{tc.path, sendPath} {
				w := post(mux, token, path, `{"client_msg_id":"follow-up","text":"next"`+tc.fields+`}`)
				if w.Code != http.StatusOK {
					t.Fatalf("send: %d %s", w.Code, w.Body)
				}
			}
			if len(sends) != 1 {
				t.Fatalf("got %d sends for one message", len(sends))
			}
			var p map[string]any
			if err := json.Unmarshal(<-sends, &p); err != nil || p["session_id"] != "s1" || p["steer"] != tc.want || p["Steer"] != nil || p["interject_background"] != nil {
				t.Fatalf("session.send = %v, err = %v", p, err)
			}
		})
	}
	sends := make(chan json.RawMessage, 1)
	mux, token := open(t, proto.Session{SessionID: "s1"}, sends)
	if w := post(mux, token, machinePath, `{"text":"next","steer":"true"}`); w.Code != http.StatusBadRequest || len(sends) != 0 {
		t.Fatalf("invalid steer returned %d and sent %d messages", w.Code, len(sends))
	}
}

// CheckSendRefusals verifies that the manager never redelivers a rejected message.
func CheckSendRefusals(t *testing.T, send func(*testing.T, string, func() error) (*httptest.ResponseRecorder, int), codes ...string) {
	for _, code := range codes {
		t.Run(code, func(t *testing.T) {
			body := `{"text":"next","client_msg_id":"steer","steer":true}`
			data := `{"delivered":"none"}`
			if code == "dialog_open" {
				body = `{"text":"Carry on","client_msg_id":"assistant-dialog"}`
				data = `{"delivered":"none","dialog":"Choose a workspace"}`
			}
			var sends atomic.Int32
			w, held := send(t, body, func() error {
				sends.Add(1)
				return &rpc.Error{Code: code, Message: "refused", Data: json.RawMessage(data)}
			})
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusConflict || out["code"] != code || out["delivered"] != "none" || sends.Load() != 1 || held != 0 {
				t.Fatalf("status %d, response %v, sends %d, held %d", w.Code, out, sends.Load(), held)
			}
			if code == "dialog_open" && (out["dialog"] != "Choose a workspace" || out["machine_id"] != "box" || out["session_id"] != "s1") {
				t.Fatalf("missing terminal dialog: %v", out)
			}
		})
	}
}
