package hub

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/compat"
)

func TestTrafficFastRequestsAndPrivacy(t *testing.T) {
	var output bytes.Buffer
	h := &Hub{logger: log.New(&output, "", 0), apiMux: http.NewServeMux()}
	h.apiMux.HandleFunc("GET /api/v1/sessions/{machine}/{session}/items", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("private response text")) })
	defer h.flushTraffic(time.Now(), true)
	for i := 0; i < 100; i++ {
		r := httptest.NewRequest("GET", "/api/v1/sessions/private-machine/private-session/items?token=secret-token", nil)
		r = r.WithContext(context.WithValue(r.Context(), requestClientKey{}, requestClient{Platform: "ios", Version: "private-version"}))
		h.observeClientRequest(h.apiMux, httptest.NewRecorder(), r, principal{ID: "private-credential", Name: "private-name", Role: roleFull})
	}
	h.flushTraffic(time.Now(), true)
	text := output.String()
	for _, secret := range []string{"private-machine", "private-session", "secret-token", "private-credential", "private-name", "private-version", "private response text"} {
		requireThat(t, !strings.Contains(text, secret), "private data %q entered telemetry", secret)
	}
	if !strings.Contains(text, "action=started status=0 count=100") || !strings.Contains(text, "action=completed status=200 count=100 body_bytes=2100 max_body_bytes=21") {
		t.Fatalf("fast success requests or response bytes missing: %s", text)
	}
	t.Log("fast HTTP requests: old slow/error log=0, new started/completed counters=100; uncompressed body bytes=2100")
}

func TestTrafficFlushBoundariesAndConcurrency(t *testing.T) {
	h, output := trafficTestLog()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Go(func() {
			for n := 0; n < 100; n++ {
				h.recordTraffic(trafficKey{minute: base, identity: "test", route: "GET /test", event: "http", action: "started"}, 0, 0)
			}
		})
	}
	workers.Wait()
	h.flushTraffic(base.Add(30*time.Second), false)
	requireThat(t, output.Len() == 0, "current minute flushed before completion")
	h.flushTraffic(base.Add(time.Minute), true)
	if !strings.Contains(output.String(), "count=800") {
		t.Fatal(output.String())
	}
	h.recordTraffic(trafficKey{minute: base}, 0, 0)
	requireThat(t, len(h.traffic.rows) == 0 && h.traffic.timer == nil, "stopped collector restarted")
}

func TestTrafficBoundedCardinality(t *testing.T) {
	h, output := trafficTestLog()
	defer h.flushTraffic(time.Now(), true)
	now := time.Now()
	for i := 0; i < trafficMaxBuckets+100; i++ {
		h.recordTraffic(trafficKey{minute: now, identity: fmt.Sprint(i)}, 0, 0)
	}
	if len(h.traffic.rows) != trafficMaxBuckets+1 {
		t.Fatalf("bucket count=%d", len(h.traffic.rows))
	}
	h.flushTraffic(time.Now(), true)
	requireThat(t, strings.Contains(output.String(), "identity=overflow") && strings.Contains(output.String(), "count=100"), "overflow lost counts")
}

func TestTrafficStreamingWriter(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusSwitchingProtocols} {
		w := &trafficWriter{ResponseWriter: httptest.NewRecorder()}
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(status)
		if w.status != status {
			t.Fatalf("status=%d, want %d", w.status, status)
		}
		requireNoError(t, w.FlushError())
		requireThat(t, w.Unwrap() != nil, "underlying writer inaccessible")
	}
}

func TestTrafficAttribution(t *testing.T) {
	for _, tc := range []struct {
		name, ua, kind, client, source, platform, surface, platformBasis, sourceBasis string
	}{
		{"legacy ios", "Sample/1 CFNetwork/1490 Darwin/25", "phone", "", "", "ios", "app", "native-credential", "native-default"},
		{"widget ua", "SampleWidget/1 CFNetwork/1490 Darwin/25", "phone", "", "", "ios", "widget", "native-credential", "user-agent"},
		{"activity ua", "SampleLiveActivity/1 CFNetwork/1490 Darwin/25", "phone", "", "", "ios", "liveactivity", "native-credential", "user-agent"},
		{"android", "Dalvik/2.1.0 (Linux; Android 16)", "phone", "", "", "android", "app", "user-agent", "native-default"},
		{"okhttp", "okhttp/5.0", "other", "", "", "android", "app", "user-agent", "native-default"},
		{"browser android", "Mozilla/5.0 (Linux; Android 16) Chrome/140", "phone", "", "", "web", "app", "user-agent", "browser"},
		{"browser ios", "Mozilla/5.0 (iPhone) Version/26 Safari/605", "phone", "", "", "web", "app", "user-agent", "browser"},
		{"harmony", "", "phone", "harmony/1.0.0", "app", "harmony", "app", "client-header", "source-header"},
		{"explicit app", "Mozilla/5.0 (iPhone)", "phone", "ios/1", "app", "ios", "app", "client-header", "source-header"},
		{"explicit widget", "CFNetwork/1 Darwin/1", "phone", "ios-widget/1", "", "ios", "widget", "client-header", "client-header"},
		{"explicit activity", "CFNetwork/1 Darwin/1", "phone", "ios/1", "liveactivity", "ios", "liveactivity", "client-header", "source-header"},
		{"watch", "Sample/1 CFNetwork/1 Darwin/1", "watch", "", "", "watchos", "app", "native-credential", "native-default"},
		{"mac", "Sample/1 CFNetwork/1 Darwin/1", "other", "", "", "macos", "app", "native-credential", "native-default"},
		{"curl", "curl/8.0", "phone", "", "", "unknown", "diagnostic", "unknown", "user-agent"},
		{"python", "Python-urllib/3.11", "phone", "", "", "unknown", "diagnostic", "unknown", "user-agent"},
		{"unidentified", "", "other", "", "", "unknown", "unknown", "unknown", "unknown"},
		{"oversized ua", strings.Repeat("widget", 200), "other", "", "", "unknown", "unknown", "unknown", "unknown"},
		{"malformed header", "curl/1", "phone", "ios/1\nprivate-token", "", "unknown", "diagnostic", "unknown", "user-agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/api/v1/todos", nil)
			r.Header.Set("User-Agent", tc.ua)
			r.Header.Set("X-Persona-Client", tc.client)
			r.Header.Set("X-Persona-Source", tc.source)
			a := (&Hub{}).requestTrafficAttribution(r, principal{Kind: tc.kind})
			want := trafficAttribution{tc.platform, tc.surface, tc.platformBasis, tc.sourceBasis}
			requireThat(t, a == want, "got %+v, want %+v", a, want)
		})
	}
}

func TestTrafficAttributionAliasesAndFallback(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/v1/todos", nil)
	r.Header.Set(compat.HeaderName("X-Persona-Client"), "android-widget/1")
	a := (&Hub{}).requestTrafficAttribution(r, principal{})
	if a.platform != "android" || a.source != "widget" {
		t.Fatal(a)
	}
	r.Header.Set("X-Persona-Client", "ios/1")
	a = (&Hub{}).requestTrafficAttribution(r, principal{})
	if a.platform != "unknown" {
		t.Fatal("ambiguous alias was trusted", a)
	}
	r.Header = nil
	h := &Hub{push: &Pusher{devices: map[string]Device{"test": {Kind: "iphone", CredentialID: "test", APNSToken: "fixture-only"}}}}
	a = h.requestTrafficAttribution(r, principal{ID: "test"})
	if a.platform != "ios" || a.platformBasis != "push-registration" || a.sourceBasis != "platform-default" {
		t.Fatal(a)
	}
	r.Header = map[string][]string{"User-Agent": {"Go-http-client/1.1"}}
	a = h.requestTrafficAttribution(r, principal{ID: "test"})
	if a.platform != "unknown" || a.source != "diagnostic" {
		t.Fatal("diagnostic inherited phone platform", a)
	}
}

func TestTrafficRealWebSocketUpgrade(t *testing.T) {
	h, output := trafficTestLog()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		_ = conn.Write(r.Context(), websocket.MessageText, []byte("test"))
		_, _, _ = conn.Read(r.Context())
	})
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.observeClientRequest(inner, w, r, principal{ID: "test-credential", Role: roleFull})
		close(done)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	requireNoError(t, err)
	_, body, err := conn.Read(ctx)
	requireThat(t, err == nil && string(body) == "test", "body=%q error=%v", body, err)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	h.flushTraffic(time.Now(), true)
	if !strings.Contains(output.String(), "event=websocket action=completed status=101 count=1") {
		t.Fatal(output.String())
	}
}

func TestTrafficSSEFlushPreserved(t *testing.T) {
	h, output := trafficTestLog()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = w.Write([]byte("data: test\n\n"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	})
	writer := httptest.NewRecorder()
	h.observeClientRequest(inner, writer, httptest.NewRequest("GET", "/api/v1/test-stream", nil), principal{ID: "test-credential", Role: roleAnswer})
	h.flushTraffic(time.Now(), true)
	if !writer.Flushed || !strings.Contains(output.String(), "event=sse action=completed status=200 count=1") {
		t.Fatal(output.String())
	}
}

func trafficTestLog() (*Hub, *bytes.Buffer) {
	output := new(bytes.Buffer)
	return &Hub{logger: log.New(output, "", 0)}, output
}
