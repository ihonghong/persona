//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerResultDurableStore struct {
	*memHistoryStore
	pmu   sync.Mutex
	plans map[string]db.TaskPlanRow
	feed  []db.FeedRow
}

func newOwnerResultDurableStore() *ownerResultDurableStore {
	return &ownerResultDurableStore{
		memHistoryStore: newMemHistoryStore(),
		plans:           map[string]db.TaskPlanRow{},
	}
}

func (s *ownerResultDurableStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	p.Tasks = slices.Clone(p.Tasks)
	s.plans[p.ID] = p
	return nil
}

func (s *ownerResultDurableStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}

func (s *ownerResultDurableStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.Conversation == conversation {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *ownerResultDurableStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := s.plans[id]; ok {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *ownerResultDurableStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	s.plans[id] = p
	return true, nil
}

func (s *ownerResultDurableStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	row.Body = slices.Clone(row.Body)
	s.feed = append(s.feed, row)
	return nil
}

func (s *ownerResultDurableStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if row.Conversation == conversation && (since.IsZero() || row.At.After(since)) {
			row.Body = slices.Clone(row.Body)
			out = append(out, row)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (s *ownerResultDurableStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	for _, row := range s.feed {
		if row.ID == id {
			row.Body = slices.Clone(row.Body)
			return &row, nil
		}
	}
	return nil, nil
}

func (s *ownerResultDurableStore) MarkFeedSent(_ context.Context, conversation, ref string, at time.Time, body json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *ownerResultDurableStore) FeedByRef(_ context.Context, kind string, refs []string, limit int) ([]db.FeedRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if (kind == "" || row.Kind == kind) && slices.Contains(refs, row.Ref) {
			row.Body = slices.Clone(row.Body)
			out = append(out, row)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

type durableLogicalTestStore struct {
	*memLogicalStore
	hist *ownerResultDurableStore
}

func (s *durableLogicalTestStore) ConversationHistory(ctx context.Context, machine, sid string) (*db.ConversationHistory, error) {
	return s.hist.ConversationHistory(ctx, machine, sid)
}

func (s *durableLogicalTestStore) PutConversationPage(ctx context.Context, p db.ConversationPage) error {
	return s.hist.PutConversationPage(ctx, p)
}

func (s *durableLogicalTestStore) ConversationItems(ctx context.Context, machine, sid, history string, from, through, limit int, newest bool) ([]logwire.Item, error) {
	return s.hist.ConversationItems(ctx, machine, sid, history, from, through, limit, newest)
}

func (s *durableLogicalTestStore) ConversationItemsContaining(ctx context.Context, machine, sid, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error) {
	return s.hist.ConversationItemsContaining(ctx, machine, sid, history, after, through, needle, limit)
}

func (s *durableLogicalTestStore) ConversationItem(ctx context.Context, machine, sid, history, id string) (*logwire.Item, error) {
	return s.hist.ConversationItem(ctx, machine, sid, history, id)
}

func (s *durableLogicalTestStore) PutConversationSummary(ctx context.Context, machine, sid, history string, rev int64, summary string) error {
	return s.hist.PutConversationSummary(ctx, machine, sid, history, rev, summary)
}

func (s *durableLogicalTestStore) ConversationHistoryStats(ctx context.Context) (db.ConversationHistoryStats, error) {
	return s.hist.ConversationHistoryStats(ctx)
}

func seedDurableConversationSession(t *testing.T, f *fakeHub, st conversationHistoryStore, machine, sid, history string, rev int64, fromSeq, throughSeq int, items []proto.Item) {
	t.Helper()
	f.setSessions(machine, proto.Session{
		MachineID: machine, SessionID: sid, Assistant: true, Status: proto.StatusIdle, Rev: rev,
	})
	if err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: machine, SessionID: sid, History: history, Revision: rev,
		FromSeq: fromSeq, ThroughSeq: throughSeq, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerResultDurableHistoryPartialSeparation(t *testing.T) {
	check := func(t *testing.T, s *Service, todo Todo, in conclusionInput, partial, usable bool) {
		t.Helper()
		var page historyPage
		meta := &historyPageMeta{}
		if err := s.call(withHistoryPageMeta(t.Context(), meta), "server", DeviceSessionItems, map[string]any{
			"session_id": todo.Origin, "turns": 8, "lazy_images": true,
		}, &page); err != nil {
			t.Fatal(err)
		}
		if page.Partial != partial || !partial && page.Fallback {
			t.Fatalf("expected partial=%v, got partial=%v fallback=%v", partial, page.Partial, page.Fallback)
		}
		if got := ownerResultPageUsable(page, meta, true); got != usable {
			t.Fatalf("ownerResultPageUsable=%v, want %v", got, usable)
		}
		page.Fallback, page.Partial = true, false
		if ownerResultPageUsable(page, meta, true) {
			t.Fatal("fallback must refuse even without Partial")
		}
		delivery, err := s.checkOwnerResultBeforeAccept(t.Context(), todo.Origin, todoNow(s, todo.ID), in)
		if usable {
			if err != nil || delivery == nil || delivery.notice == nil || !strings.Contains(string(delivery.notice.Body), investigationAnswer) || !delivery.current(s, todoNow(s, todo.ID)) {
				t.Fatalf("safe payloads must allow delivery and its final guard: delivery=%+v err=%v", delivery, err)
			}
		} else if delivery != nil || !errors.Is(err, errOwnerResultNeedsReview) {
			t.Fatalf("expected owner-result refusal, got delivery=%+v err=%v", delivery, err)
		}
	}
	t.Run("truncated non-supervision tool_result in fresh durable window accepts during supervision", func(t *testing.T) {
		st := newOwnerResultDurableStore()
		s, f, todo, at := ownerDeliveryTask(t, st)
		after := at.Add(time.Second)

		items := []proto.Item{
			{ID: "u1", Seq: 1, TS: at.Add(-2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "inspect repository"},
			{ID: "tu1", Seq: 2, TS: at.Add(-90 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-bash", ToolName: "Bash"},
			{ID: "tr1", Seq: 3, TS: at.Add(-80 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-bash", Text: "truncated output preview", FullSize: 15883},
			{ID: "a1", Seq: 4, TS: at.Add(-70 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Checked the files."},
			{ID: "d1", Seq: 5, TS: at.Add(-69 * time.Second), Role: "system", Kind: "turn_duration"},
			{ID: "u2", Seq: 6, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		}
		seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 100, 0, 6, items)

		// Truncation does not imply missing coverage; the payload guard still runs.
		check(t, s, todo, conclusionInput{Reason: investigationAnswer}, false, true)
		items[2].Wake = true
		seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 101, 0, 6, items)
		check(t, s, todo, conclusionInput{Reason: investigationAnswer}, false, false)
	})

	t.Run("truncated non-supervision tool_use, thinking, and lazy image accept during supervision", func(t *testing.T) {
		st := newOwnerResultDurableStore()
		s, f, todo, at := ownerDeliveryTask(t, st)
		after := at.Add(time.Second)

		items := []proto.Item{
			{ID: "u1", Seq: 1, TS: at.Add(-2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "check screenshot"},
			{ID: "img1", Seq: 1, TS: at.Add(-2 * time.Minute), Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}},
			{ID: "th1", Seq: 2, TS: at.Add(-90 * time.Second), Role: "assistant", Kind: proto.KindThinking, Text: "long reasoning preview", FullSize: 30000},
			{ID: "tu1", Seq: 3, TS: at.Add(-85 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-write", ToolName: "Write", ToolInput: json.RawMessage(`{"content":"` + strings.Repeat("x", 70000) + `"}`)},
			{ID: "a1", Seq: 4, TS: at.Add(-70 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Done."},
			{ID: "d1", Seq: 5, TS: at.Add(-69 * time.Second), Role: "system", Kind: "turn_duration"},
			{ID: "u2", Seq: 6, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		}
		seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 100, 0, 6, items)

		check(t, s, todo, conclusionInput{Note: investigationAnswer}, false, true)
	})

	t.Run("real coverage gap still refuses even when returned items are complete", func(t *testing.T) {
		st := newOwnerResultDurableStore()
		s, f, todo, at := ownerDeliveryTask(t, st)
		after := at.Add(time.Second)

		// Seed only [2, lastSeq] (missing prefix [0, 2]) with 8 complete turns so historyPage serves from DB
		// without hitting the node, and reports coveragePartial=true.
		var items []proto.Item
		seq := 3
		for i := range 8 {
			ts := after.Add(time.Duration(i) * time.Second)
			u := proto.Item{ID: "u" + string(rune('a'+i)), Seq: seq, TS: ts, Role: "user", Kind: proto.KindText, Text: "turn"}
			if i == 7 {
				u.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
				items = append(items, u)
				seq++
				continue
			}
			items = append(items,
				u,
				proto.Item{ID: "a" + string(rune('a'+i)), Seq: seq + 1, TS: ts.Add(100 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok"},
				proto.Item{ID: "d" + string(rune('a'+i)), Seq: seq + 2, TS: ts.Add(200 * time.Millisecond), Role: "system", Kind: "turn_duration"},
			)
			seq += 3
		}
		lastSeq := items[len(items)-1].Seq
		seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 100, 2, lastSeq, items)

		check(t, s, todo, conclusionInput{Reason: investigationAnswer}, true, false)
	})

	t.Run("offline durable fallback still refuses", func(t *testing.T) {
		st := newOwnerResultDurableStore()
		s, f, todo, at := ownerDeliveryTask(t, st)
		after := at.Add(time.Second)

		items := []proto.Item{
			{ID: "u1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		}
		seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 100, 0, 1, items)
		f.mu.Lock()
		if f.down == nil {
			f.down = map[string]bool{}
		}
		f.down["server"] = true
		f.mu.Unlock()

		check(t, s, todo, conclusionInput{Reason: investigationAnswer}, true, false)
	})

	t.Run("external node partial response still refuses", func(t *testing.T) {
		s, f, todo, at := ownerDeliveryTask(t, nil)
		after := at.Add(time.Second)
		agent := todoNow(s, todo.ID).Agents[0]
		f.mu.Lock()
		workerItems := slices.Clone(f.sentItems[agent.SessionID])
		f.mu.Unlock()
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p historyParams
			_ = json.Unmarshal(raw, &p)
			if p.SessionID == todo.Origin {
				return map[string]any{
					"history": "h1",
					"partial": true,
					"items": []proto.Item{
						{ID: "u1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					},
				}, nil
			}
			return map[string]any{"items": workerItems}, nil
		})

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "reason": investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	for _, tc := range []struct {
		name  string
		items func(at, after time.Time) []proto.Item
	}{
		{
			name: "truncated assistant text refuses",
			items: func(at, after time.Time) []proto.Item {
				return []proto.Item{
					{ID: "u1", Seq: 1, TS: at.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: "earlier"},
					{ID: "a1", Seq: 2, TS: at.Add(-30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "clipped reply", FullSize: 50000},
					{ID: "d1", Seq: 3, TS: at.Add(-29 * time.Second), Role: "system", Kind: "turn_duration"},
					{ID: "u2", Seq: 4, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				}
			},
		},
		{
			name: "truncated user text refuses",
			items: func(at, after time.Time) []proto.Item {
				return []proto.Item{
					{ID: "u1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "clipped supervision wake", FullSize: 50000, Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				}
			},
		},
		{
			name: "truncated turn_duration refuses",
			items: func(at, after time.Time) []proto.Item {
				return []proto.Item{
					{ID: "u1", Seq: 1, TS: at.Add(-time.Minute), Role: "user", Kind: proto.KindText, Text: "earlier"},
					{ID: "a1", Seq: 2, TS: at.Add(-30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "done"},
					{ID: "d1", Seq: 3, TS: at.Add(-29 * time.Second), Role: "system", Kind: "turn_duration", FullSize: 100},
					{ID: "u2", Seq: 4, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				}
			},
		},
		{
			name: "truncated wrapped supervision_finish tool_result refuses",
			items: func(at, after time.Time) []proto.Item {
				return []proto.Item{
					{ID: "u1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					{ID: "tu1", Seq: 2, TS: after.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-finish", ToolName: "mcp__persona__persona_call", ToolInput: json.RawMessage(`{"name":"supervision_finish","arguments":{}}`)},
					{ID: "tr1", Seq: 3, TS: after.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-finish", Text: `{"visibility":"silent"}`, FullSize: 9000},
				}
			},
		},
		{
			name: "truncated unpaired tool_result refuses",
			items: func(at, after time.Time) []proto.Item {
				return []proto.Item{
					{ID: "u1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "supervision wake", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					{ID: "tr1", Seq: 2, TS: after.Add(time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "missing-use", Text: "preview", FullSize: 9000},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newOwnerResultDurableStore()
			s, f, todo, at := ownerDeliveryTask(t, st)
			items := tc.items(at, at.Add(time.Second))
			seedDurableConversationSession(t, f, st, "server", todo.Origin, "h1", 100, 0, items[len(items)-1].Seq, items)

			check(t, s, todo, conclusionInput{Reason: investigationAnswer}, false, false)
		})
	}
}

func TestOwnerResultRetiredFrozenSegmentWithTruncatedToolResult(t *testing.T) {
	hist := newOwnerResultDurableStore()
	frozenEnd := 6
	retired := reloadSegment("seg-1", 1, "conv1-seg1", "claude", "claude", "retired")
	retired.SourceHistory = "h-seg1"
	retired.FrozenEnd = &frozenEnd
	active := reloadSegment("seg-2", 2, "conv1-seg2", "claude", "claude", "active")
	active.SourceHistory = "h-seg2"
	active.Offset = frozenEnd
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "conv1",
		History:   "logical-h2",
		Epoch:     2,
		Segments:  []logwire.Segment{retired, active},
	}
	st := &durableLogicalTestStore{
		memLogicalStore: &memLogicalStore{
			Store: hist,
			convs: map[[2]string]*db.LogicalConversation{{"server", "conv1"}: conv},
		},
		hist: hist,
	}

	s, f, todo, at := ownerDeliveryTask(t, st)
	turn, _ := s.turnOf(t.Context(), todo.ID)
	after := at.Add(time.Second)

	// Retired frozen segment holds the exact visible reply PLUS a >4KB truncated tool_result.
	retiredItems := []proto.Item{
		{
			ID: "wake-1", Seq: 1, TS: after, Role: "user", Kind: proto.KindText, Text: "result wake",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: todo.Origin, TaskResultTurnID: proto.TaskResultTurnID(receiptID(todo.ID, turn))},
		},
		{ID: "tu-1", Seq: 2, TS: after.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-read", ToolName: "Read"},
		{ID: "tr-1", Seq: 3, TS: after.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-read", Text: "truncated file output", FullSize: 25687},
		{ID: "reply-1", Seq: 4, TS: after.Add(3 * time.Second), Role: "assistant", Kind: proto.KindText, Text: investigationAnswer},
		{ID: "end-1", Seq: 5, TS: after.Add(4 * time.Second), Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "wake-1"}},
	}
	// Active segment holds a later ordinary user turn.
	activeItems := []proto.Item{
		{ID: "u-later", Seq: 1, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "next topic"},
		{ID: "a-later", Seq: 2, TS: after.Add(65 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Sure."},
		{ID: "d-later", Seq: 3, TS: after.Add(66 * time.Second), Role: "system", Kind: "turn_duration"},
	}

	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, Rev: 10},
		proto.Session{MachineID: "server", SessionID: "conv1-seg2", Assistant: true, Status: proto.StatusIdle, Rev: 20},
	)
	if err := hist.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "conv1-seg1", History: "h-seg1", Revision: 10,
		FromSeq: 0, ThroughSeq: frozenEnd, Tail: true, Items: retiredItems,
	}); err != nil {
		t.Fatal(err)
	}
	if err := hist.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "conv1-seg2", History: "h-seg2", Revision: 20,
		FromSeq: 0, ThroughSeq: 3, Tail: true, Items: activeItems,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted,
	})); err != nil {
		t.Fatalf("retired frozen segment with truncated tool_result must allow visible-reply closure: %v", err)
	}
	assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
}

func TestOwnerResultAgentEndDurableTruncatedToolResult(t *testing.T) {
	st := newOwnerResultDurableStore()
	s, f, todo, at := ownerDeliveryTask(t, st)
	agent := todoNow(s, todo.ID).Agents[0]
	turn, _ := s.turnOf(t.Context(), todo.ID)

	// Populate durable history for the worker session with a truncated tool_result inside its closed last turn.
	workerItems := []proto.Item{
		{ID: "w-u1", Seq: 1, TS: at.Add(-10 * time.Second), Role: "user", Kind: proto.KindText, Text: "Compare two samples"},
		{ID: "w-tu1", Seq: 2, TS: at.Add(-8 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "w-call", ToolName: "Bash"},
		{ID: "w-tr1", Seq: 3, TS: at.Add(-6 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "w-call", Text: "truncated worker stdout", FullSize: 18000},
		{ID: "w-a1", Seq: 4, TS: at.Add(-2 * time.Second), Role: "assistant", Kind: proto.KindText, Text: investigationAnswer},
		{ID: turn.Key, Seq: 5, TS: at, Role: "system", Kind: "turn_duration"},
	}
	f.mu.Lock()
	for i := range f.sessions[agent.MachineID] {
		if f.sessions[agent.MachineID][i].SessionID == agent.SessionID {
			f.sessions[agent.MachineID][i].Rev = 42
		}
	}
	f.mu.Unlock()
	if err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: agent.MachineID, SessionID: agent.SessionID, History: "worker-h1", Revision: 42,
		FromSeq: 0, ThroughSeq: 5, Tail: true, Items: workerItems,
	}); err != nil {
		t.Fatal(err)
	}

	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Second), true))
	delivery, err := s.checkOwnerResultBeforeAccept(t.Context(), todo.Origin, todoNow(s, todo.ID), conclusionInput{Reason: investigationAnswer})
	if err != nil || delivery == nil || delivery.notice == nil {
		t.Fatalf("truncated tool_result in worker's durable history must not block ownerResultAgentEnd: delivery=%+v err=%v", delivery, err)
	}
	if !delivery.current(s, todoNow(s, todo.ID)) {
		t.Fatal("proven delivery did not pass final guard")
	}

	// Compact tail with a truncated tool_result in the worker's durable history must also clear turnStartHeard.
	tail := compactMetaTail(at)
	workerWithCompact := append(slices.Clone(workerItems), tail...)
	if err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: agent.MachineID, SessionID: agent.SessionID, History: "worker-h1", Revision: 43,
		FromSeq: 0, ThroughSeq: workerWithCompact[len(workerWithCompact)-1].Seq, Tail: true, Items: workerWithCompact,
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	for i := range f.sessions[agent.MachineID] {
		if f.sessions[agent.MachineID][i].SessionID == agent.SessionID {
			f.sessions[agent.MachineID][i].Rev = 43
		}
	}
	f.mu.Unlock()
	installCompactTailPoison(t, s, f, todo, at, tail...)
	if !s.ownerResultCompactTail(t.Context(), todoNow(s, todo.ID)) {
		t.Fatal("truncated tool_result in worker's durable history must not block ownerResultCompactTail")
	}
}

func TestOwnerResultSiblingSupervisionRoundReasonClosure(t *testing.T) {
	t.Run("open sibling-task supervision round closes target task with reason/note", func(t *testing.T) {
		s, f, first, _ := ownerDeliveryTask(t, nil)
		second := startOwnerDeliveryTask(t, s, PlanTask{Title: "Check data format", Prompt: "Identify the file format.", Cwd: "/code/data"})
		afterBoth := ownerDeliveryAgentTurn(t, s, f, second.ID).Add(time.Second)

		turnFirst, _ := s.turnOf(t.Context(), first.ID)
		wakeForFirst := proto.Item{
			ID: "wake-first", Seq: 1, TS: afterBoth, Role: "user", Kind: proto.KindText,
			Text: "Review the first investigation.",
			Source: &proto.MessageSource{
				Kind:             proto.SourceSupervision,
				ConversationID:   first.Origin,
				TaskResultTurnID: proto.TaskResultTurnID(receiptID(first.ID, turnFirst)),
			},
		}
		ownerDeliveryHistory(f, first.Origin, wakeForFirst)

		// Empty reason/note in sibling round must still refuse.
		_, err := s.runTool(t.Context(), "server", second.Origin, "task_review", reviewRaw(t, second.ID, map[string]any{
			"verdict": reviewAccepted,
		}))
		assertOwnerResultRefused(t, s, second.ID, err)

		// Explicit result in reason/note during sibling's open supervision round must accept and commit a notice.
		if _, err := s.runTool(t.Context(), "server", second.Origin, "task_review", reviewRaw(t, second.ID, map[string]any{
			"verdict": reviewAccepted,
			"reason":  investigationAnswer,
		})); err != nil {
			t.Fatalf("open sibling supervision round with explicit reason must close target task: %v", err)
		}
		assertOwnerResultClosed(t, s, second.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, second, afterBoth.Add(-time.Second))
	})

	t.Run("ordinary round from another conversation refuses even with reason/note", func(t *testing.T) {
		s, f, todo, at := ownerDeliveryTask(t, nil)
		nonSupervision := proto.Item{
			ID: "user-open", Seq: 1, TS: at.Add(time.Second), Role: "user", Kind: proto.KindText,
			Text:   "ordinary user turn",
			Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other"},
		}
		ownerDeliveryHistory(f, todo.Origin, nonSupervision)

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"reason":  investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})
}

func TestSupervisionWakeCallersMultipartOpeningGroup(t *testing.T) {
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	conv := "conv1"
	turn := proto.TaskResultTurnID("feed_turn_multipart")
	src := &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turn}
	wakeText := prompts.RelayMessageText("Review the completed investigation.", src, "relay-multi-1")

	t.Run("currentSupervisionRelayID reads relay id from image-led opening group", func(t *testing.T) {
		s, f := newQuietServiceWithOpts(t, nil, heldSuperviseTimings(), Options{})
		ownerDeliveryHistory(f, conv,
			proto.Item{ID: "w1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			proto.Item{ID: "w1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: wakeText, Source: src},
		)
		relayID, ok := s.currentSupervisionRelayID(t.Context(), "server", conv)
		if !ok || relayID != "relay-multi-1" {
			t.Fatalf("currentSupervisionRelayID = (%q, %v), want (%q, true)", relayID, ok, "relay-multi-1")
		}
	})

	t.Run("ownerResultRoundReply matches wake in image-led opening group", func(t *testing.T) {
		s, f := newQuietServiceWithOpts(t, nil, heldSuperviseTimings(), Options{})
		ownerDeliveryHistory(f, conv,
			proto.Item{ID: "w1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindImage},
			proto.Item{ID: "w1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: wakeText, Source: src},
			proto.Item{ID: "a1#0", Seq: 11, TS: after.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText,
				Text: "The investigation completed and confirmed the result."},
			proto.Item{ID: "d1#0", Seq: 12, TS: after.Add(2*time.Minute + time.Millisecond), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", UserItemID: "w1#0"}},
		)
		replyID, ok := s.ownerResultRoundReply(t.Context(), "server", conv, "", 10, 0, after, turn)
		if !ok || replyID != "a1#0" {
			t.Fatalf("ownerResultRoundReply = (%q, %v), want (%q, true)", replyID, ok, "a1#0")
		}
	})

	t.Run("currentSupervisionRelayID returns latest relay when same-source relays share a line", func(t *testing.T) {
		s, f := newQuietServiceWithOpts(t, nil, heldSuperviseTimings(), Options{})
		sharedSrc := &proto.MessageSource{Kind: proto.SourceSupervision}
		ownerDeliveryHistory(f, conv,
			proto.Item{ID: "w1#0", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: prompts.RelayMessageText("first supervise wake", sharedSrc, "relay-1"), Source: sharedSrc},
			proto.Item{ID: "w1#1", Seq: 10, TS: after.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: prompts.RelayMessageText("second supervise wake", sharedSrc, "relay-2"), Source: sharedSrc},
		)
		relayID, ok := s.currentSupervisionRelayID(t.Context(), "server", conv)
		if !ok || relayID != "relay-2" {
			t.Fatalf("currentSupervisionRelayID = (%q, %v), want (%q, true)", relayID, ok, "relay-2")
		}
	})
}
