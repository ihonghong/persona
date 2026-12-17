package nodekit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// CodexError adds the app-server diagnostic to the wire error.
type CodexError nodeproto.CodexError

func (e *CodexError) Error() string { return fmt.Sprintf("codex: %s (%d)", e.Message, e.Code) }

// IsCodexArchivedError reports whether err is a Codex app-server JSON-RPC error indicating that the target thread
// is archived and must be unarchived before thread/resume can succeed.
func IsCodexArchivedError(err error) bool {
	var ce *CodexError
	if !errors.As(err, &ce) {
		return false
	}
	msg := strings.ToLower(ce.Message)
	if !strings.Contains(msg, "archived") || strings.Contains(msg, "not archived") {
		return false
	}
	return ce.Code == -32600 ||
		strings.Contains(msg, "is archived") ||
		strings.Contains(msg, "thread archived") ||
		strings.Contains(msg, "session archived")
}

// CodexThreadTitle belongs to one live app-server connection. A scoped Persona session ID
// is never passed to Codex. No ownership state survives a resume.
type CodexThreadTitle struct {
	raw  string
	call func(context.Context, string, any, any) error
	mu   sync.Mutex
	last string
}

func NewCodexThreadTitle(raw string, call func(context.Context, string, any, any) error) *CodexThreadTitle {
	return &CodexThreadTitle{raw: raw, call: call}
}

// NameCodexThread serializes only naming on the creating connection. The reader and turn delivery
// stay free while Codex answers. Lookup uses the admitted session ID, never the native thread ID.
func NameCodexThread(ctx context.Context, id, title string, lookup func(string) *CodexThreadTitle, check func() error) error {
	t := lookup(id)
	if t == nil || t.raw == "" {
		return nil
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("a title is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t.mu.Lock()
	defer t.mu.Unlock()
	var res struct {
		Thread struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"thread"`
	}
	if err := t.call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": false}, &res); err != nil {
		return err
	}
	if res.Thread.ID != t.raw || res.Thread.Name != t.last || res.Thread.Name == title {
		return nil // do not overwrite an existing name or a later edit in a different client
	}
	// The original session or its route may have been replaced while waiting for the read.
	if lookup(id) != t {
		return context.Canceled
	}
	if err := check(); err != nil {
		return err
	}
	if err := t.call(ctx, "thread/name/set", map[string]any{"threadId": t.raw, "name": title}, nil); err != nil {
		return err
	}
	t.last = title
	return nil
}
