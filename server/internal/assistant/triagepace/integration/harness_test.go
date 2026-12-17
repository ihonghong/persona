package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

const ownerName = "Alex Example"

// clock is the pacing's fake clock (triagepace.SetClock): it moves only when a test moves it.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock(t *testing.T) *clock {
	c := &clock{now: time.Now().UTC().Truncate(time.Hour)}
	t.Cleanup(triagepace.SetClock(c.Now))
	return c
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *clock) Set(at time.Time) {
	c.mu.Lock()
	if at.After(c.now) {
		c.now = at
	}
	c.mu.Unlock()
}

var tokenRe = regexp.MustCompile(`#k[0-9]+`)

// model is the triage model: an HTTP endpoint that counts its calls, notes when a triage or grouping call first
// showed each message (by the token every test message carries) and answers from what it is shown.
type model struct {
	mu       sync.Mutex
	clock    *clock
	triage   int // calls with the triage prompt
	recheck  int // calls with the recheck (settled) prompt
	group    int // calls with the grouping prompt (relating a batch of a group conversation to its events)
	other    int // any other call (drafts, folders…): counted apart
	seen     map[string]time.Time
	calls    []call // the triage calls, in order
	rechecks []call // the recheck calls, in order
	groups   []call // the grouping calls, in order
	down     bool
	tier     func(user string) string // the tier a triage prompt gets ("" fyi)
	relate   func(user string) string // the answer to a grouping prompt (nil: none, the call fails)
	hold     chan struct{}            // when set, the next triage call waits for it to close
	holding  chan struct{}            // gets a value when a call starts waiting on hold
	during   func()                   // when set, runs while the next triage call is answered
	url      string
}

func newModel(t *testing.T, c *clock) *model {
	m := &model{clock: c, seen: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *model) serve(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		System   string `json:"system"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	user := ""
	if len(req.Messages) > 0 {
		user = req.Messages[0].Content
	}
	reply := `{"state":"open","reason":"still open"}`
	m.mu.Lock()
	switch {
	case strings.Contains(req.System, `"state":"replied`):
		m.recheck++
		m.rechecks = append(m.rechecks, call{at: m.clock.Now(), tokens: tokenRe.FindAllString(user, -1)})
		down := m.down
		m.mu.Unlock()
		if down {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"example failure"}}`))
			return
		}
	case strings.Contains(req.System, `"assign"`): // the grouping prompt (prompts/inbox/group.md)
		m.group++
		m.groups = append(m.groups, call{at: m.clock.Now(), tokens: tokenRe.FindAllString(user, -1)})
		m.see(user)
		relate, down := m.relate, m.down
		m.mu.Unlock()
		if down || relate == nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"example failure"}}`))
			return
		}
		reply = relate(user)
	case !strings.Contains(req.System, `"tier":"action|fyi|noise"`):
		m.other++
		m.mu.Unlock()
	default:
		m.triage++
		m.calls = append(m.calls, call{at: m.clock.Now(), tokens: tokenRe.FindAllString(user, -1)})
		m.see(user)
		hold, holding, during, down := m.hold, m.holding, m.during, m.down
		m.hold, m.during = nil, nil
		tier := "fyi"
		if m.tier != nil {
			tier = m.tier(user)
		}
		m.mu.Unlock()
		if during != nil {
			during()
		}
		if hold != nil {
			holding <- struct{}{}
			<-hold
		}
		if down {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"example failure"}}`))
			return
		}
		reply = fmt.Sprintf(`{"tier":%q,"summary":"an example","reason":"an example"}`, tier)
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": reply}}})
}

// see notes the first time a sorting call (triage or grouping) showed each message of user. Under m.mu.
func (m *model) see(user string) {
	for _, tok := range tokenRe.FindAllString(user, -1) {
		if _, ok := m.seen[tok]; !ok {
			m.seen[tok] = m.clock.Now()
		}
	}
}

func (m *model) counts() (triage, recheck int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.triage, m.recheck
}

func (m *model) seenAt(token string) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.seen[token]
	return at, ok
}

func (m *model) set(f func(*model)) {
	m.mu.Lock()
	f(m)
	m.mu.Unlock()
}

// call is one triage call: when, and the tokens of the messages its prompt showed.
type call struct {
	at     time.Time
	tokens []string
}

// settleMsg is a message as the connector's messages_around answers it.
type settleMsg struct {
	ID      string `json:"id"`
	Pos     string `json:"pos"`
	At      string `json:"at,omitempty"`
	Sender  string `json:"sender"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to,omitempty"`
	Mine    bool   `json:"mine,omitempty"`
}

// hub is the hub as the Inbox needs it here: hello (the owner and the model), the default Inbox settings, and the
// Lark connector's messages_around for the recheck, answered from the conversations the test holds. The grouping
// connector has no group.fallback: a batch the model does not relate waits for it; and when it keeps its events' meta
// (env.meta), writing an event through it (group.append) fails.
type hub struct {
	mu      sync.Mutex
	hello   w.Hello
	threads map[string]*convo
	reads   atomic.Int32
	readsOf map[string]int                // messages_around reads by thread
	onRead  func(c *convo, anchor string) // when set, sees every messages_around read
}

func (h *hub) Hello(context.Context) (w.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *hub) AppCall(_ context.Context, call w.AppCall) (json.RawMessage, error) {
	switch call.Method {
	case w.InboxGroupFallback:
		return nil, &rpc.Error{Code: "unsupported", Message: "no group.fallback"}
	case w.InboxGroupAppend: // a grouping connector that keeps its events' meta (env.meta) cannot write them now
		return nil, errors.New("example failure: the connector's store is down")
	case w.InboxGroupTool:
		var p struct {
			Call connector.GroupToolCall `json:"call"`
		}
		var args struct {
			Message string `json:"message"`
			N       int    `json:"n"`
		}
		if err := json.Unmarshal(call.Params, &p); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(p.Call.Args, &args)
		h.mu.Lock()
		c, onRead := h.threads[p.Call.Thread], h.onRead
		if h.readsOf == nil {
			h.readsOf = map[string]int{}
		}
		h.readsOf[p.Call.Thread]++
		h.mu.Unlock()
		if c == nil {
			return nil, errors.New("no such thread")
		}
		h.reads.Add(1)
		if onRead != nil {
			onRead(c, args.Message)
		}
		raw, _ := json.Marshal(map[string]any{"messages": c.aroundOf(args.Message, args.N)})
		return json.Marshal(map[string]string{"result": string(raw)})
	}
	return json.RawMessage(`{}`), nil
}

func (h *hub) DeviceCall(context.Context, w.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *hub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *hub) NotifyRequest(context.Context, w.NotifyRequest) (w.NotifyResult, error) {
	return w.NotifyResult{}, nil
}
func (h *hub) Broadcast(context.Context, w.Broadcast) {}
func (h *hub) Snapshot(context.Context, w.Snapshot) (w.SnapshotResult, error) {
	return w.SnapshotResult{}, nil
}
func (h *hub) InboxChanged(context.Context, w.InboxChanged) {}
func (h *hub) Tell(string, any) error                       { return nil }

// env is one Inbox under test: its Service, the Postgres database behind it, the hub, the model and the clock.
type env struct {
	t     *testing.T
	svc   *assistant.Service
	st    *repositorystore.Store
	db    *db.DB
	obs   *pgx.Conn // a session of its own on the same database, for what a test does below the Inbox
	hub   *hub
	model *model
	clock *clock
	convs []*convo
	meta  bool // the grouping connector keeps its events' meta: events are written through it (group.append)
}

// settings are what the test saves in the assistant's settings before the Service starts.
type settings map[string]any

// newEnv is an Inbox over a new database with settings s and the owner's policies.
func newEnv(t *testing.T, s settings, policies ...assistant.InboxPolicy) *env {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	database, obs, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := repositorystore.New(database)
	doc := map[string]any{"machine_id": "server", "timezone": "UTC", "owner_aliases": []string{"Lex", "ＡＢＣ"}}
	for k, v := range s {
		doc[k] = v
	}
	if err := st.PutSetting(t.Context(), "assistant", doc); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "inbox_policies", policies); err != nil {
		t.Fatal(err)
	}
	c := newClock(t)
	m := newModel(t, c)
	key := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(key, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &hub{threads: map[string]*convo{}, hello: w.Hello{Owner: ownerName, Locale: "en",
		Models: w.HubModels{AI: aiwire.Config{BaseURL: m.url, APIKeyFile: key, Model: "synthetic-model"}}}}
	e := &env{t: t, st: st, db: database, obs: obs, hub: h, model: m, clock: c}
	e.svc = e.start()
	return e
}

// start is a new Service over the same database: a restarted hub.
func (e *env) start() *assistant.Service {
	var ended atomic.Bool
	e.t.Cleanup(func() { ended.Store(true) })
	svc := assistant.New(assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.st }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() && os.Getenv("TRIAGEPACE_LOG") != "" {
				e.t.Logf(format, args...)
			}
		}})
	e.t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc); !errors.Is(err, context.Canceled) {
			e.t.Errorf("stop the assistant: Serve = %v, want context.Canceled", err)
		}
	})
	return svc
}

// round is one collection round with every conversation's newest state, and the background passes it starts; then,
// when a grouped conversation has new messages, the round its grouping connector hands their batch in (relate).
func (e *env) round() {
	e.t.Helper()
	e.collect()
	assistant.WaitInbox(e.svc)
	if e.relate() {
		assistant.WaitInbox(e.svc)
	}
}

// collect is a round of the conversations that are no grouped ones, without waiting for the passes it starts.
func (e *env) collect() {
	e.t.Helper()
	bySource := map[string]*w.InboxSource{}
	var order []string
	for _, c := range e.convs {
		if c.last == 0 || c.grouped {
			continue
		}
		src := bySource[c.source]
		if src == nil {
			src = &w.InboxSource{ID: c.source, Name: c.source, Migrated: c.source == "lark", Group: c.source == "lark",
				Extension: c.source == "plugin"}
			bySource[c.source] = src
			order = append(order, c.source)
		}
		src.Things = append(src.Things, c.thing())
	}
	round := w.InboxRound{Round: "poll"}
	for _, id := range order {
		round.Sources = append(round.Sources, *bySource[id])
	}
	if err := e.svc.InboxCollected(e.t.Context(), round); err != nil {
		e.t.Fatal(err)
	}
}

// relate is the round of the grouping connector (source larkg, which declares group): each grouped conversation's
// batch of new messages from others not related yet. It comes after the round of the other sources, so a recheck in
// that round reads a conversation whose newest messages no grouping model read yet, as it does when the model is still
// relating them. It says whether there was a batch.
func (e *env) relate() bool {
	e.t.Helper()
	src := w.InboxSource{ID: groupSource, Name: "Lark", Group: true, Meta: e.meta}
	for _, c := range e.convs {
		if t, ok := c.batch(); ok {
			src.Things = append(src.Things, t)
		}
	}
	if len(src.Things) == 0 {
		return false
	}
	if err := e.svc.InboxCollected(e.t.Context(), w.InboxRound{Round: "poll", Sources: []w.InboxSource{src}}); err != nil {
		e.t.Fatal(err)
	}
	return true
}

// item is the stored row of the item conversation c made, from the database.
func (e *env) item(c *convo) assistant.InboxItem {
	e.t.Helper()
	var found *assistant.InboxItem
	if err := e.db.InboxItems(e.t.Context(), time.Time{}, func(raw []byte) error {
		var it assistant.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if c.owns(it) {
			found = &it
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	if found == nil {
		e.t.Fatalf("no stored item for %s", c.thread)
	}
	return *found
}

func (e *env) stored(c *convo) bool {
	found := false
	_ = e.db.InboxItems(e.t.Context(), time.Time{}, func(raw []byte) error {
		var it assistant.InboxItem
		if json.Unmarshal(raw, &it) == nil && c.owns(it) {
			found = true
		}
		return nil
	})
	return found
}

var token atomic.Int64

// groupSource is the grouping connector of the grouped conversations: the Lark chats whose new messages come as
// batches the hub relates to events (docs/assistant/inbox.md "Event grouping").
const groupSource = "larkg"

// convo is one conversation of a source: a Lark chat (source lark, migrated items; grouped, source larkg: batches the
// grouping model relates to events), a built-in connector's thread (source gh) or a plugin connector's thread (source
// plugin, triaged before it is admitted).
type convo struct {
	source, thread, kind, title string
	lark                        *w.InboxLark
	rule                        string          // the connector's fallback rule tier (extra rule_tier)
	rules                       string          // the source's own triage rules for it (the thing's rules)
	tags                        []connector.Tag // the thing's tags (its sender, chat, repository)
	feed, first                 string
	pos, last                   int // the newest message's position, and the newest from someone else (the move)
	lines                       []string
	msgs                        []settleMsg
	at                          time.Time
	preview, sender, replyTo    string
	started                     time.Time
	grouped                     bool
	others                      []int // a grouped conversation's messages from others, as indexes into msgs and lines
	batchMu                     sync.Mutex
	placed, handed              int // how many of others the grouping model related, and how many the last batch held
}

func (e *env) larkChat(thread, kind string, group bool) *convo {
	c := &convo{source: "lark", thread: "chat:" + thread, kind: kind, title: "Chat " + thread, feed: thread, pos: 100,
		lark: &w.InboxLark{AccountID: 1, FeedID: thread, IsGroup: group}}
	e.add(c)
	return c
}

// groupedChat is a Lark group chat whose new messages come as batches for the grouping model (groupSource).
func (e *env) groupedChat(thread string) *convo {
	c := e.larkChat(thread, "group", true)
	c.source, c.grouped = groupSource, true
	return c
}

func (e *env) thread(source, thread, kind, rule string) *convo {
	c := &convo{source: source, thread: thread, kind: kind, title: "Thread " + thread, rule: rule, pos: 100}
	e.add(c)
	return c
}

func (e *env) add(c *convo) {
	e.convs = append(e.convs, c)
	e.hub.mu.Lock()
	e.hub.threads[c.thread] = c
	e.hub.mu.Unlock()
}

// msgOpt shapes one message.
type msgOpt struct {
	atMe       bool   // the owner is @-ed: Lark's at_me at its position (and the plugin's "（@了我）" note)
	noPosition bool   // with at_me, the connector gives no position
	replyTo    string // the id of the message it quotes
	topic      string // the id of the topic it sits in
	mine       bool   // the owner wrote it
	atAll      bool
}

// say adds a message from sender at at; it returns its token and id.
func (c *convo) say(at time.Time, sender, text string, o msgOpt) (tok, id string) {
	c.pos++
	if c.first == "" {
		c.first, c.started = strconv.Itoa(c.pos), at
	}
	tok = "#k" + strconv.FormatInt(token.Add(1), 10)
	id = fmt.Sprintf("m%s-%d", c.feed+c.thread, c.pos)
	from := sender
	if o.mine {
		from = "我" // i18n-ignore: the connector's own words for the owner
	}
	if o.atMe && !o.noPosition { // a connector that gives no position gives no note either: at_me alone says it
		from += "（@了我）" // i18n-ignore: the connector's own note
	}
	note := "(id=" + id
	if o.replyTo != "" {
		note += ", 回复 " + o.replyTo // i18n-ignore: the connector's own note
	}
	if o.topic != "" {
		note += ", 话题 " + o.topic // i18n-ignore: the connector's own note
	}
	c.lines = append(c.lines, fmt.Sprintf("[%s] %s：%s %s %s)", at.Format("01-02 15:04"), from, text, tok, note))
	c.msgs = append(c.msgs, settleMsg{ID: id, Pos: strconv.Itoa(c.pos), At: at.Format(time.RFC3339), Sender: cmpOr(sender, "Me"),
		Text: text + " " + tok, ReplyTo: o.replyTo, Mine: o.mine})
	if !o.mine { // the owner's own messages are no move of the conversation: the connector hands others'
		c.preview, c.sender, c.replyTo, c.at, c.last = text+" "+tok, sender, id, at, c.pos
		c.others = append(c.others, len(c.msgs)-1)
	}
	if c.lark != nil {
		if o.atMe {
			c.lark.AtMe, c.lark.MentionPosition = true, strconv.Itoa(c.pos)
			if o.noPosition {
				c.lark.MentionPosition = ""
			}
		}
		c.lark.AtAll = c.lark.AtAll || o.atAll
	}
	return tok, id
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *convo) context() string {
	return "Chat " + c.thread + ":\n" + strings.Join(c.lines, "\n")
}

func (c *convo) thing() connector.InboxThing {
	t := connector.InboxThing{Thread: c.thread, Kind: c.kind, Title: c.title, Sender: c.sender, Preview: c.preview,
		Context: c.context(), At: c.at, Last: strconv.Itoa(c.last)}
	switch {
	case c.lark != nil:
		lark := *c.lark
		lark.ReplyTo, lark.StartPosition = c.replyTo, c.first
		raw, _ := json.Marshal(lark)
		t.Extra = &connector.ThingExtra{Source: "lark", Account: "feishu", AccountName: "Lark",
			LegacyID: "lark:" + c.feed + ":" + c.first, Count: 1, StartedAt: c.started, Lark: raw}
	case c.rule != "":
		t.Extra = &connector.ThingExtra{RuleTier: c.rule}
	}
	t.Rules, t.Tags = c.rules, c.tags
	return t
}

// batch is a grouped conversation's batch of others' messages the grouping model has not related yet: its id names
// the newest, so the same batch handed again (the model was down) is the same batch until a message joins it.
func (c *convo) batch() (connector.InboxThing, bool) {
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	if !c.grouped || c.placed == len(c.others) {
		return connector.InboxThing{}, false
	}
	c.handed = len(c.others)
	var ids, lines []string
	for _, i := range c.others[c.placed:] {
		ids, lines = append(ids, c.msgs[i].ID), append(lines, c.lines[i])
	}
	newest := c.msgs[c.others[len(c.others)-1]]
	lark, _ := json.Marshal(w.InboxLark{AccountID: c.lark.AccountID, FeedID: c.feed, IsGroup: true})
	return connector.InboxThing{Thread: c.thread, Kind: c.kind, Title: c.title, Sender: c.sender, Preview: c.preview,
		Context: strings.Join(lines, "\n"), At: c.at, Last: newest.Pos,
		Group: &connector.ThingGroup{Batch: c.thread + "@" + newest.Pos, New: ids},
		Extra: &connector.ThingExtra{Source: "lark", Account: "feishu", AccountName: "Lark", Count: 1, StartedAt: c.started,
			Lark: lark}}, true
}

// relateAnswer is the grouping model's answer for the batch c handed last: each message aimed at the owner (aimed, by
// its text) a "Needs you" event of its own, the rest one FYI event of the group's talk. The batch counts as related.
func (c *convo) relateAnswer(aimed func(text string) bool) string {
	type assign struct {
		Message string `json:"message"`
		Event   string `json:"event"`
	}
	type event struct {
		Event   string `json:"event"`
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Tier    string `json:"tier"`
		Reason  string `json:"reason"`
	}
	var out struct {
		Assign []assign `json:"assign"`
		Events []event  `json:"events"`
	}
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	talk := ""
	for _, i := range c.others[c.placed:c.handed] {
		m := c.msgs[i]
		if aimed(m.Text) {
			ev := "new:" + strconv.Itoa(len(out.Events)+1)
			out.Assign = append(out.Assign, assign{m.ID, ev})
			out.Events = append(out.Events, event{ev, "Asked of the owner", "an example", "action", "an example"})
			continue
		}
		if talk == "" {
			talk = "new:" + strconv.Itoa(len(out.Events)+1)
			out.Events = append(out.Events, event{talk, "Group talk", "an example", "fyi", "an example"})
		}
		out.Assign = append(out.Assign, assign{m.ID, talk})
	}
	c.placed = c.handed
	raw, _ := json.Marshal(out)
	return string(raw)
}

func (c *convo) owns(it assistant.InboxItem) bool {
	if c.lark != nil {
		return it.Lark != nil && it.Lark.FeedID == c.feed && it.DoneAt == nil
	}
	return it.Connector != nil && it.Connector.Thread == c.thread && it.Source == c.source && it.DoneAt == nil
}

// aroundOf is the conversation as messages_around answers it: n messages either side of anchor (n 5 when not given),
// or the newest 2n+1 when anchor is not one of its messages.
func (c *convo) aroundOf(anchor string, n int) []settleMsg {
	if n <= 0 {
		n = 5
	}
	i := slices.IndexFunc(c.msgs, func(m settleMsg) bool { return m.ID == anchor })
	if i < 0 {
		return c.msgs[max(len(c.msgs)-2*n-1, 0):]
	}
	return c.msgs[max(i-n, 0):min(i+n+1, len(c.msgs))]
}
