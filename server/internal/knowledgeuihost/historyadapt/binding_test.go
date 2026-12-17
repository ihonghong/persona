package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/knowledge-history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeHost struct {
	knowledgeuihost.Host
	assets stoppedArchive
}
type stoppedArchive struct {
	assistantwire.KBHistoryAssets
	listed time.Time
	chats  []connectorwire.HistoryChat
}
type cachedPlan struct {
	assistantwire.KBHistoryPlan
	a stoppedArchive
}

func (h fakeHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return h.assets, nil
}
func (a stoppedArchive) ReadStop() (assistantwire.KBHistoryStop, bool) {
	return assistantwire.KBHistoryStop{By: "tool"}, true
}
func (a stoppedArchive) LoadPlan(string) (assistantwire.KBHistoryPlan, bool, error) {
	return cachedPlan{a: a}, true, nil
}
func (p cachedPlan) GeneratedAt() time.Time { return p.a.listed }
func (p cachedPlan) Chats() iter.Seq[connectorwire.HistoryChat] {
	return slices.Values(p.a.chats)
}

// While the import is stopped the selection page's chats are its plan's, cached, with what each is filed under, and
// the source is not asked (only the saved listing is read).
func TestChatsFromThePlanWhileStopped(t *testing.T) {
	data := t.TempDir()
	at := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	want := []connectorwire.HistoryChat{{ID: "d1", Name: "Direct One", Kind: "dm", Bot: true, Estimate: 7},
		{ID: "p1", Name: "Posts", Kind: "group", Collapsed: true, Source: "posts"}}
	chats, listed, cached, err := New(fakeHost{assets: stoppedArchive{listed: at, chats: want}}).Chats(t.Context(), data, "chat")
	if err != nil || !cached || !listed.Equal(at) || len(chats) != 2 || chats[0] != want[0] || chats[1] != want[1] {
		t.Fatalf("chats %+v listed %v cached %v err %v", chats, listed, cached, err)
	}
}

// Why Chats failed, as the selection page says it: no history, stopped (with why) or failed (with the error's code).
func TestChatsProblem(t *testing.T) {
	l := New(fakeHost{})
	if p, text := l.ChatsProblem(kbhistory.ErrUnavailable, i18n.Lang("en")); p != "no_history" || text != "" {
		t.Fatalf("unavailable: %s %q", p, text)
	}
	halt := kbhistory.HaltWhy(true, kbhistory.NewReason("asked"))
	if p, text := l.ChatsProblem(halt, i18n.Lang("en")); p != "stopped" || text != halt.ReasonText(catalog(i18n.En)) || text == "" {
		t.Fatalf("halt: %s %q", p, text)
	}
	other := errors.New("boom")
	if p, text := l.ChatsProblem(other, i18n.Lang("en")); p != "failed" || text != kbhistory.ErrCode(other) {
		t.Fatalf("other: %s %q", p, text)
	}
}

// A manager starting with an older status file must render the recorded
// tracks through its own catalogs, including the last slow request once.
type statusHost struct {
	knowledgeuihost.Host
	lang i18n.Lang
	data string
}
type statusArchive struct {
	assistantwire.KBHistoryAssets
	data string
}

func (h statusHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return statusArchive{data: h.data}, nil
}
func (h statusHost) Lang(context.Context) i18n.Lang        { return h.lang }
func (statusHost) Location(context.Context) *time.Location { return time.UTC }
func (statusHost) JobWake(string)                          {}
func (statusHost) HistorySettings(context.Context) *assistantwire.KBHistory {
	return &assistantwire.KBHistory{Enabled: true, Sources: []assistantwire.KBHistorySource{{Name: "chat"}}}
}
func (a statusArchive) DataDir() string                       { return a.data }
func (statusArchive) Indexed() bool                           { return false }
func (statusArchive) Selection() assistantwire.KBHistoryRules { return nil }
func (statusArchive) ReadStop() (assistantwire.KBHistoryStop, bool) {
	return assistantwire.KBHistoryStop{}, false
}

func TestToolRendersExistingPaceStatus(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "history")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const snapshot = `{"chat":{"pace":{"mult":2},"local_pace":{"mult":1},
        "last_slow":{"code":"very_slow_list","args":{"method":"history","ms":"6500"}},
        "remote_last_slow":{"at":"2026-01-01T10:30:00Z","code":"very_slow_list","args":{"method":"history","ms":"6500"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got, err := New(statusHost{lang: lang, data: data}).Call(t.Context(), "kb_history_status", nil)
		if err != nil || strings.ContainsAny(got, "{}") || strings.Contains(got, "assistant-kb_history.") || strings.Count(got, "6500") != 1 {
			t.Fatalf("incomplete or duplicate event in %s: %s (%v)", lang, got, err)
		}
		if lang == i18n.En && (!strings.Contains(got, "Remote reads — Current interval ×2. Last slow request at 2026-01-01 10:30 (history, 6500 ms)") || !strings.Contains(got, "Local reads — Current interval ×1. No slow request recorded.")) {
			t.Fatalf("unexpected pace status: %s", got)
		}
	}
}

func TestHistoryConnectorErrorCodes(t *testing.T) {
	for want, err := range map[string]error{"connection_closed": rpc.ErrClosed, "rate_limited": &rpc.Error{Code: "RATE-LIMITED"}, "query": connectorwire.ErrQuery, "timeout": context.DeadlineExceeded} {
		_, got := result(connectorwire.HistoryPage{}, fmt.Errorf("wrapped: %w", err))
		if !errors.Is(got, err) || kbhistory.ErrCode(got) != want {
			t.Fatalf("error %v lost code %s", got, want)
		}
	}
}

type hintHost struct{ knowledgeuihost.Host }

func (hintHost) Archives(context.Context) ([]assistantwire.ArchiveSource, error) {
	return []assistantwire.ArchiveSource{{HistoryPageLimit: 90}}, nil
}

func (hintHost) HistoryPage(context.Context, string, connectorwire.HistoryQuery) (connectorwire.HistoryPage, error) {
	return connectorwire.HistoryPage{LocalOnly: true}, nil
}

func (hintHost) HistoryAnchors(context.Context, string, connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
	return connectorwire.HistoryAnchors{MonotonicOrder: "desc"}, nil
}

func TestHistoryHintBinding(t *testing.T) {
	s := source{hintHost{}}
	ctx := context.Background()
	a, e1 := s.Archives(ctx)
	p, e2 := s.Page(ctx, "example", connectorwire.HistoryQuery{})
	h, e3 := s.Anchors(ctx, "example", connectorwire.HistoryAnchorsQuery{})
	if e1 != nil || e2 != nil || e3 != nil || len(a) != 1 || a[0].HistoryPageLimit != 90 || !p.LocalOnly || h.MonotonicOrder != "desc" {
		t.Fatalf("lost history hints: %+v %+v %+v", a, p, h)
	}
}

type jobNoticeHost struct {
	statusHost
	source  string
	notices int
}

func (h *jobNoticeHost) JobWake(source string)                  { h.source = source }
func (h *jobNoticeHost) Notify(context.Context, string, string) { h.notices++ }

func TestSupervisedJobsHistoryWakeAndSnapshot(t *testing.T) {
	h := &jobNoticeHost{statusHost: statusHost{lang: i18n.En, data: t.TempDir()}}
	source{h}.Stopped(t.Context(), "chat", kbhistory.NewReason("plan_changed", "count", "1"))
	if h.source != "chat" || h.notices != 1 {
		t.Fatal(h.source, h.notices)
	}
	jobs := New(h).JobSnapshots(t.Context())
	if len(jobs) != 1 || jobs[0].JobKey != "chat" || jobs[0].State != "unknown" || jobs[0].ReasonCode != "needs_search_index" {
		t.Fatal(jobs)
	}
}
