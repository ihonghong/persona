package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// heldAnswerSize is what the streaming extension answers: more than one flush, as /speak's audio.
const heldAnswerSize = 640 << 10

// heldAnswer is the streaming extension's answer: bytes that are not all alike, so a lost or shifted piece shows.
func heldAnswer() []byte {
	b := make([]byte, heldAnswerSize)
	for i := range b {
		b[i] = 'a' + byte(i%23)
	}
	return b
}

// startStreamingExtension serves an extension on sock that reads each POST's body whole and then streams heldAnswer in
// flushed pieces, as a voice extension's /speak does.
func startStreamingExtension(t *testing.T, sock string) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) })
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer := heldAnswer()
		w.WriteHeader(http.StatusOK)
		for len(answer) > 0 {
			piece := answer[:min(len(answer), 16<<10)]
			answer = answer[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
}

// heldServer serves hub's routes as its listeners do (idleBodies(h.routes()), public.go) over HTTP/1.1 only, as the
// plain listener and a front proxy reach the hub, with the end of each request body held back until the answer has
// started (testkit.HoldBodyEnd). public marks its connections as a public front proxy's; otherwise they are loopback.
func heldServer(t *testing.T, hub *voiceMeshHub, public bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(testkit.HoldBodyEnd(idleBodies(hub.h.routes())))
	if public {
		srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, publicProxyKey{}, true)
		}
	}
	srv.StartTLS() // EnableHTTP2 is off: HTTP/1.1
	t.Cleanup(srv.Close)
	return srv
}

// A request with a body that a hub passes on gets the whole answer even when the proxy's transport is slow to finish
// with the body. The transport reads a body up to its length and then once more to see it end; on a busy machine the
// answer could come in between, and Go's HTTP/1 server closed the body as the answer's first bytes went out: the second
// read failed, the transport dropped its connection and the answer was cut off. testkit.HoldBodyEnd makes that order
// certain: before the fix each case here failed. Each case runs through the handler the hub's listeners (or its peer
// server) serve, so every wrapper between the server and the proxy is in the way: one that hid full duplex from
// http.ResponseController (a missing Unwrap) turns the cases through it red. The extension's own proxy in the manager
// is extmgr's TestRelayedBodyOutlivesTheAnswer.
func TestHubRelayedBodyOutlivesTheAnswer(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "stream.sock")
	startStreamingExtension(t, sock)
	center := startVoiceMeshHub(t, hubB, "Center", nil, nil, sock)
	member := startVoiceMeshHub(t, hubA, "Member", nil, nil, "")
	memberTok, _ := member.deviceToken(t, roleFull)
	joinHubs(t, member.testHub, center.testHub)
	member.waitCenter(t, hubB)
	center.waitCenter(t, hubB)
	centerTok, _ := center.deviceToken(t, roleFull)
	waitLocalVoiceReady(t, center, centerTok)
	eventually(t, 15*time.Second, "member token handed over to center", func() bool {
		st, _ := center.do(t, http.MethodGet, "/api/v1/machines", memberTok, "")
		return st == http.StatusOK
	})
	// The center's side of the mesh: the handler the peer server serves the streams other hubs open with (peer_http.go).
	peerHeld := httptest.NewServer(testkit.HoldBodyEnd(http.HandlerFunc(center.h.servePeerHTTP)))
	t.Cleanup(peerHeld.Close)
	fromMember := map[string]string{hdrPeerTTL: strconv.Itoa(meshTTL), hdrPeerSource: "lan 127.0.0.1 tls"}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	t.Cleanup(client.CloseIdleConnections)

	type relayCase struct {
		name, base, token, path string
		body                    int
		header                  map[string]string
	}
	var cases []relayCase
	for _, public := range []bool{true, false} {
		where := map[bool]string{true: " (public)", false: " (this computer)"}[public]
		memberHeld, centerHeld := heldServer(t, member, public), heldServer(t, center, public)
		cases = append(cases,
			// memberForward → meshForwardTo (peer_http.go): the mesh's proxy streams every body.
			relayCase{"a member passes a request on to its center" + where, memberHeld.URL, memberTok, "/api/v1/extensions/voice/stream", 64, nil},
			// serveMemberVoiceRoute (voice_fallback.go) keeps /speak bodies up to voiceSpeakBodyLimit; a larger one streams.
			relayCase{"a member passes a large /speak on to its center" + where, memberHeld.URL, memberTok, "/api/v1/extensions/voice/speak", voiceSpeakBodyLimit + 1, nil},
			// relayTo (extensions_link.go) keeps bodies up to relayRetryBodyLimit for a retry; a larger one streams.
			relayCase{"a hub relays a large body to its manager" + where, centerHeld.URL, centerTok, "/api/v1/extensions/voice/stream", relayRetryBodyLimit + 1, nil})
	}
	// relayTo again, for a request a member passed on: through the center's peer chain, not its listeners'.
	cases = append(cases, relayCase{"a center relays a large body a member passed on", peerHeld.URL, centerTok,
		"/api/v1/extensions/voice/stream", relayRetryBodyLimit + 1, fromMember})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for i := range 2 {
				req, _ := http.NewRequest(http.MethodPost, c.base+c.path, bytes.NewReader(bytes.Repeat([]byte{'x'}, c.body)))
				req.Header = http.Header{"Authorization": {"Bearer " + c.token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
				for k, v := range c.header {
					req.Header.Set(k, v)
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
				b, err := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, heldAnswer()) {
					t.Fatalf("request %d: %d, %d of %d bytes, %v", i, res.StatusCode, len(b), heldAnswerSize, err)
				}
			}
		})
	}
}
