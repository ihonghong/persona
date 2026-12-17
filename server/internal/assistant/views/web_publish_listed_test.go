package views

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type webPublishViewsHost struct {
	onStore
	assistantID string
	guest       bool
	guestErr    error
	outward     bool
	pageRoutine bool
}

func (h webPublishViewsHost) AssistantID() string { return h.assistantID }
func (h webPublishViewsHost) DashboardsSetting(context.Context) bool {
	return false
}
func (h webPublishViewsHost) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, h.guest, h.guestErr
}
func (h webPublishViewsHost) OutwardReader(context.Context, string, string) bool {
	return h.outward
}
func (h webPublishViewsHost) PageRoutineOf(context.Context, string, string) (string, string, bool, error) {
	if h.pageRoutine {
		return "rt_dash", "pg_dash", true, nil
	}
	return "", "", false, nil
}
func (h webPublishViewsHost) PageRoutineGrant(context.Context, string, string, string, string, string, string, bool) (*db.AssistantPageRow, string, string, string, error) {
	return nil, "", "", "", errors.New("denied")
}
func (h webPublishViewsHost) SameMachine(a, b string) bool { return a == b }

func hasToolNamed(tools []proto.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name })
}

func TestPageToolListedFiltersWebPublishForExcludedConversations(t *testing.T) {
	baseTools := []proto.Tool{
		{Name: "kb_search"},
		{Name: assistantwire.ArtifactToolName},
	}

	cases := []struct {
		name        string
		machine     string
		session     string
		assistantID string
		guest       bool
		guestErr    error
		outward     bool
		pageRoutine bool
		wantListed  bool
	}{
		{
			name:        "ordinary owner chat keeps web_publish",
			machine:     "mac-1",
			session:     "conv-1",
			assistantID: assistantwire.AssistantID,
			wantListed:  true,
		},
		{
			name:        "meeting or group guest hides web_publish",
			machine:     "mac-1",
			session:     "conv-guest",
			assistantID: assistantwire.AssistantID,
			guest:       true,
			wantListed:  false,
		},
		{
			name:        "guest lookup failure fails closed",
			machine:     "mac-1",
			session:     "conv-guest-err",
			assistantID: assistantwire.AssistantID,
			guestErr:    errors.New("db offline"),
			wantListed:  false,
		},
		{
			name:        "outward reader (Inbox AI twin, Lark /agent, extension) hides web_publish",
			machine:     "mac-1",
			session:     "conv-outward",
			assistantID: assistantwire.AssistantID,
			outward:     true,
			wantListed:  false,
		},
		{
			name:        "dashboard routine hides web_publish",
			machine:     "mac-1",
			session:     "conv-page-rt",
			assistantID: assistantwire.AssistantID,
			pageRoutine: true,
			wantListed:  false,
		},
		{
			name:        "non-builtin manager hides web_publish",
			machine:     "mac-1",
			session:     "conv-ext-mgr",
			assistantID: "custom-manager",
			wantListed:  false,
		},
		{
			name:        "missing session hides web_publish",
			machine:     "mac-1",
			session:     "",
			assistantID: assistantwire.AssistantID,
			wantListed:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			st := &fakeViewsStore{}
			c := New(webPublishViewsHost{
				onStore:     onStore{fakeHub: f, store: st},
				assistantID: tc.assistantID,
				guest:       tc.guest,
				guestErr:    tc.guestErr,
				outward:     tc.outward,
				pageRoutine: tc.pageRoutine,
			})
			got := c.PageToolListed(context.Background(), tc.machine, tc.session, baseTools)
			if hasToolNamed(got, assistantwire.ArtifactToolName) != tc.wantListed {
				t.Fatalf("web_publish listed=%v, want %v (tools=%v)", hasToolNamed(got, assistantwire.ArtifactToolName), tc.wantListed, got)
			}
		})
	}
}

func TestReadViewHTMLExtractsHTMLAndChecksVersionAndOwnership(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &fakeViewsStore{}
	now := time.Now().UTC()
	_ = st.CreateAssistantView(context.Background(), db.AssistantViewRow{
		ID:           "view_chart01",
		Conversation: "conv-1",
		MachineID:    "mac-1",
		Version:      2,
		View:         json.RawMessage(`{"title":"Revenue Chart","fallback":"chart","sections":[{"items":[{"type":"html","key":"main","html":"<div id=\"app\">Hello</div>"}]}]}`),
		CreatedAt:    now,
		UpdatedAt:    now,
	}, db.FeedRow{})
	_ = st.CreateAssistantView(context.Background(), db.AssistantViewRow{
		ID:           "view_nohtml",
		Conversation: "conv-1",
		MachineID:    "mac-1",
		Version:      1,
		View:         json.RawMessage(`{"title":"Text Only","fallback":"text","sections":[{"items":[{"type":"text","key":"t","text":"plain"}]}]}`),
		CreatedAt:    now,
		UpdatedAt:    now,
	}, db.FeedRow{})

	c := New(webPublishViewsHost{
		onStore:     onStore{fakeHub: f, store: st},
		assistantID: assistantwire.AssistantID,
	})

	htmlDoc, title, err := c.ReadViewHTML(context.Background(), "mac-1", "conv-1", "view_chart01", 2)
	if err != nil {
		t.Fatalf("ReadViewHTML: %v", err)
	}
	if title != "Revenue Chart" {
		t.Fatalf("title = %q, want Revenue Chart", title)
	}
	if !strings.Contains(htmlDoc, `<div id="app">Hello</div>`) {
		t.Fatalf("html = %q, missing expected html body", htmlDoc)
	}

	if _, _, err := c.ReadViewHTML(context.Background(), "mac-1", "conv-1", "view_chart01", 1); err == nil {
		t.Fatal("expected version mismatch error")
	}
	if _, _, err := c.ReadViewHTML(context.Background(), "mac-other", "conv-1", "view_chart01", 2); err == nil {
		t.Fatal("expected machine mismatch error")
	}
	if _, _, err := c.ReadViewHTML(context.Background(), "mac-1", "conv-other", "view_chart01", 2); err == nil {
		t.Fatal("expected conversation mismatch error")
	}
	if _, _, err := c.ReadViewHTML(context.Background(), "mac-1", "conv-1", "view_nohtml", 1); err == nil {
		t.Fatal("expected error for view without html component")
	}
}
