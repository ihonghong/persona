package codexdesktop

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

func TestWindowsQueuePackage(t *testing.T) {
	const family = "OpenAI.Codex_test"
	for _, tt := range []struct {
		handler, running string
		want             bool
	}{
		{"openai.codex_test!App", family, true},
		{"", family, false},
		{family + "!", family, false},
		{family + "!App", "OpenAI.Codex_other", false},
		{"Other_test!App", "Other_test", false},
	} {
		if codexQueuePackageMatches(tt.handler, tt.running) != tt.want {
			t.Errorf("handler %q, running %q: want %t", tt.handler, tt.running, tt.want)
		}
	}
}

// The pipe is seen from the namespace's listing, without connecting: a check that opened it would take one of the
// App's instances (os.Stat does, through CreateFile).
func TestCodexPipeUpDoesNotConnect(t *testing.T) {
	var probe PipeProbe
	name := fmt.Sprintf(`\\.\pipe\persona-test-queue-%d`, os.Getpid())
	if probe.Up(name) {
		t.Fatal("a pipe nobody serves is up")
	}
	l, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			c.Close()
			accepted <- struct{}{}
		}
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	// A fresh probe bypasses the cached negative lookup while the listener starts.
	for !new(PipeProbe).Up(name) {
		select {
		case <-deadline.C:
			t.Fatal("the pipe is not seen")
		case <-tick.C:
		}
	}
	select {
	case <-accepted:
		t.Fatal("seeing the pipe connected to it")
	case <-time.After(500 * time.Millisecond):
	}
}
