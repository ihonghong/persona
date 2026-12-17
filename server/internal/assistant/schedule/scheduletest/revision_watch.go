package scheduletest

import (
	"testing"
	"time"
)

// RevisionWatch drives one revision-aware discovery call through its wait, wake and result boundaries.
type RevisionWatch struct {
	t        *testing.T
	discover func(string) map[string]any
	Events   chan string
	result   chan map[string]any
}

func NewRevisionWatch(t *testing.T, discover func(string) map[string]any) *RevisionWatch {
	t.Helper()
	return &RevisionWatch{t: t, discover: discover, Events: make(chan string, 16)}
}

func (w *RevisionWatch) Start(revision string) {
	w.t.Helper()
	w.result = make(chan map[string]any, 1)
	go func() { w.result <- w.discover(revision) }()
	select {
	case event := <-w.Events:
		if event != "wait" {
			w.t.Fatalf("watch event = %q", event)
		}
	case <-time.After(5 * time.Second):
		w.t.Fatal("same-revision watch did not register")
	}
}

func (w *RevisionWatch) Await() map[string]any {
	w.t.Helper()
	select {
	case out := <-w.result:
		return out
	case <-time.After(5 * time.Second):
		w.t.Fatal("grant transition did not wake discovery watch")
		return nil
	}
}

func (w *RevisionWatch) Drain() {
	for {
		select {
		case <-w.Events:
		default:
			return
		}
	}
}

func ChangedRevision(t *testing.T, out map[string]any, previous string) string {
	t.Helper()
	revision, _ := out["revision"].(string)
	if revision == "" || revision == previous {
		t.Fatalf("revision did not rotate from %q: %+v", previous, out)
	}
	return revision
}
