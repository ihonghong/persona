package hub

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// An extension's WebSocket as the hub relays it, on the voice extension's avatar video socket (docs/assistant/voice.md
// 5.13 "Video socket": /avatar/ws?call=<ready.avatar.token>): the extension's own query parameter reaches the manager
// on the upgrade, however the app authenticates (a header, the legacy ?token=, a signed URL), while the hub's query
// credentials (?token=, ?sig=) stay with the hub. A parameter of an extension's must not be named token: a signed URL
// cannot carry one, and the relay would drop it. The hub's request log names the parameter, never its value.
func TestRelayedExtensionSocketKeepsItsQuery(t *testing.T) {
	const callID = "5f3a9c0e7b2d4f61a8e9d0c1b2a39485"
	got := make(chan url.Values, 8)
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		got <- q
		if q.Get("call") != callID { // as the voice extension answers a call it does not know
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"avatar_not_found"}`))
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	})
	h, _, srv := relayTestHubServing(t, serve)
	logs := &syncBuffer{}
	h.logger.SetOutput(logs)
	_, phone := relayDevice(t, srv, h.cfg.Token, "Phone", "phone")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const path = "/api/v1/extensions/callee/avatar/ws"
	bearer := http.Header{"Authorization": {"Bearer " + phone}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	protoOnly := http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	relayed := func(t *testing.T) url.Values {
		t.Helper()
		select {
		case q := <-got:
			return q
		case <-time.After(10 * time.Second):
			t.Fatal("nothing reached the manager")
			return nil
		}
	}
	open := func(t *testing.T, target string, header http.Header) {
		t.Helper()
		c, res, err := websocket.Dial(ctx, wsURL(srv, target), &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			status := 0
			if res != nil {
				status = res.StatusCode
			}
			t.Fatalf("the socket did not open (%d): %v", status, err)
		}
		_ = c.CloseNow()
		if q := relayed(t); q.Get("call") != callID || len(q) != 1 {
			t.Fatalf("the manager got %v, want only the call", q)
		}
	}
	t.Run("a header credential", func(t *testing.T) { open(t, path+"?call="+callID, bearer) })
	t.Run("the legacy query credential", func(t *testing.T) { open(t, path+"?call="+callID+"&token="+url.QueryEscape(phone), protoOnly) })
	t.Run("a signed URL", func(t *testing.T) {
		code, out := call(t, srv.Config.Handler, "POST", "/api/v1/auth/url-sign", phone, `{"urls":["`+path+`?call=`+callID+`"]}`)
		urls, _ := out["urls"].([]any)
		if code != http.StatusOK || len(urls) != 1 {
			t.Fatalf("url-sign: %d %v", code, out)
		}
		open(t, urls[0].(string), protoOnly)
	})
	t.Run("a signed URL cannot name it token", func(t *testing.T) {
		if code, out := call(t, srv.Config.Handler, "POST", "/api/v1/auth/url-sign", phone, `{"urls":["`+path+`?token=`+callID+`"]}`); code != http.StatusBadRequest {
			t.Fatalf("url-sign of a ?token= target: %d %v", code, out)
		}
	})
	t.Run("an unknown call is logged without its value", func(t *testing.T) {
		const other = "0b1c2d3e4f5a69788796a5b4c3d2e1f0"
		_, res, err := websocket.Dial(ctx, wsURL(srv, path+"?call="+other), &websocket.DialOptions{HTTPHeader: bearer})
		if err == nil || res == nil || res.StatusCode != http.StatusNotFound {
			t.Fatalf("an unknown call: %v %v", res, err)
		}
		relayed(t)
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(logs.String(), "avatar/ws?call=…") {
			if time.Now().After(deadline) {
				t.Fatalf("no request line for the refused socket:\n%s", logs.String())
			}
			<-time.After(10 * time.Millisecond)
		}
		for _, secret := range []string{callID, other, phone} {
			if strings.Contains(logs.String(), secret) {
				t.Fatalf("the hub's log carries a call or a credential:\n%s", logs.String())
			}
		}
	})
}
