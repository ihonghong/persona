package agentnaming

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexTitleStalledWriteDoesNotBlockOrReorder(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var names []string
	base.HandleCalls(func(ctx context.Context, device, method string, params any) (any, error) {
		p := params.(map[string]any)
		if device != "mac" || method != assistantwire.DeviceAssistantCodexTitle || p["session_id"] != "scoped" {
			t.Errorf("wrong target: %s %s %v", device, method, p)
		}
		names = append(names, p["title"].(string))
		if len(names) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				t.Error("title write blocked a caller")
			}
			return nil, errors.New("unsupported naming method")
		}
		return nil, nil
	})
	q := c.NewCodexTitle(proto.Session{MachineID: "mac", SessionID: "scoped"}, "### Plan a walk", false, false, func() bool { return false })
	q.Start()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no provisional title")
	}
	q.Update("Auto title", true)
	q.Update("My A/B plan", false)
	unblock()
	c.NamingPasses().Wait()
	if !slices.Equal(names, []string{"Plan a walk", "My A/B plan"}) {
		t.Fatalf("unexpected names: %q", names)
	}
}

func TestCodexTitleSources(t *testing.T) {
	for _, tc := range []struct {
		name, text              string
		blocked, public, images bool
		want                    []string
	}{
		{name: "empty start", want: []string{"Saved title"}},
		{name: "image", images: true, want: []string{"Persona", "Saved title"}},
		{name: "link", text: "https://example.com/secret", want: []string{"Persona", "Saved title"}},
		{name: "context fragment", text: "<persona-context>partial", want: []string{"Persona", "Saved title"}},
		{name: "blocked", text: "Sensitive", blocked: true, want: []string{"Persona"}},
		{name: "public", text: "External", public: true, want: []string{"Persona"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, names := codexTitleRecorder(t)
			q := c.NewCodexTitle(proto.Session{MachineID: "mac", SessionID: "new"}, tc.text, tc.images, tc.public, func() bool { return tc.blocked })
			q.Start()
			c.NamingPasses().Wait()
			q.Update("Discussion | https://exampl", true)
			c.NamingPasses().Wait()
			q.Update("Saved title", true)
			if got := names(); !slices.Equal(got, tc.want) {
				t.Fatalf("names = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCodexTitleFixedNames(t *testing.T) {
	sess := proto.Session{MachineID: "mac", SessionID: "new"}
	c, names := codexTitleRecorder(t)
	c.NameCodex(sess, "Persona")
	c.NamingPasses().Wait()
	c.NameCodexTask(sess, "Weekly report / sales", true, false)
	c.NamingPasses().Wait()
	c.NameCodexTask(sess, "Private task", true, true)
	if got := names(); !slices.Equal(got, []string{"Persona", "Weekly report / sales", "Persona"}) {
		t.Fatalf("names = %q", got)
	}
}

func codexTitleRecorder(t *testing.T) (*Component, func() []string) {
	t.Helper()
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	var names []string
	base.HandleCalls(func(_ context.Context, _ string, _ string, params any) (any, error) {
		names = append(names, params.(map[string]any)["title"].(string))
		return nil, nil
	})
	return c, func() []string { c.NamingPasses().Wait(); return names }
}
