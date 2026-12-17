package convpins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestReplacePreservesSlotOrderAndRejectsInvalid(t *testing.T) {
	leaders := []string{"dir-a", "dir-b", "dir-c"}
	if err := Replace(&leaders, "dir-b", "dir-d"); err != nil {
		t.Fatalf("Replace failed: %v", err)
	}
	if !slices.Equal(leaders, []string{"dir-a", "dir-d", "dir-c"}) {
		t.Fatalf("leaders = %v, want [dir-a dir-d dir-c]", leaders)
	}
	if err := Replace(&leaders, "missing", "dir-e"); !errors.Is(err, ErrStale) {
		t.Fatalf("missing oldID: got %v, want ErrStale", err)
	}
	if err := Replace(&leaders, "dir-a", "dir-c"); !errors.Is(err, ErrRole) {
		t.Fatalf("existing newID: got %v, want ErrRole", err)
	}
	if err := Replace(&leaders, "dir-a", "dir-a"); !errors.Is(err, ErrRole) {
		t.Fatalf("same id: got %v, want ErrRole", err)
	}
	if err := Replace(&leaders, "", "dir-e"); !errors.Is(err, ErrRole) {
		t.Fatalf("empty oldID: got %v, want ErrRole", err)
	}
}

type fakeHandoffHost struct {
	store         platform.Store
	lang          i18n.Lang
	availableErr  error
	srcMachine    string
	srcName       string
	srcProject    string
	srcHasHistory bool
	srcErr        error
	readSummary   string
	readRecent    []prompts.HandoffTurn
	readCalls     int
	targetID      string
	targetMachine string
	targetAgent   string
	targetErr     error
	startID       string
	startMachine  string
	startAgent    string
	startErr      error
	startedText   string
	commitErr     error
	commitCalls   int
	commitArchive bool
	transferCount int
	transferCalls int
	finishCalls   int
}

func (f *fakeHandoffHost) Store() platform.Store          { return f.store }
func (f *fakeHandoffHost) Logf(string, ...any)            {}
func (f *fakeHandoffHost) Lang(context.Context) i18n.Lang { return f.lang }
func (f *fakeHandoffHost) Location(context.Context) *time.Location {
	return time.UTC
}
func (f *fakeHandoffHost) ConversationAvailable(context.Context, string, string) error {
	return f.availableErr
}
func (f *fakeHandoffHost) ValidateSource(context.Context, string) (string, string, string, bool, error) {
	return f.srcMachine, f.srcName, f.srcProject, f.srcHasHistory, f.srcErr
}
func (f *fakeHandoffHost) ReadContext(context.Context, string, string) (string, []prompts.HandoffTurn, error) {
	f.readCalls++
	return f.readSummary, f.readRecent, nil
}
func (f *fakeHandoffHost) ValidateTarget(context.Context, string, string) (string, string, string, error) {
	return f.targetID, f.targetMachine, f.targetAgent, f.targetErr
}
func (f *fakeHandoffHost) StartReplacement(_ context.Context, _, text, _, _, _, _, _ string) (string, string, string, error) {
	f.startedText = text
	return f.startID, f.startMachine, f.startAgent, f.startErr
}
func (f *fakeHandoffHost) CommitSwap(ctx context.Context, _, _, id, _ string, _ time.Time, archiveOld bool, swap Swap) (string, string, bool, error) {
	f.commitCalls++
	f.commitArchive = archiveOld
	if f.commitErr != nil {
		return "", "", false, f.commitErr
	}
	if swap.pending != nil {
		write, _, err := settings.ReadForEdit(ctx, f.store, &struct{}{})
		if err != nil {
			return "", "", false, err
		}
		err = swap.Save(ctx, write, id, func(p Pending) error {
			return f.store.PutSetting(ctx, DirectionHandoffsKey, p)
		})
		return f.srcName, f.srcProject, archiveOld, err
	}
	return f.srcName, f.srcProject, archiveOld, nil
}
func (f *fakeHandoffHost) TransferSupervision(context.Context, string, string, string, time.Time) (int, error) {
	f.transferCalls++
	return f.transferCount, nil
}
func (f *fakeHandoffHost) FinishHandoff(context.Context, string, string) {
	f.finishCalls++
}

func TestDirectionHandoffRunAndPendingConsume(t *testing.T) {
	ctx := t.Context()

	t.Run("fresh start with prompt carries context immediately", func(t *testing.T) {
		var dh DirectionHandoff
		host := &fakeHandoffHost{
			store:         new(grouptest.Store),
			lang:          i18n.En,
			srcMachine:    "mac",
			srcName:       "Release Ops",
			srcProject:    "persona",
			srcHasHistory: true,
			readSummary:   "Compacted summary of release branch",
			readRecent:    []prompts.HandoffTurn{{Role: "user", Text: "Watch PR #99"}},
			startID:       "dir-new-1",
			startMachine:  "mac",
			transferCount: 3,
		}
		resp, err := dh.Run(ctx, host, "dir-old-1", assistantwire.DirectionHandoffRequest{
			Prompt: "Continue watching PR #99",
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if !resp.OK || !resp.Carried || !resp.Archived || resp.TransferredTodos != 3 ||
			resp.OldConversationID != "dir-old-1" || resp.NewConversationID != "dir-new-1" ||
			resp.DirectionName != "Release Ops" || resp.Project != "persona" {
			t.Fatalf("unexpected response: %+v", resp)
		}
		if !strings.Contains(host.startedText, "Compacted summary of release branch") ||
			!strings.Contains(host.startedText, "Watch PR #99") ||
			!strings.Contains(host.startedText, "Continue watching PR #99") {
			t.Fatalf("startedText missing carried context:\n%s", host.startedText)
		}
		// No pending handoff left because prompt already carried it.
		if got := dh.ConsumeForAgent(ctx, host, "dir-new-1", "", "next turn"); got != "next turn" {
			t.Fatalf("expected no pending handoff after prompt start, got: %s", got)
		}
	})

	t.Run("empty start saves pending context consumed once on first message", func(t *testing.T) {
		var dh DirectionHandoff
		host := &fakeHandoffHost{
			store:         new(grouptest.Store),
			lang:          i18n.En,
			srcMachine:    "mac",
			srcName:       "Infra",
			srcHasHistory: true,
			readSummary:   "Cluster upgrade in progress",
			readRecent:    []prompts.HandoffTurn{{Role: "assistant", Text: "Waiting for canary"}},
			startID:       "dir-empty-2",
			startMachine:  "mac",
		}
		resp, err := dh.Run(ctx, host, "dir-old-2", assistantwire.DirectionHandoffRequest{
			OldConversation: assistantwire.DirectionHandoffOldKeep,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if resp.Archived || host.commitArchive {
			t.Fatalf("expected old conversation kept unarchived")
		}
		if host.startedText != "" {
			t.Fatalf("expected empty start text, got %q", host.startedText)
		}
		first := dh.ConsumeForAgent(ctx, host, "dir-empty-2", agentprompt.Antigravity, "/deploy canary")
		if !strings.Contains(first, "Cluster upgrade in progress") || !strings.Contains(first, "/deploy canary") {
			t.Fatalf("first message did not receive handoff context:\n%s", first)
		}
		if second := dh.ConsumeForAgent(ctx, host, "dir-empty-2", "", "follow-up"); second != "follow-up" {
			t.Fatalf("second message should not repeat handoff context:\n%s", second)
		}
	})

	t.Run("existing target with carry none skips context read", func(t *testing.T) {
		var dh DirectionHandoff
		host := &fakeHandoffHost{
			store:         new(grouptest.Store),
			lang:          i18n.En,
			srcMachine:    "mac",
			srcHasHistory: true,
			targetID:      "conv-existing",
			targetMachine: "mac",
		}
		resp, err := dh.Run(ctx, host, "dir-old-3", assistantwire.DirectionHandoffRequest{
			TargetConversationID: "conv-existing",
			Carry:                assistantwire.DirectionHandoffCarryNone,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if host.readCalls != 0 || resp.Carried {
			t.Fatalf("expected no context read when carry=none, readCalls=%d carried=%v", host.readCalls, resp.Carried)
		}
	})

	t.Run("deleted source drops pending handoff without replaying turns", func(t *testing.T) {
		var dh DirectionHandoff
		host := &fakeHandoffHost{
			store:         new(grouptest.Store),
			lang:          i18n.En,
			srcMachine:    "mac",
			srcHasHistory: true,
			readSummary:   "Secret deleted summary",
			targetID:      "conv-target",
			targetMachine: "mac",
		}
		if _, err := dh.Run(ctx, host, "dir-old-4", assistantwire.DirectionHandoffRequest{
			TargetConversationID: "conv-target",
		}); err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		host.availableErr = ErrDeleted
		if got := dh.ConsumeForAgent(ctx, host, "conv-target", "", "hello"); got != "hello" {
			t.Fatalf("deleted source should not replay context, got:\n%s", got)
		}
	})

	t.Run("validation and rollback on failed swap", func(t *testing.T) {
		var dh DirectionHandoff
		host := &fakeHandoffHost{
			store:         new(grouptest.Store),
			srcMachine:    "mac",
			srcHasHistory: true,
			readSummary:   "summary",
			targetID:      "conv-target",
			targetMachine: "mac",
			commitErr:     ErrRole,
		}
		if _, err := dh.Run(ctx, host, "dir-old", assistantwire.DirectionHandoffRequest{Carry: "bogus"}); !errors.Is(err, ErrHandoffInvalid) {
			t.Fatalf("expected ErrHandoffInvalid for bogus carry, got %v", err)
		}
		if _, err := dh.Run(ctx, host, "dir-old", assistantwire.DirectionHandoffRequest{OldConversation: "delete"}); !errors.Is(err, ErrHandoffInvalid) {
			t.Fatalf("expected ErrHandoffInvalid for bogus old_conversation, got %v", err)
		}
		if _, err := dh.Run(ctx, host, "dir-old", assistantwire.DirectionHandoffRequest{TargetConversationID: "conv-target", Prompt: "hi"}); !errors.Is(err, ErrHandoffInvalid) {
			t.Fatalf("expected ErrHandoffInvalid for target+prompt, got %v", err)
		}
		if _, err := dh.Run(ctx, host, "dir-old", assistantwire.DirectionHandoffRequest{TargetConversationID: "conv-target"}); !errors.Is(err, ErrRole) {
			t.Fatalf("expected ErrRole from failed CommitSwap, got %v", err)
		}
		if host.transferCalls != 0 || host.finishCalls != 0 {
			t.Fatalf("failed CommitSwap must not transfer supervision or finish")
		}
		if got := dh.ConsumeForAgent(ctx, host, "conv-target", "", "hi"); got != "hi" {
			t.Fatalf("failed CommitSwap must clear pending handoff, got:\n%s", got)
		}
	})
}

func TestHandoffRequiresConfirmedTarget(t *testing.T) {
	var dh DirectionHandoff
	host := &fakeHandoffHost{srcMachine: "mac", startMachine: "mac"}
	for _, id := range []string{"", "original"} {
		host.startID = id
		if _, err := dh.Run(t.Context(), host, "original", assistantwire.DirectionHandoffRequest{}); !errors.Is(err, ErrHandoffConflict) {
			t.Fatalf("unconfirmed replacement %q: %v", id, err)
		}
	}
	if host.commitCalls != 0 || host.transferCalls != 0 || host.finishCalls != 0 {
		t.Fatal("unconfirmed replacement moved the direction")
	}
}

func TestHandoffConflictPreservesPendingContext(t *testing.T) {
	var dh DirectionHandoff
	host := &fakeHandoffHost{store: new(grouptest.Store), lang: i18n.En, srcMachine: "mac", srcHasHistory: true,
		readSummary: "first summary", targetID: "target", targetMachine: "mac"}
	req := assistantwire.DirectionHandoffRequest{TargetConversationID: "target"}
	if _, err := dh.Run(t.Context(), host, "first", req); err != nil {
		t.Fatal(err)
	}
	host.readSummary = "second summary"
	if _, err := dh.Run(t.Context(), host, "second", req); !errors.Is(err, ErrHandoffConflict) {
		t.Fatalf("second swap: %v", err)
	}
	got := dh.ConsumeForAgent(t.Context(), host, "target", "", "hello")
	if !strings.Contains(got, "first summary") || strings.Contains(got, "second summary") || host.finishCalls != 1 {
		t.Fatalf("lost original context: %s", got)
	}
}

func TestDirectionHandoffRouteHTTP(t *testing.T) {
	mux := http.NewServeMux()
	var nextErr error
	DirectionHandoffRoute(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) }, func(id string) bool { return id != "" && !strings.Contains(id, "!") },
		func(_ context.Context, id string, req assistantwire.DirectionHandoffRequest) (assistantwire.DirectionHandoffResponse, error) {
			if nextErr != nil {
				return assistantwire.DirectionHandoffResponse{}, nextErr
			}
			return assistantwire.DirectionHandoffResponse{
				OK:                true,
				OldConversationID: wireids.ConversationID(id),
				NewConversationID: "dir-new",
				MachineID:         "mac",
			}, nil
		})
	do := func(role, ext, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, bytes.NewBufferString(body))
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		if ext != "" {
			req.Header.Set(assistantwire.ExtensionHeader, ext)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("answer", "", "/api/v1/assistant/directions/dir-a/handoff", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("answer role: got %d, want 403", rec.Code)
	}
	if rec := do("full", "ext-1", "/api/v1/assistant/directions/dir-a/handoff", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("extension header: got %d, want 403", rec.Code)
	}
	if rec := do("full", "", "/api/v1/assistant/directions/bad!/handoff", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid id: got %d, want 400", rec.Code)
	}
	for _, tc := range []struct {
		err  error
		want int
	}{
		{ErrHandoffInvalid, http.StatusBadRequest},
		{ErrHandoffNotFound, http.StatusNotFound},
		{ErrHandoffBusy, http.StatusConflict},
		{ErrHandoffConflict, http.StatusConflict},
	} {
		nextErr = tc.err
		if rec := do("full", "", "/api/v1/assistant/directions/dir-a/handoff", `{}`); rec.Code != tc.want {
			t.Fatalf("err %v: got %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
	nextErr = nil
	rec := do("full", "", "/api/v1/assistant/directions/dir-a/handoff", ``)
	if rec.Code != http.StatusOK {
		t.Fatalf("ok empty body: got %d (%s)", rec.Code, rec.Body.String())
	}
	var out assistantwire.DirectionHandoffResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.NewConversationID != "dir-new" {
		t.Fatalf("unexpected ok body: %s (%v)", rec.Body.String(), err)
	}
}

func TestRenderHandoffRecordUntilFormats(t *testing.T) {
	at := time.Date(2026, time.March, 5, 9, 7, 0, 0, time.UTC)
	rec := handoffRecord{From: "dir-old", DirectionName: "Alpha", Until: at, Summary: "summary"}
	for _, tc := range []struct {
		lang i18n.Lang
		want string
		bad  string
	}{
		{i18n.En, "2026-03-05 09:07", "2026-3-5"},
		{i18n.ZhHans, "3月5日 09:07", "2026年3月5日"},
		{i18n.Ja, "3月5日 09:07", "2026年3月5日"},
	} {
		got := renderHandoffRecord(tc.lang, time.UTC, rec, "hello", "")
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.bad) {
			t.Errorf("lang=%s: rendered handoff = %q, want %q and not %q", tc.lang, got, tc.want, tc.bad)
		}
	}
}
