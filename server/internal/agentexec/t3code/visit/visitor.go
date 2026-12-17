package t3codevisit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/agentjson"
)

const (
	// sessionLabel is what T3 Code's Settings › Sharing & access lists the session a Visitor visits with as.
	sessionLabel = "Persona read marks"
	// sessionTTL is how long that session lasts when it is never revoked (the node died), sessionLasts the same as a
	// time, and sessionFor how long a Visitor uses one before it issues the next.
	sessionTTL   = "15m"
	sessionLasts = 15 * time.Minute
	sessionFor   = 10 * time.Minute
	// refusedFor is how long no session is issued after the socket refused one issued for it: it takes none of the
	// bridge's, and each try would leave T3 Code a session to list.
	refusedFor = 10 * time.Minute
	// visitWithin is how long one visit may take, a session issued for it and the visits ahead of it included: under
	// the 15 seconds the manager waits for the node's answer.
	visitWithin = 8 * time.Second
	// answerMost is the most of one frame of the socket that is read: a command's answer is short.
	answerMost = 1 << 20
)

// errRefused is the socket refusing the session: expired, or revoked in T3 Code's settings.
var errRefused = errors.New("T3 Code refused the session")

// socketHTTP opens the socket. The token goes to the server's own origin only, never after a redirect.
var socketHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Visitor tells one T3 Code server which threads were seen in Persona.
type Visitor struct {
	socket string // the server's RPC socket, "" when its address could not be told
	run    Run
	logf   func(string, ...any)

	mu      sync.Mutex // one visit at a time: they share the session
	session string     // the session it visits with ("" none yet), and its token
	token   string
	issued  time.Time
	refused time.Time // when the socket refused a session issued for that very visit
	closed  bool
}

// New is a Visitor for the server whose MCP endpoint is mcpEndpoint (the RPC socket is on the same origin), issuing
// and revoking its session with run.
func New(mcpEndpoint string, run Run, logf func(string, ...any)) *Visitor {
	v := &Visitor{run: run, logf: logf}
	if u, err := url.Parse(mcpEndpoint); err == nil && u.Host != "" {
		v.socket = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/ws", RawQuery: "orchestrationProtocol=2"}).String()
	}
	return v
}

// Visit moves thread's read mark in T3 Code to now, as a client of its with the thread on screen does.
func (v *Visitor) Visit(ctx context.Context, thread string) error {
	if v == nil {
		return errors.New("no T3 Code server to tell")
	}
	seen := time.Now() // when it was seen, not when its turn came behind the visits ahead of it
	ctx, cancel := context.WithTimeout(ctx, visitWithin)
	defer cancel()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed || v.socket == "" {
		return errors.New("no T3 Code server to tell")
	}
	if err := ctx.Err(); err != nil { // given up while it waited for the visits ahead of it
		return err
	}
	if time.Since(v.refused) < refusedFor {
		return errRefused
	}
	if v.session != "" && time.Since(v.issued) > sessionFor {
		v.drop(ctx)
	}
	err := v.visit(ctx, thread, seen)
	if errors.Is(err, errRefused) { // expired, or revoked in T3 Code's settings: once more, with a session issued now
		v.drop(ctx)
		if err = v.visit(ctx, thread, seen); errors.Is(err, errRefused) {
			v.drop(ctx)
			v.refused = time.Now()
		}
	}
	return err
}

// Close revokes the session the Visitor visits with. No visit is sent after it.
func (v *Visitor) Close() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), revokeWithin)
	defer cancel()
	v.drop(ctx)
}

// drop revokes the session, if there is one and it still lasts, and forgets it. With mu held.
func (v *Visitor) drop(ctx context.Context) {
	if v.session != "" && time.Since(v.issued) < sessionLasts {
		if err := revoke(ctx, v.run, v.session); err != nil {
			v.logf("t3code bridge: revoking the session it tells T3 Code what was seen with: %v", err)
		}
	}
	v.session, v.token = "", ""
}

// visit sends the visit of thread, seen at seen, with the session, issued first when there is none. With mu held.
func (v *Visitor) visit(ctx context.Context, thread string, seen time.Time) error {
	if v.session == "" {
		id, token, err := Issue(ctx, v.run, "", sessionLabel, sessionTTL)
		if err != nil {
			return err
		}
		v.session, v.token, v.issued = id, token, time.Now()
	}
	conn, resp, err := websocket.Dial(ctx, v.socket, &websocket.DialOptions{HTTPClient: socketHTTP,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + v.token}}})
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return errRefused
		}
		if resp != nil {
			return fmt.Errorf("T3 Code's RPC socket: HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("T3 Code's RPC socket: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(answerMost)
	// One request of T3 Code's RPC protocol: the command its clients dispatch for a thread on screen.
	const request = "1"
	frame, _ := json.Marshal(agentjson.Object{"_tag": "Request", "id": request, "tag": "orchestration.dispatchCommand",
		"headers": []any{}, "payload": agentjson.Object{"type": "thread.visit", "commandId": commandID(), "threadId": thread,
			"visitedAt": seen.UTC().Format("2006-01-02T15:04:05.000Z")}})
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		return fmt.Errorf("T3 Code's RPC socket: %w", err)
	}
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("T3 Code's RPC socket: %w", err)
		}
		done, err := answered(raw, request)
		if done || err != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return err
		}
	}
}

// answered reads one frame of the socket, which holds one message of the protocol or a list of them: done once the
// request's exit is among them, with the failure it names. Anything else (a pong, another request's) is passed over.
func answered(raw []byte, request string) (done bool, err error) {
	type message struct {
		Tag       string `json:"_tag"`
		RequestID string `json:"requestId"`
		Exit      struct {
			Tag   string          `json:"_tag"`
			Cause json.RawMessage `json:"cause"`
		} `json:"exit"`
	}
	var list []message
	if raw = bytes.TrimSpace(raw); bytes.HasPrefix(raw, []byte("[")) {
		err = json.Unmarshal(raw, &list)
	} else {
		list = make([]message, 1)
		err = json.Unmarshal(raw, &list[0])
	}
	if err != nil {
		return false, fmt.Errorf("T3 Code's RPC socket: an answer that is not its protocol's: %w", err)
	}
	for _, m := range list {
		switch {
		case m.Tag == "Defect" || m.Tag == "ClientProtocolError":
			return true, fmt.Errorf("T3 Code's RPC socket: %s", m.Tag)
		case m.Tag != "Exit" || m.RequestID != request:
		case m.Exit.Tag == "Success":
			return true, nil
		default:
			cause := string(m.Exit.Cause)
			if len(cause) > 300 {
				cause = cause[:300] + "…"
			}
			return true, fmt.Errorf("T3 Code did not take the visit: %s", cause)
		}
	}
	return false, nil
}

// commandID is a new id for a command, a UUID as T3 Code's clients give theirs.
func commandID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
