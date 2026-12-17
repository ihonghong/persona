package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaBotsBridge is a node with a fake hub whose Orca bridge runs against the fake bots, set up by setup before it
// starts; the hub answers cards with resolve (nil: it never answers while the test runs).
func orcaBotsBridge(t *testing.T, resolve func(proto.Interaction) proto.Resolution, setup ...func(o *orcaisotest.Bots)) (*Node, *runtimeHub, *orcaisotest.Bots) {
	t.Helper()
	o := orcaisotest.NewBots(t)
	for _, fn := range setup {
		o.Set(fn)
	}
	saved, savedPoll, savedTabs, savedBots := orcaClient, orcaBridgePoll, orcaTabsPoll, orcaBotsPoll
	orcaClient = func() *orcart.Client { return &orcart.Client{MetaPath: o.Fake.MetaPath} }
	orcaBridgePoll, orcaTabsPoll, orcaBotsPoll = 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond
	n, hub := runtimeNode(t)
	release := make(chan struct{})
	if resolve == nil {
		resolve = func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Dismiss: true} }
	}
	hub.mu.Lock()
	hub.resolve = resolve
	hub.mu.Unlock()
	n.runtimeHost.setOrcaBridge(true)
	t.Cleanup(func() {
		close(release)
		n.runtimeHost.setOrcaBridge(false)
		orcaClient, orcaBridgePoll, orcaTabsPoll, orcaBotsPoll = saved, savedPoll, savedTabs, savedBots
	})
	waitFor(t, "the Home Chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.BotHomeUUID]; return ok })
	return n, hub, o
}

// The bot's own run in its home folder folds under its Home Chat as a side session, and its Home Chat stays a row of
// its own.
func TestOrcaBotRunsFoldUnderTheHomeChat(t *testing.T) {
	n, _, _ := orcaBotsBridge(t, nil)
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	rows := listed(t, n)
	if home := rows[orcaisotest.BotHomeUUID]; home.ParentAgentID() != "" {
		t.Fatalf("the Home Chat folds under %q", home.ParentAgentID())
	}
}

// A question of an item waiting on the owner is one card on the Home Chat with the bot's decisions and quick replies;
// it leaves the phone when the item no longer waits on that question.
func TestOrcaBotItemQuestionIsOneCardTakenDownWhenAnswered(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, nil)
	waitFor(t, "the item's card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one card
	hub.mu.Lock()
	asked := append([]proto.Interaction(nil), hub.asked...)
	hub.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("%d cards for one question", len(asked))
	}
	ix := asked[0]
	if ix.Kind != proto.IxQuestion || ix.SessionID != orcaisotest.BotHomeUUID || !strings.HasPrefix(ix.ID, "orcaitem_") || ix.Format != "markdown" ||
		len(ix.Questions) != 1 || !ix.Questions[0].MultiSelect || ix.Questions[0].Recommend != "Front end" ||
		len(ix.Questions[0].Options) != 2 || ix.Questions[0].Options[0].Description != "items 1, 2 and 4" {
		t.Fatalf("card %+v", ix)
	}
	if q := ix.Questions[0].Question; !strings.HasPrefix(q, "**Find latency wins**\n\n**Conclusion:** room left.") ||
		!strings.HasSuffix(q, orcaisotest.BotQuestion) || strings.Contains(q, "- Not now") {
		t.Fatalf("question text %q", q)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Status, o.Question = "working", "" }) // answered in Orca
	waitFor(t, "the card withdrawn", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.cancels) == 1 && hub.cancels[0] == ix.ID
	})
	if n := o.Fake.Count("bots.items.owner.comment"); n != 0 {
		t.Fatalf("answered %d times", n)
	}
}

// The owner's answer goes to the item in Orca's format, naming the question, with the card's id as the request id;
// it is posted once.
func TestOrcaBotItemAnswerGoesBackToOrca(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end, Not now"}}
	})
	waitFor(t, "the answer in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one answer
	got := o.Fake.Params("bots.items.owner.comment")
	if len(got) != 1 {
		t.Fatalf("answered %d times", len(got))
	}
	hub.mu.Lock()
	id := hub.asked[0].ID
	hub.mu.Unlock()
	if got[0]["item"] != orcaisotest.BotItemUID || got[0]["questionId"] != "e4" || got[0]["text"] != "Front end, Not now" || got[0]["requestId"] != id {
		t.Fatalf("comment %v", got[0])
	}
}

// An answer Orca did not take is never dropped: while the item still waits on the question, it goes on the phone
// again as a card of its own, and the answer to that one lands, under that card's id.
func TestOrcaBotItemAnswerOrcaRefusedIsAskedAgain(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
	}, func(o *orcaisotest.Bots) { o.Refuse = 1 })
	waitFor(t, "the answer to the second card in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") >= 2 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // no third card
	hub.mu.Lock()
	asked := append([]proto.Interaction(nil), hub.asked...)
	hub.mu.Unlock()
	got := o.Fake.Params("bots.items.owner.comment")
	if len(asked) != 2 || len(got) != 2 {
		t.Fatalf("%d cards and %d answers, want 2 and 2", len(asked), len(got))
	}
	if asked[0].ID != "orcaitem_b963875dc1c31250" || asked[1].ID != "orcaitem_77364c09a7fc775a" {
		t.Fatalf("card ids %q, %q", asked[0].ID, asked[1].ID)
	}
	if got[0]["requestId"] != asked[0].ID || got[1]["requestId"] != asked[1].ID || got[1]["text"] != "Front end" {
		t.Fatalf("answers %v", got)
	}
}

// Orca's owner-only refusal does not change: the same question is not offered again, and the comment is posted once.
func TestOrcaBotItemOwnerOnlyRefusalIsNotAskedAgain(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
	}, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitFor(t, "the refused answer", func() bool { return o.Fake.Count("bots.items.owner.comment") >= 1 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 })
	hub.mu.Lock()
	asked := len(hub.asked)
	hub.mu.Unlock()
	if asked != 1 || o.Fake.Count("bots.items.owner.comment") != 1 {
		t.Fatalf("%d cards and %d answers, want 1 and 1", asked, o.Fake.Count("bots.items.owner.comment"))
	}
}

// After a reset Orca closed the bot's first Home Chat, which the bridge now lists Closed: an item raised there is
// asked on the bot's open Home Chat, where the owner talks to the bot.
func TestOrcaBotItemRaisedInAClosedChatIsAskedOnTheHomeChat(t *testing.T) {
	n, hub, o := orcaBotsBridge(t, nil, func(o *orcaisotest.Bots) { o.Question = "" })
	o.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	waitFor(t, "the first Home Chat listed closed", func() bool {
		s, ok := listed(t, n)[orcaisotest.BotHomeUUID]
		return ok && s.Status == proto.StatusOffline
	})
	o.Set(func(o *orcaisotest.Bots) { o.Question = "e4" }) // the item, raised in the first Home Chat, asks now
	waitFor(t, "the item's card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.SessionID != orcaisotest.BotNewHomeUUID {
		t.Fatalf("asked on %q, want the open Home Chat %q", ix.SessionID, orcaisotest.BotNewHomeUUID)
	}
}

// A Home Chat a reset has just opened has no turn yet, so only Orca's tabs list it: the bot's own run and its earlier
// Home Chat fold under it at once, not after its first turn.
func TestOrcaBotRunsFoldUnderAHomeChatOnlyTheTabsList(t *testing.T) {
	n, _, o := orcaBotsBridge(t, nil)
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	o.Set(func(o *orcaisotest.Bots) {
		o.Home = orcaisotest.BotTabHome
		o.Tabs = []any{map[string]any{"type": "agent-session", "sessionId": orcaisotest.BotTabHome, "agent": "claude", "title": "Helper"}}
	})
	waitFor(t, "the run folded under the new Home Chat", func() bool {
		rows := listed(t, n)
		run, first := rows[orcaisotest.BotRunUUID], rows[orcaisotest.BotHomeUUID]
		return run.ParentAgentID() == orcaisotest.BotTabHomeUUID && first.ParentAgentID() == orcaisotest.BotTabHomeUUID
	})
	if home := listed(t, n)[orcaisotest.BotTabHomeUUID]; home.ParentAgentID() != "" {
		t.Fatalf("the new Home Chat folds under %q", home.ParentAgentID())
	}
}

// orcaPreamble is the first prompt Orca's orchestration gives a worker, naming coordinator's Orca session.
func orcaPreamble(coordinator string) string {
	return "You are working inside Orca, a multi-agent IDE. You are a dispatched worker." + "\nYour coordinator's Orca session ID is: orca_session_id:" + coordinator +
		"\nYour task ID is: task_000000000001\nYour Orca session ID is: orca_session_id:00000000-0000-4000-8000-0000000000ff\n\nPolish the draft."
}

// A Claude transcript that opens with Orca's dispatch preamble is a worker's after its terminal closed too: listed
// stopped, it is an orphan subagent. A fork the user branched off a worker (its records name forkedFrom) is the user's
// own conversation, and an ordinary session is left alone.
func TestOrcaWorkerTranscriptListsAsSubagent(t *testing.T) {
	n, _, _, _, home := orcaNode(t)
	user := func(text string, extra map[string]any) string {
		line := map[string]any{"type": "user", "cwd": orcaCwd, "message": map[string]any{"role": "user", "content": text}}
		for k, v := range extra {
			line[k] = v
		}
		b, _ := json.Marshal(line)
		return string(b)
	}
	// A reply long enough for the stopped list, which leaves out transcripts that say next to nothing.
	reply, _ := json.Marshal(map[string]any{"type": "assistant", "cwd": orcaCwd,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": strings.Repeat("Polished. ", 300)}}}})
	at := time.Now().Add(-time.Hour)
	writeTranscript(t, home, orcaCwd, sidA, at, user(orcaPreamble("4f000000-0000-4000-8000-000000000001"), nil), string(reply))
	writeTranscript(t, home, orcaCwd, sidB, at, user(orcaPreamble("4f000000-0000-4000-8000-000000000001"),
		map[string]any{"forkedFrom": map[string]any{"sessionId": sidA}}), string(reply))
	writeTranscript(t, home, orcaCwd, sidC, at, user("Polish the draft.", nil), string(reply))
	m := byID(listSessions(t, n))
	for id, worker := range map[string]bool{sidA: true, sidB: false, sidC: false} {
		s, ok := m[id]
		if !ok {
			t.Fatalf("%s not listed", id)
		}
		if s.IsSubagent != worker || s.ParentSessionID != "" || s.AgentIntroduced() != worker {
			t.Errorf("%s: is_subagent %v, parent %q, agent_introduced %v; want worker %v", id, s.IsSubagent, s.ParentSessionID, s.AgentIntroduced(), worker)
		}
	}
}

// The bridge publishes the Orca chats it lists, Orca session id → Persona session id, for the workers they dispatch,
// and takes them back when it stops.
func TestOrcaBridgePublishesItsChats(t *testing.T) {
	n, _, _ := orcaBotsBridge(t, nil)
	waitFor(t, "the chats published", func() bool { return n.orcaChatSessions()[orcaisotest.BotHome] == orcaisotest.BotHomeUUID })
	n.runtimeHost.setOrcaBridge(false)
	waitFor(t, "the chats taken back", func() bool { return n.orcaChatSessions() == nil })
}
