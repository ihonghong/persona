package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

const deferredPath = "/api/v1/assistant/conversations?defer_start=" + op

type admissionStore struct {
	platformtest.MemStore
	platformtest.InteractiveQueue
}

func admissionManager(st assistant.Store, send func()) *assistant.Service {
	h := peer{Node: grouptest.Inventory("first"), respond: func(p assistant.DeviceCall) (string, error) {
		if p.Method == assistantwire.DeviceAssistantSend {
			send()
			return `{"session_id":"started"}`, nil
		}
		return `{"ok":false}`, nil
	}}
	return assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
}

func turnRequest(t *testing.T, s *assistant.Service, method, path, body string, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	if w.Code != want {
		t.Fatalf("%s: %d want %d: %s", path, w.Code, want, w.Body)
	}
	return w.Body.String()
}

func TestInteractiveTurnLegacyStartWaitsForRuntime(t *testing.T) {
	const delay = 200 * time.Millisecond
	s := admissionManager(new(admissionStore), func() { <-time.After(delay) })
	start := time.Now()
	turnRequest(t, s, http.MethodPost, "/api/v1/assistant/conversations", prompt, http.StatusOK)
	elapsed := time.Since(start)
	t.Logf("simulated launcher delay %v, synchronous response in %v", delay, elapsed)
	if elapsed < delay {
		t.Fatalf("legacy start answered after %v", elapsed)
	}
}

func TestInteractiveTurnAdmissionAndReplayWhileStarting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	st := new(admissionStore)
	entered, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	s := admissionManager(st, func() {
		if sends.Add(1) == 1 {
			close(entered)
		}
		<-release
	})
	admit := func() string {
		t.Helper()
		body := turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusAccepted)
		if !strings.Contains(body, `"operation_id":"`+op+`"`) {
			t.Fatalf("receipt %s", body)
		}
		return body
	}
	start := time.Now()
	receipt := admit()
	admitted := time.Since(start)
	if !strings.Contains(receipt, `"state":"queued"`) || strings.Contains(receipt, `"session":`) {
		t.Fatalf("receipt %s", receipt)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("accepted turn did not reach runtime")
	}
	if body := admit(); !strings.Contains(body, `"state":"running"`) {
		t.Fatalf("in flight: %s", body)
	}
	if another, err := st.ClaimAssistantTurn(ctx); err != nil || another != nil {
		t.Fatalf("duplicate claim %+v %v", another, err)
	}
	turnRequest(t, s, http.MethodPost, deferredPath, `{"prompt":"Other words"}`, http.StatusConflict)
	unblock()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		body := turnRequest(t, s, http.MethodGet, "/api/v1/assistant/turns/"+op, "", http.StatusOK)
		if strings.Contains(body, `"state":"done"`) && strings.Contains(body, `"session_id":"started"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not settled: %s", body)
		}
		<-poll.C
	}
	if sends.Load() != 1 {
		t.Fatalf("sends=%d", sends.Load())
	}
	t.Logf("admitted in %v, completed after release in %v total", admitted, time.Since(start))
}

func TestInteractiveTurnStoreFailureDoesNotStart(t *testing.T) {
	st := new(admissionStore)
	st.Reject = true
	var sends atomic.Int32
	s := admissionManager(st, func() { sends.Add(1) })
	turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusServiceUnavailable)
	if sends.Load() != 0 {
		t.Fatal("uncommitted admission started")
	}
}

func TestDeferredStartRequiresQueue(t *testing.T) {
	s := admissionManager(new(platformtest.MemStore), func() { t.Error("deferred start ran synchronously") })
	turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusServiceUnavailable)
}
