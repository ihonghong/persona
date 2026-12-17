package hub

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestTaskOfferDiscoveryRelay(t *testing.T) {
	const path = "/api/v1/extensions/-/discover?q=example&kind=tool&client=ios"
	hub, extensions, server := relayTestHubServing(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.RequestURI() != path || request.Header.Get(extwire.HeaderRole) != roleFull {
			t.Errorf("unexpected discovery relay: %s %s (%s)", request.Method, request.URL, request.Header.Get(extwire.HeaderRole))
		}
		writeJSON(writer, extwire.TaskOffers{Offers: []extwire.TaskOffer{{ID: "example", InstallState: extwire.OfferAvailable}}})
	}))
	_, phone := relayDevice(t, server, hub.cfg.Token, "Phone", "phone")
	if code, result := call(t, server.Config.Handler, http.MethodGet, path, phone, ""); code != http.StatusOK || result["offers"] == nil {
		t.Fatalf("full device: %d %v", code, result)
	}
	token := extensions.issue("caller", "Caller", []string{"market.refresh_own"})
	if code, _ := call(t, server.Config.Handler, http.MethodGet, path, token, ""); code != http.StatusForbidden {
		t.Fatalf("extension token got %d", code)
	}
}

func TestExtensionUIPlatformIsRelayedToTheManager(t *testing.T) {
	h, _, _, srv := relayTestHub(t)
	for _, tc := range []struct{ path, client, want string }{
		{"/api/v1/extensions/-/ui", "desktop/1", "web"},
		{"/api/v1/extensions/-/ui?platform=ios", "android/1", "ios"},
		{"/api/v1/plugins/-/ui", "macos-app/1", "mac"},
		{"/api/v1/extensions/-/ui", "", ""},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		r.Header.Set(extwire.HeaderClient, tc.client)
		r.Header.Set(extwire.HeaderUIPlatform, "untrusted")
		r.Header.Add(extwire.HeaderUICapabilities, "future")
		r.Header.Add(extwire.HeaderUICapabilities, "web_bundle, future")
		r.Header.Set("Connection", extwire.HeaderUICapabilities)
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var headers map[string]string
		decodeErr := json.NewDecoder(res.Body).Decode(&headers)
		res.Body.Close()
		got := headers[http.CanonicalHeaderKey(extwire.HeaderUIPlatform)]
		if caps := headers[http.CanonicalHeaderKey(extwire.HeaderUICapabilities)]; caps != "web_bundle" {
			t.Errorf("%s: capabilities not normalized on relay: %q", tc.path, caps)
		}
		if res.StatusCode != http.StatusOK || decodeErr != nil || got != tc.want {
			t.Errorf("%s from %q -> %d, platform %q, want %q (%v)", tc.path, tc.client, res.StatusCode, got, tc.want, decodeErr)
		}
	}
}

func TestExtensionUIKeptAnswersByPlatform(t *testing.T) {
	h := newTestHub(t)
	const manager = "fixture-manager"
	const path = "/api/v1/extensions/-/ui?placement=nav_page"
	request := func(path, client string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		return r.WithContext(context.WithValue(r.Context(), requestClientKey{}, parseRequestClient(client)))
	}

	h.ext.kept = map[string]keptAnswer{}
	for client, body := range map[string]string{
		"":            "unfiltered",
		"ios-app/1":   "iOS",
		"macos-app/1": "Mac",
		"web/1":       "Web",
	} {
		r := request(path, client)
		h.ext.kept[keptAnswerKey(r, manager, relayedUIPlatform(r), "")] = keptAnswer{body: []byte(body)}
	}
	override := path + "&platform=ios"
	r := request(override, "web/1")
	h.ext.kept[keptAnswerKey(r, manager, relayedUIPlatform(r), "")] = keptAnswer{body: []byte("explicit iOS")}
	h.ext.kept[keptAnswerKey(r, manager, "ios", extwire.UIWebBundle)] = keptAnswer{body: []byte("custom")}
	h.ext.kept[keptAnswerKey(r, manager, "ios", extwire.UINone)] = keptAnswer{body: []byte("standard")}
	for caps, expected := range map[string]string{"future, web_bundle": "custom", "none": "standard", "unknown": "standard", "": "standard"} {
		req := request(override, "desktop/1")
		req.Header.Set(extwire.HeaderUICapabilities, caps)
		reply := httptest.NewRecorder()
		h.relayTo(reply, req, false, manager)
		if reply.Code != http.StatusOK || reply.Body.String() != expected {
			t.Errorf("capabilities %q: got %d %s, want %s", caps, reply.Code, reply.Body, expected)
		}
	}
	for _, tc := range []struct {
		path, client, want string
		status             int
	}{
		{path, "", "unfiltered", http.StatusOK},
		{path, "ios-app/2", "iOS", http.StatusOK},
		{path, "watchos-widget/2", "iOS", http.StatusOK},
		{path, "macos-app/2", "Mac", http.StatusOK},
		{path, "desktop/1", "Web", http.StatusOK},
		{path, "android/1", "assistant_offline", http.StatusServiceUnavailable},
		{path, "unknown/1", "unfiltered", http.StatusOK},
		{override, "desktop/1", "explicit iOS", http.StatusOK},
		{override, "android/1", "explicit iOS", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		h.relayTo(w, request(tc.path, tc.client), false, manager)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s from %q -> %d %q, want %d %q", tc.path, tc.client, w.Code, w.Body, tc.status, tc.want)
		}
	}
}

func TestKeptRoutePrimedThroughGzipServesValidOfflineResponses(t *testing.T) {
	payload, err := json.Marshal(map[string]any{
		"items": []string{strings.Repeat("kept-ui-entry-", 128)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) < gzipMinSize {
		t.Fatalf("fixture payload too small for gzip threshold: %d < %d", len(payload), gzipMinSize)
	}

	for _, tc := range []struct {
		name         string
		wrapGzip     bool
		upstreamGzip bool
	}{
		{name: "upstream_gzip_via_routes", wrapGzip: false, upstreamGzip: true},
		{name: "gzip_writer_over_kept_recorder", wrapGzip: true, upstreamGzip: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Vary", "Accept-Language")
				if tc.upstreamGzip && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
					w.Header().Set("Content-Encoding", "gzip")
					w.WriteHeader(http.StatusOK)
					gz := gzip.NewWriter(w)
					_, _ = gz.Write(payload)
					_ = gz.Close()
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			})
			h, _, srv := relayTestHubServing(t, handler)
			targetURL := srv.URL + "/api/v1/extensions/-/ui"
			if tc.wrapGzip {
				// Exercise keptRecorder directly beneath gzipResponses + logRequests (as any non-longLived route sees).
				wrapped := gzipResponses(h.logf, logRequests(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r2 := r.Clone(r.Context())
					r2.URL.Path = "/api/v1/extensions/-/ui"
					h.relayTo(w, r2, false, devicesOwner)
				})))
				gzSrv := httptest.NewServer(wrapped)
				t.Cleanup(gzSrv.Close)
				targetURL = gzSrv.URL + "/kept-probe"
			}
			rawClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
			t.Cleanup(rawClient.CloseIdleConnections)

			fetch := func(acceptEncoding string) (*http.Response, []byte) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
				if acceptEncoding != "" {
					req.Header.Set("Accept-Encoding", acceptEncoding)
				}
				res, err := rawClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				return res, body
			}

			decode := func(res *http.Response, raw []byte) []byte {
				t.Helper()
				if res.Header.Get("Content-Encoding") == "gzip" {
					gr, err := gzip.NewReader(strings.NewReader(string(raw)))
					if err != nil {
						t.Fatalf("Content-Encoding=gzip with invalid gzip body: %v", err)
					}
					decoded, err := io.ReadAll(gr)
					_ = gr.Close()
					if err != nil {
						t.Fatalf("gunzip body: %v", err)
					}
					return decoded
				}
				return raw
			}

			// 1. Prime kept cache online with a gzip-capable client.
			res, raw := fetch("gzip")
			if res.StatusCode != http.StatusOK {
				t.Fatalf("online status = %d", res.StatusCode)
			}
			onlineReqID := res.Header.Get("X-Request-Id")
			if got := decode(res, raw); string(got) != string(payload) {
				t.Fatalf("online decoded mismatch: len=%d want=%d", len(got), len(payload))
			}

			// 2. Take the manager offline so subsequent requests are served from writeKept.
			h.bus.mu.Lock()
			delete(h.bus.current, devicesOwner)
			h.bus.mu.Unlock()

			// 3. Offline identity client must receive plain JSON without Content-Encoding: gzip.
			resID, rawID := fetch("identity")
			if resID.StatusCode != http.StatusOK {
				t.Fatalf("offline identity status = %d", resID.StatusCode)
			}
			if ce := resID.Header.Get("Content-Encoding"); ce != "" {
				t.Fatalf("offline identity got unexpected Content-Encoding %q", ce)
			}
			if string(rawID) != string(payload) {
				t.Fatalf("offline identity body mismatch: len=%d want=%d", len(rawID), len(payload))
			}
			if got := resID.Header.Get("X-Request-Id"); got == "" || got == onlineReqID {
				t.Fatalf("offline identity X-Request-Id = %q, must not reuse online %q", got, onlineReqID)
			}

			// 4. Offline gzip client must receive valid gzip/plain JSON and a fresh X-Request-Id.
			resGzip, rawGzip := fetch("gzip")
			if resGzip.StatusCode != http.StatusOK {
				t.Fatalf("offline gzip status = %d", resGzip.StatusCode)
			}
			if got := decode(resGzip, rawGzip); string(got) != string(payload) {
				t.Fatalf("offline gzip decoded mismatch: len=%d want=%d", len(got), len(payload))
			}
			if got := resGzip.Header.Get("X-Request-Id"); got == "" || got == onlineReqID {
				t.Fatalf("offline gzip X-Request-Id = %q, must not reuse online %q", got, onlineReqID)
			}

			// 5. Concurrent offline gzip and identity reads must not race on cached header slices.
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					enc := "gzip"
					if i%2 == 1 {
						enc = "identity"
					}
					r, b := fetch(enc)
					if r.StatusCode != http.StatusOK {
						t.Errorf("concurrent %s status = %d", enc, r.StatusCode)
						return
					}
					if enc == "identity" && r.Header.Get("Content-Encoding") != "" {
						t.Errorf("concurrent identity got Content-Encoding=%q", r.Header.Get("Content-Encoding"))
						return
					}
					if string(decode(r, b)) != string(payload) {
						t.Errorf("concurrent %s body mismatch", enc)
					}
				}(i)
			}
			wg.Wait()
		})
	}
}
