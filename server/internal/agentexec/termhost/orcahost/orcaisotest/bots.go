package orcaisotest

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// Orca bots on this computer (#16891): one bot whose Home Chat is a structured session in its home folder, another
// structured session there that the bot ran on its own (a Look around), and the items it keeps.
const (
	BotID          = "bot-c3"
	BotHome        = "orca_home_a1"
	BotHomeUUID    = "6f1e2d3c-4b5a-4c69-8d7e-0a1b2c3d4e5f"
	BotRun         = "orca_run_b2"
	BotRunUUID     = "7a2b3c4d-5e6f-4a7b-9c8d-1e2f3a4b5c6d"
	BotNewHome     = "orca_home_new"
	BotNewHomeUUID = "8b3c4d5e-6f7a-4b8c-8d9e-2f3a4b5c6d7e"
	// BotTabHome is a Home Chat a reset has just opened: no turn yet, so only Orca's tabs list it.
	BotTabHome     = "orca_home_tab"
	BotTabHomeUUID = "9c4d5e6f-7a8b-4c9d-8e0f-3a4b5c6d7e8f"
	BotFolder      = "/home/example/.orca/bots/helper"
	BotWorktree    = "folder:e5"
	BotItemUID     = "item-d4"
	BotQuestion    = "Which first?"
	BotQuestion2   = "**Ship** it today?\nMore words."
)

// Bots is a fake Orca with the bot: its roster, chats, items and the two structured sessions' rows and history.
type Bots struct {
	Fake *orcarttest.Fake

	mu        sync.Mutex
	Home      string // the open Home Chat's Orca session
	Status    string // the item's status
	Question  string // the item question's event ("": none)
	TwoAsks   bool   // the question has two decisions
	Closed    bool   // Orca closed the first Home Chat (a reset): worktree.ps no longer lists it
	Tabs      []any  // the chats among the tabs (session.tabs.listAll) beyond worktree.ps's
	Refuse    int    // how many answers Orca refuses before it takes one
	OwnerOnly bool   // every answer is the owner-only invalid_argument (the local CLI cannot change items)
}

// botBlock is one history content block.
type botBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// botJournalBody is a history item's body.
type botJournalBody struct {
	Kind   string     `json:"kind"`
	Role   string     `json:"role"`
	Blocks []botBlock `json:"blocks"`
}

// botJournalItem is one history item.
type botJournalItem struct {
	ItemID     string         `json:"itemId"`
	Revision   int            `json:"revision"`
	Sequence   int            `json:"sequence"`
	ObservedAt int64          `json:"observedAt"`
	Body       botJournalBody `json:"body"`
}

// botHistoryPage is the history page bots.history answers.
type botHistoryPage struct {
	SessionID string           `json:"sessionId"`
	Epoch     string           `json:"epoch"`
	Fence     int              `json:"fence"`
	Working   bool             `json:"working"`
	Items     []botJournalItem `json:"items"`
	HasOlder  bool             `json:"hasOlder"`
	HasNewer  bool             `json:"hasNewer"`
	Window    struct{}         `json:"window"`
}

// botHistoryReply is agentSession.history's result for a bot session.
type botHistoryReply struct {
	OK              bool                `json:"ok"`
	Page            botHistoryPage      `json:"page"`
	ProviderSession fakeProviderSession `json:"providerSession"`
}

// botEmptyOptionsReply is agentSession.options' {"current":{}} answer.
type botEmptyOptionsReply struct {
	Current struct{} `json:"current"`
}

// botSendReply is agentSession.send's answer.
type botSendReply struct {
	OK       bool     `json:"ok"`
	Replayed bool     `json:"replayed"`
	Value    struct{} `json:"value"`
}

// botRosterEntry is one bots.roster bot.
type botRosterEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Agent     string `json:"agent"`
	Paused    bool   `json:"paused"`
	Linked    []any  `json:"linked"`
	Specialty string `json:"specialty"`
}

// botRosterReply is bots.roster's result.
type botRosterReply struct {
	Bots []botRosterEntry `json:"bots"`
}

// botChat is one bots.chats chat.
type botChat struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	LastActivityAt int64  `json:"lastActivityAt"`
	Home           bool   `json:"home"`
	Closed         bool   `json:"closed"`
}

// botChatsReply is bots.chats' result.
type botChatsReply struct {
	Bot   string    `json:"bot"`
	Chats []botChat `json:"chats"`
}

// botItemChat is an item's chat reference.
type botItemChat struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// botDecisionOption is one decision's option.
type botDecisionOption struct {
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Recommended bool   `json:"recommended"`
}

// botDecision is one question decision.
type botDecision struct {
	Question string              `json:"question"`
	Multi    bool                `json:"multi,omitempty"`
	Replies  []botDecisionOption `json:"replies"`
}

// botQuestion is an item's question object.
type botQuestion struct {
	EventID   string        `json:"eventId"`
	Gist      string        `json:"gist"`
	Text      string        `json:"text"`
	Decisions []botDecision `json:"decisions"`
}

// botItem is one bots.items.list item.
type botItem struct {
	UID            string       `json:"uid"`
	Number         int          `json:"number"`
	Title          string       `json:"title"`
	Status         string       `json:"status"`
	Chat           botItemChat  `json:"chat"`
	LastActivityAt int64        `json:"lastActivityAt"`
	Question       *botQuestion `json:"question,omitempty"`
}

// botItemsReply is bots.items.list's result.
type botItemsReply struct {
	BotID   string    `json:"botId"`
	BotName string    `json:"botName"`
	Items   []botItem `json:"items"`
}

// botCommentReply is bots.items.owner.comment's result.
type botCommentReply struct {
	EventID string `json:"eventId"`
}

func NewBots(t *testing.T) *Bots {
	t.Helper()
	t.Setenv("ORCA_USER_DATA_PATH", t.TempDir())
	o := &Bots{Fake: orcarttest.New(t), Home: BotHome, Status: "needs_you", Question: "e4", Tabs: []any{}}
	o.trees()
	providers := map[string]string{BotHome: BotHomeUUID, BotRun: BotRunUUID, BotNewHome: BotNewHomeUUID,
		BotTabHome: BotTabHomeUUID}
	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		session, _ := p["sessionId"].(string)
		provider, ok := providers[session]
		if !ok {
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		items := []botJournalItem{{ItemID: session + "-reply", Revision: 1, Sequence: 3, ObservedAt: 1795756238978,
			Body: botJournalBody{Kind: "message", Role: "assistant", Blocks: []botBlock{{Type: "text", Text: "Reply from " + session}}}}}
		page := botHistoryPage{SessionID: session, Epoch: "epoch-1", Fence: 7, Working: false, Items: items}
		return botHistoryReply{OK: true, Page: page, ProviderSession: fakeProviderSession{Key: "session_id", ID: provider}}
	})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any { return botEmptyOptionsReply{} })
	o.Fake.Handle("agentSession.currentRequests", func(orcarttest.Params) any {
		return fakeRequestsReply{Marker: fakeMarker{Version: "v1"}, JSON: "[]", NextCursor: nil}
	})
	o.Fake.Handle("agentSession.send", func(orcarttest.Params) any {
		return botSendReply{OK: true}
	})
	o.Fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return fakeTabsReply{Snapshots: []fakeTabsSnapshot{{Worktree: BotWorktree, Tabs: o.Tabs}}}
	})
	o.Fake.Handle("bots.roster", func(orcarttest.Params) any {
		return botRosterReply{Bots: []botRosterEntry{{ID: BotID, Name: "Helper", Agent: "claude", Paused: false,
			Linked: []any{}, Specialty: "Tidies the workspace."}}}
	})
	o.Fake.Handle("bots.chats", func(p orcarttest.Params) any {
		if p["botId"] != BotID {
			return orcarttest.Fail{Code: "bot_not_found"}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		chats := []botChat{{ID: o.Home, Title: "Home", LastActivityAt: 1795756238978, Home: true, Closed: false}}
		if o.Home != BotHome {
			chats = append(chats, botChat{ID: BotHome, Title: "Home", LastActivityAt: 1795756000000, Home: true, Closed: true})
		}
		return botChatsReply{Bot: "Helper", Chats: chats}
	})
	o.Fake.Handle("bots.items.list", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		item := botItem{UID: BotItemUID, Number: 1, Title: "Find latency wins", Status: o.Status,
			Chat: botItemChat{ID: BotHome, Kind: "home", Title: "Home"}, LastActivityAt: 1795756224333}
		if o.Question != "" {
			decisions := []botDecision{{Question: BotQuestion, Multi: true, Replies: []botDecisionOption{
				{Label: "Front end", Detail: "items 1, 2 and 4", Recommended: true},
				{Label: "Not now", Recommended: false}}}}
			text := "**Conclusion:** room left.\n\n" + BotQuestion + "\n   - Front end (recommended): items 1, 2 and 4\n   - Not now"
			if o.TwoAsks {
				decisions = append(decisions, botDecision{Question: BotQuestion2, Replies: []botDecisionOption{
					{Label: "Yes", Recommended: false}, {Label: "No", Recommended: false}}})
				text = "**Conclusion:** room left.\n\n1. " + BotQuestion + "\n   - Front end\n   - Not now\n\n2. " + BotQuestion2
			}
			item.Question = &botQuestion{EventID: o.Question, Gist: "Conclusion: room left.", Text: text, Decisions: decisions}
		}
		var items []botItem
		if statuses, _ := p["statuses"].([]any); len(statuses) == 0 || statuses[0] == o.Status {
			items = append(items, item)
		}
		return botItemsReply{BotID: BotID, BotName: "Helper", Items: items}
	})
	o.Fake.Handle("bots.items.owner.comment", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.OwnerOnly {
			return orcarttest.Refuse("invalid_argument", "Only your owner changes items this way, in Orca.")
		}
		if o.Refuse > 0 {
			o.Refuse--
			return orcarttest.Fail{Code: "item_busy"}
		}
		return botCommentReply{EventID: "e5"}
	})
	return o
}

// trees lists the chats in the bot's folder in worktree.ps: its first Home Chat (until Orca closed it), its own run and
// the chat a reset makes its Home Chat.
func (o *Bots) trees() {
	o.mu.Lock()
	closed := o.Closed
	o.mu.Unlock()
	agents := []any{}
	if !closed {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + BotHome + ":aa", "agentType": "claude",
			"state": "done", "conversationName": "Helper", "updatedAt": 1795756239063})
	}
	agents = append(agents,
		orcarttest.Params{"paneKey": "structured-agent-session-" + BotRun + ":bb", "agentType": "claude", "state": "done",
			"conversationName": "Look around", "updatedAt": 1795751550629},
		orcarttest.Params{"paneKey": "structured-agent-session-" + BotNewHome + ":cc", "agentType": "claude", "state": "done",
			"conversationName": "Helper", "updatedAt": 1795751550000})
	o.Fake.SetWorktrees(orcarttest.Params{"worktreeId": BotWorktree, "path": BotFolder, "branch": "", "hostId": "local",
		"agents": agents})
}

// Set changes the fake's bot under its lock, then lists its chats again.
func (o *Bots) Set(fn func(o *Bots)) {
	o.mu.Lock()
	fn(o)
	o.mu.Unlock()
	o.trees()
}
