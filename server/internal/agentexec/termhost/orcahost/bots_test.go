package orcahost

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// agentbot.roster lists the computer's bots from bots.roster with each one's open Home Chat (bots.chats), home folder
// (the worktree its Home Chat runs in) and open items; an Orca that is not running is no bots, not a failure.
func TestAgentBotRosterFindsBotsAndTheirHomeChats(t *testing.T) {
	o := orcaisotest.NewBots(t)
	var roster proto.OrcaBotRoster
	if err := agentBotCall(t, o.Fake, "agentbot.roster", map[string]any{}, &roster); err != nil {
		t.Fatal(err)
	}
	if !roster.Running || len(roster.Bots) != 1 {
		t.Fatalf("roster %+v", roster)
	}
	b := roster.Bots[0]
	if b.BotID != orcaisotest.BotID || b.Name != "Helper" || b.Agent != "claude" || b.Specialty != "Tidies the workspace." ||
		b.HomeSessionID != orcaisotest.BotHome || b.HomeTitle != "Home" || b.Folder != orcaisotest.BotFolder || b.NeedsYou != 1 || b.Open != 1 {
		t.Fatalf("bot %+v", b)
	}
	o.Fake.Stop()
	if err := agentBotCall(t, o.Fake, "agentbot.roster", map[string]any{}, &roster); err != nil {
		t.Fatalf("Orca not running: %v", err)
	}
	if roster.Running || len(roster.Bots) != 0 {
		t.Fatalf("roster without Orca %+v", roster)
	}
}

// A bot bound by its id is read from its open Home Chat, and after the bot started a new Home Chat from the new one,
// never from the closed one; agentbot.items reads its items.
func TestAgentBotHistoryFollowsHomeChatReset(t *testing.T) {
	o := orcaisotest.NewBots(t)
	var page agents.BotPage
	if err := agentBotCall(t, o.Fake, "agentbot.history", agents.BotHistoryRequest{BotID: orcaisotest.BotID, Limit: 5}, &page); err != nil {
		t.Fatal(err)
	}
	if page.SessionID != orcaisotest.BotHome || len(page.Messages) != 1 || page.Messages[0].Blocks[0].Text != "Reply from "+orcaisotest.BotHome {
		t.Fatalf("page %+v", page)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Home = orcaisotest.BotNewHome })
	if err := agentBotCall(t, o.Fake, "agentbot.history", agents.BotHistoryRequest{BotID: orcaisotest.BotID, Limit: 5}, &page); err != nil {
		t.Fatal(err)
	}
	if page.SessionID != orcaisotest.BotNewHome || page.Messages[0].Blocks[0].Text != "Reply from "+orcaisotest.BotNewHome {
		t.Fatalf("after the reset the page came from %q: %+v", page.SessionID, page)
	}
	var items proto.OrcaBotItems
	if err := agentBotCall(t, o.Fake, "agentbot.items", map[string]any{"bot_id": orcaisotest.BotID}, &items); err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 || items.Items[0].ItemID != orcaisotest.BotItemUID || items.Items[0].Question == nil {
		t.Fatalf("items %+v", items)
	}
	if err := agentBotCall(t, o.Fake, "agentbot.history", agents.BotHistoryRequest{BotID: "bot-gone"}, &page); agentBotErrorCode(err) != "not_found" {
		t.Fatalf("an unknown bot: %v", err)
	}
	if err := agentBotCall(t, o.Fake, "agentbot.history", agents.BotHistoryRequest{BotID: orcaisotest.BotID, SessionID: orcaisotest.BotHome}, &page); agentBotErrorCode(err) != "invalid" {
		t.Fatalf("a request naming both a bot and a session: %v", err)
	}
}

// A send naming a bot goes to the exact chat the manager resolved while it is still the bot's Home Chat; once the bot
// started a new one, the send is refused with nothing written, never re-targeted.
func TestAgentBotSendIsPinnedToTheResolvedHomeChat(t *testing.T) {
	o := orcaisotest.NewBots(t)
	var receipt map[string]any
	req := agents.BotSendRequest{BotID: orcaisotest.BotID, SessionID: orcaisotest.BotHome, OperationID: orcart.OperationID(time.UnixMilli(1795756300000), "k1"), Text: "Reply with one word."}
	if err := agentBotCall(t, o.Fake, "agentbot.send", req, &receipt); err != nil || receipt["accepted"] != true {
		t.Fatalf("send %v %v", receipt, err)
	}
	sends := o.Fake.Params("agentSession.send")
	if len(sends) != 1 {
		t.Fatalf("%d writes", len(sends))
	}
	if env, _ := sends[0]["envelope"].(map[string]any); env["sessionId"] != orcaisotest.BotHome {
		t.Fatalf("written to %v", env["sessionId"])
	}
	o.Set(func(o *orcaisotest.Bots) { o.Home = orcaisotest.BotNewHome })
	req.OperationID = orcart.OperationID(time.UnixMilli(1795756400000), "k2")
	if err := agentBotCall(t, o.Fake, "agentbot.send", req, &receipt); agentBotErrorCode(err) != "conflict" {
		t.Fatalf("a send after the reset: %v", err)
	}
	if got := len(o.Fake.Params("agentSession.send")); got != 1 {
		t.Fatalf("the send after the reset wrote (%d writes)", got)
	}
}

// With several decisions the answer is a line each, "<the question's first line, plain> → <answer>".
func TestOrcaItemAnswerSeveralDecisions(t *testing.T) {
	it := proto.OrcaBotItem{ItemID: orcaisotest.BotItemUID, Title: "Find latency wins", Question: &proto.OrcaItemQuestion{EventID: "e4",
		Text:      "Context.\n\n1. " + orcaisotest.BotQuestion + "\n\n2. " + orcaisotest.BotQuestion2,
		Decisions: []proto.OrcaItemDecision{{Question: orcaisotest.BotQuestion, Multi: true}, {Question: orcaisotest.BotQuestion2}}}}
	ix := orcaItemInteraction(orcaisotest.BotHomeUUID, it)
	if len(ix.Questions) != 2 || ix.Questions[0].Question != "**Find latency wins**\n\nContext.\n\n"+orcaisotest.BotQuestion ||
		ix.Questions[1].Question != orcaisotest.BotQuestion2 {
		t.Fatalf("card questions %+v", ix.Questions)
	}
	res := proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end", ix.Questions[1].Question: "No"}}
	if got, want := orcaItemAnswer(ix, it, res), orcaisotest.BotQuestion+" → Front end\nShip it today? → No"; got != want {
		t.Fatalf("answer %q, want %q", got, want)
	}
	if got := orcaItemAnswer(ix, it, proto.Resolution{Text: "Ask me tomorrow"}); got != "Ask me tomorrow" {
		t.Fatalf("typed answer %q", got)
	}
}

// Only sessions in the bot's home folder fold, under a Home Chat that is listed; the bot's other open chats, sessions
// elsewhere, subagents and ones that already name a parent stay as they are.
func TestLinkOrcaBotRuns(t *testing.T) {
	homes := &BotHomes{homes: []orcaBotHome{{folder: orcaisotest.BotFolder, session: "home"}}, keep: map[string]bool{"home": true, "side": true}}
	list := []proto.Session{
		{SessionID: "home", Cwd: orcaisotest.BotFolder},
		{SessionID: "run", Cwd: orcaisotest.BotFolder},
		{SessionID: "below", Cwd: orcaisotest.BotFolder + "/notes"},
		{SessionID: "side", Cwd: orcaisotest.BotFolder},
		{SessionID: "elsewhere", Cwd: "/home/example/project"},
		{SessionID: "prefix", Cwd: orcaisotest.BotFolder + "-other"},
		{SessionID: "sub", Cwd: orcaisotest.BotFolder, IsSubagent: true},
		{SessionID: "linked", Cwd: orcaisotest.BotFolder},
	}
	list[7].SetParentAgentID("someone")
	LinkBotRuns(list, homes)
	want := map[string]string{"home": "", "run": "home", "below": "home", "side": "", "elsewhere": "", "prefix": "", "sub": "", "linked": "someone"}
	for _, s := range list {
		if got := s.ParentAgentID(); got != want[s.SessionID] {
			t.Errorf("%s folds under %q, want %q", s.SessionID, got, want[s.SessionID])
		}
	}
	unlisted := []proto.Session{{SessionID: "run", Cwd: orcaisotest.BotFolder}}
	LinkBotRuns(unlisted, homes)
	if unlisted[0].ParentAgentID() != "" {
		t.Fatal("folded under a Home Chat that is not listed")
	}
}
