package urgentcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Urgent calls (docs/assistant/urgent-call.md, #8734): when a matter can't wait, the assistant rings the owner's iPhone
// like a phone call. Off by default. The model asks with the urgent_call tool; this manager decides whether it may ring
// (the gates in urgent_call_tool.go), has the hub ring the phones (call.ring), and follows the call through: the
// phone's reports, the retry after a missed ring, the P0 push and reminders when nobody answers (urgent_call_loop.go).

const SettingsKey = "assistant.urgent_call"

// The built-in "what counts as urgent" rules: the owner may edit or delete them, and restore them.
const (
	urgentMoneyLoss     = "money_loss"
	urgentHarm          = "harm"
	urgentAgentDisaster = "agent_disaster"
)

var builtinUrgentRules = []string{urgentMoneyLoss, urgentHarm, urgentAgentDisaster}

// Limits of the settings.
const (
	urgentCapDefault        = 3
	urgentCapMax            = 10
	RetryDefault            = 3 // minutes after a missed ring
	urgentRetryMax          = 30
	RulesMax                = 20
	RuleTextMax             = 200 // runes
	OncallPushWindowMin     = 2
	OncallPushWindowDefault = 3
	OncallPushWindowMax     = 5
)

// Rule is one "what counts as urgent" rule. A built-in one without Text uses its definition in the prompt
// (prompts/assistant/urgent_rule_<id>.md); editing it stores the owner's words.
type Rule struct {
	ID       string `json:"id"`
	Text     string `json:"text,omitempty"`
	Builtin  bool   `json:"builtin,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// Quiet is the urgent calls' own quiet hours ("HH:MM", the owner's time zone): no call rings inside them.
type Quiet struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// CallSettings is assistant.urgent_call.
type CallSettings struct {
	Enabled            bool                                                                        `json:"enabled"`
	Rules              []Rule                                                                      `json:"rules"`
	Triggers           map[assistantwire.UrgentCallTriggerID]assistantwire.UrgentCallTriggerConfig `json:"triggers,omitempty"`
	OncallP0BreakQuiet bool                                                                        `json:"oncall_p0_break_quiet"`
	DailyCap           int                                                                         `json:"daily_cap"`
	Quiet              *Quiet                                                                      `json:"quiet"`
	RetryMinutes       int                                                                         `json:"retry_minutes"`
	// RingComputers: a call rings the computers too (the Persona pages open that ring, the browsers with Web Push
	// that do), besides the phones; nil is on (the default, and every setting saved before it). A client that does not
	// know it leaves it out of what it saves, and the saved value stays (putUrgentSettings).
	RingComputers   *bool                                 `json:"ring_computers,omitempty"`
	AutoTightenings []assistantwire.UrgentCallAutoTighten `json:"auto_tightenings,omitempty"`
}

// ringsComputers: the computers ring too (on unless the owner turned it off).
func (set CallSettings) ringsComputers() bool {
	return set.RingComputers == nil || *set.RingComputers
}

func defaultOncallTrigger() assistantwire.UrgentCallTriggerConfig {
	return assistantwire.UrgentCallTriggerConfig{
		Enabled:           false,
		PushWindowMinutes: OncallPushWindowDefault,
		MinSeverity:       connectorwire.OncallSeverityP1,
	}
}

func defaultTriggers() map[assistantwire.UrgentCallTriggerID]assistantwire.UrgentCallTriggerConfig {
	return map[assistantwire.UrgentCallTriggerID]assistantwire.UrgentCallTriggerConfig{
		assistantwire.UrgentTriggerOncall: defaultOncallTrigger(),
	}
}

// OncallTrigger returns the normalized oncall trigger configuration.
func (set CallSettings) OncallTrigger() assistantwire.UrgentCallTriggerConfig {
	cfg := defaultOncallTrigger()
	if set.Triggers != nil {
		if stored, ok := set.Triggers[assistantwire.UrgentTriggerOncall]; ok {
			cfg = stored
			if cfg.PushWindowMinutes == 0 {
				cfg.PushWindowMinutes = OncallPushWindowDefault
			}
			if cfg.MinSeverity == "" {
				cfg.MinSeverity = connectorwire.OncallSeverityP1
			}
		}
	}
	return cfg
}

func defaultSettings() CallSettings {
	set := CallSettings{DailyCap: urgentCapDefault, RetryMinutes: RetryDefault, Triggers: defaultTriggers()}
	for _, id := range builtinUrgentRules {
		set.Rules = append(set.Rules, Rule{ID: id, Builtin: true})
	}
	return set
}

var errUrgentSettings = errors.New("urgent call settings")

// Check validates set as the owner wrote it and puts it in its stored form: limits within range, rule ids unique,
// texts trimmed, a built-in rule's text dropped when it is empty.
func (set *CallSettings) Check() error {
	if set.DailyCap == 0 {
		set.DailyCap = urgentCapDefault
	}
	if set.RetryMinutes == 0 {
		set.RetryMinutes = RetryDefault
	}
	if set.DailyCap < 1 || set.DailyCap > urgentCapMax || set.RetryMinutes < 1 || set.RetryMinutes > urgentRetryMax {
		return errUrgentSettings
	}
	if set.Quiet != nil {
		_, okStart := clockMinutes(set.Quiet.Start)
		_, okEnd := clockMinutes(set.Quiet.End)
		if !okStart || !okEnd || set.Quiet.Start == set.Quiet.End {
			return errUrgentSettings
		}
	}
	if len(set.Rules) > RulesMax {
		return errUrgentSettings
	}
	seen := map[string]bool{}
	rules := make([]Rule, 0, len(set.Rules))
	for _, r := range set.Rules {
		r.ID = strings.TrimSpace(r.ID)
		r.Text = strings.Join(strings.Fields(r.Text), " ")
		r.Builtin = slices.Contains(builtinUrgentRules, r.ID)
		if r.ID == "" || seen[r.ID] || len(r.ID) > 40 || utf8.RuneCountInString(r.Text) > RuleTextMax || (!r.Builtin && r.Text == "") {
			return errUrgentSettings
		}
		seen[r.ID] = true
		rules = append(rules, r)
	}
	set.Rules = rules
	if set.Triggers != nil {
		normalized := defaultTriggers()
		for id, cfg := range set.Triggers {
			if !id.Valid() {
				// S8: preserve unknown future trigger IDs (e.g., agent_stuck across rollbacks) without disabling urgent calls.
				normalized[id] = cfg
				continue
			}
			if cfg.PushWindowMinutes == 0 {
				cfg.PushWindowMinutes = OncallPushWindowDefault
			}
			if cfg.PushWindowMinutes < OncallPushWindowMin || cfg.PushWindowMinutes > OncallPushWindowMax {
				return errUrgentSettings
			}
			if cfg.MinSeverity == "" {
				cfg.MinSeverity = connectorwire.OncallSeverityP1
			}
			if !cfg.MinSeverity.Known() {
				return errUrgentSettings
			}
			senders, serr := validateStringList(cfg.TrustedSenders, 32, 80, true)
			if serr != nil {
				return errUrgentSettings
			}
			chats, cerr := validateStringList(cfg.TrustedChats, 32, 80, false)
			if cerr != nil {
				return errUrgentSettings
			}
			cfg.TrustedSenders = senders
			cfg.TrustedChats = chats
			normalized[id] = cfg
		}
		set.Triggers = normalized
	}
	return nil
}

// validateStringList rejects empty items, overlong items, excessive list lengths, and (when rejectHumanOpenID is set)
// human Feishu open_ids (ou_...), returning a deduplicated non-nil slice so empty lists serialize as [] instead of null (L-3).
func validateStringList(in []string, maxItems, maxRunes int, rejectHumanOpenID bool) ([]string, error) {
	if len(in) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			return nil, errors.New("list entries must not be empty")
		}
		if utf8.RuneCountInString(s) > maxRunes {
			return nil, fmt.Errorf("list entries must be at most %d characters", maxRunes)
		}
		if rejectHumanOpenID && strings.HasPrefix(s, "ou_") {
			return nil, errors.New("human user open_id (ou_...) cannot be added as a trusted oncall bot")
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
		if len(out) > maxItems {
			return nil, fmt.Errorf("at most %d entries are allowed", maxItems)
		}
	}
	return out, nil
}

// clockMinutes reads "HH:MM" as minutes after midnight.
func clockMinutes(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// InQuiet: at falls inside the quiet hours (which may run past midnight).
func (q *Quiet) InQuiet(at time.Time) bool {
	if q == nil {
		return false
	}
	start, ok1 := clockMinutes(q.Start)
	end, ok2 := clockMinutes(q.End)
	if !ok1 || !ok2 {
		return false
	}
	now := at.Hour()*60 + at.Minute()
	if start < end {
		return now >= start && now < end
	}
	return now >= start || now < end
}

// Settings is the stored setting, or the default (off) before the owner changed it. A stored document that does not
// decode or pass Check reads as the default too, so calls stay off while Settings still opens and the owner's PUT
// replaces it (replaceSettings); only a store that cannot be read is an error.
func (c *Component) Settings(ctx context.Context) (CallSettings, error) {
	set := defaultSettings()
	st := c.host.Store()
	if st == nil {
		return set, nil
	}
	var stored CallSettings
	found, err := st.Setting(ctx, SettingsKey, &stored)
	if undecodable(found, err) {
		c.host.Logf("assistant: %s does not decode: urgent calls stay off", SettingsKey)
		return set, nil
	}
	if err != nil || !found {
		return set, err
	}
	if stored.Check() != nil {
		c.host.Logf("assistant: %s is not valid: urgent calls stay off", SettingsKey)
		return set, nil
	}
	return stored, nil
}

// undecodable: the store found the stored document and could not decode it as CallSettings. db.DB's Setting and
// SettingWithRevision report found with the JSON error then, and a failed query as not found; the error type is
// checked as well, so a store that reports found with a read error is still an error.
func undecodable(found bool, err error) bool {
	var typeErr *json.UnmarshalTypeError
	var syntaxErr *json.SyntaxError
	return found && (errors.As(err, &typeErr) || errors.As(err, &syntaxErr))
}

// On: the owner turned urgent calls on (a store that cannot be read counts as off).
func (c *Component) On(ctx context.Context) bool {
	set, err := c.Settings(ctx)
	return err == nil && set.Enabled
}

// RuleText is what rule says: the owner's words, or a built-in rule's definition in language (the owner's,
// urgentLanguage; "" is Chinese).
func RuleText(r Rule, language string) string {
	if r.Text != "" || !r.Builtin {
		return r.Text
	}
	return prompts.UrgentRuleBuiltinIn(r.ID, language)
}

// Language is the owner's language for the built-in rules' words, as the assistant answers in it.
func (c *Component) Language(ctx context.Context) string {
	return answerlang.Of(c.host.Hello(ctx).Locale)
}

// FormatRulesSummary formats the current urgent-call rules list for persona_settings get.
func (c *Component) FormatRulesSummary(ctx context.Context) (string, error) {
	set, err := c.Settings(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if set.Enabled {
		b.WriteString("Urgent calls are on. What counts as urgent (id: rule):\n")
	} else {
		b.WriteString("Urgent calls are off (the owner turns them on in Settings › Urgent calls). The rules would be (id: rule):\n")
	}
	language := c.Language(ctx)
	for _, r := range set.Rules {
		fmt.Fprintf(&b, "- %s: %s\n", r.ID, RuleText(r, language))
	}
	return b.String(), nil
}

// mutateSettings performs a safe read-modify-write on SettingsKey using SettingWithRevision + CompareSettingRevision
// CAS when supported so concurrent rule edits, auto-tightening, and Settings PUTs never overwrite each other (R10).
// A stored document this version does not accept refuses the edit: the edit would build on values it cannot read.
func (c *Component) mutateSettings(ctx context.Context, edit func(*CallSettings) (bool, error)) (CallSettings, error) {
	return c.writeSettings(ctx, false, edit)
}

// replaceSettings is mutateSettings for the owner's PUT of the whole document. A stored document that does not decode
// or pass Check (one a newer version wrote before a rollback, say) does not refuse it, or nothing but the database could
// turn calls back on: edit starts from the defaults, which Settings and GET show for such a document, the write still
// compares the revision it read, and the log says the stored value was replaced.
func (c *Component) replaceSettings(ctx context.Context, edit func(*CallSettings) (bool, error)) (CallSettings, error) {
	return c.writeSettings(ctx, true, edit)
}

func (c *Component) writeSettings(ctx context.Context, replace bool, edit func(*CallSettings) (bool, error)) (CallSettings, error) {
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	st := c.host.Store()
	if st == nil {
		return CallSettings{}, errors.New("no database on this hub")
	}
	revStore, hasCAS := st.(revisionedSettingStore)
	for {
		if err := ctx.Err(); err != nil {
			return CallSettings{}, err
		}
		var stored CallSettings
		var rev int64
		var found bool
		var err error
		if hasCAS {
			rev, found, err = revStore.SettingWithRevision(ctx, SettingsKey, &stored)
		} else {
			found, err = st.Setting(ctx, SettingsKey, &stored)
		}
		// A document that does not decode is invalid like one that fails Check; any other error is the store's.
		if err != nil && !undecodable(found, err) {
			return CallSettings{}, err
		}
		set, invalid := defaultSettings(), false
		if found {
			if err == nil {
				err = stored.Check()
			}
			switch {
			case err == nil:
				set = stored
			case replace:
				invalid = true
			default:
				c.host.Logf("assistant: %s stored settings invalid: refusing overwrite", SettingsKey)
				return CallSettings{}, err
			}
		}
		changed, err := edit(&set)
		if err != nil {
			return CallSettings{}, err
		}
		if !changed {
			return set, nil
		}
		if err := set.Check(); err != nil {
			return CallSettings{}, err
		}
		if hasCAS {
			_, swapped, cerr := revStore.CompareSettingRevision(ctx, SettingsKey, rev, set)
			if cerr != nil {
				return CallSettings{}, cerr
			}
			if !swapped {
				continue
			}
		} else if err := st.PutSetting(ctx, SettingsKey, set); err != nil {
			return CallSettings{}, err
		}
		if invalid {
			c.host.Logf("assistant: %s stored settings were invalid: the owner's settings replaced them", SettingsKey)
		}
		return set, nil
	}
}

// EditRules validates and persists a rule-list mutation in CallSettings using revision CAS.
func (c *Component) EditRules(ctx context.Context, edit func([]Rule) ([]Rule, error), done string) (string, error) {
	_, err := c.mutateSettings(ctx, func(set *CallSettings) (bool, error) {
		rules, err := edit(slices.Clone(set.Rules))
		if err != nil {
			return false, err
		}
		set.Rules = rules
		if err := set.Check(); err != nil {
			return false, errors.New("the rule list would not be valid")
		}
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return done, nil
}

// AddRule appends a custom rule id with text to CallSettings.
func (c *Component) AddRule(ctx context.Context, id, text string) (string, error) {
	return c.EditRules(ctx, func(rules []Rule) ([]Rule, error) {
		return append(rules, Rule{ID: id, Text: text}), nil
	}, fmt.Sprintf("Added rule %s: %s", id, text))
}

// UpdateRule changes rule id's text in CallSettings.
func (c *Component) UpdateRule(ctx context.Context, id, text string) (string, error) {
	return c.EditRules(ctx, func(rules []Rule) ([]Rule, error) {
		i := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("rule %s is gone", id)
		}
		rules[i].Text = text
		return rules, nil
	}, fmt.Sprintf("Rule %s now says: %s", id, text))
}

// RemoveRule deletes rule id from CallSettings.
func (c *Component) RemoveRule(ctx context.Context, id string) (string, error) {
	return c.EditRules(ctx, func(rules []Rule) ([]Rule, error) {
		return slices.DeleteFunc(rules, func(r Rule) bool { return r.ID == id }), nil
	}, fmt.Sprintf("Removed rule %s.", id))
}

// Prompt is the urgent-call block of the assistant's instructions; nil while urgent calls are off, so an
// assistant without them sees nothing of them.
func (c *Component) Prompt(ctx context.Context) *prompts.UrgentCall {
	set, err := c.Settings(ctx)
	if err != nil || !set.Enabled {
		return nil
	}
	out := &prompts.UrgentCall{}
	language := c.Language(ctx)
	for _, r := range set.Rules {
		if r.Disabled {
			continue
		}
		out.Rules = append(out.Rules, prompts.UrgentCallRule{ID: r.ID, Text: RuleText(r, language)})
	}
	return out
}

// CallStore is what urgent calls keep (db.DB); without it they never ring.
type CallStore interface {
	InsertUrgentCall(ctx context.Context, c db.UrgentCall) error
	UrgentCall(ctx context.Context, id string) (db.UrgentCall, bool, error)
	UrgentCallsSince(ctx context.Context, since time.Time) ([]db.UrgentCall, error)
	UrgentCallsDue(ctx context.Context, now time.Time) ([]db.UrgentCall, time.Time, error)
	UpdateUrgentCall(ctx context.Context, c db.UrgentCall) (bool, error)
}

// CallStore is the assistant's store as urgent calls keep their calls in it; nil without one.
func (c *Component) CallStore() CallStore {
	st, _ := c.host.Store().(CallStore)
	return st
}

// CallRinger is the hub's call.ring (BusHub); a hub without it rings nothing.
type CallRinger interface {
	CallRing(ctx context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error)
}

// startOfDay is when the owner's day began, in their time zone.
func (c *Component) startOfDay(ctx context.Context, now time.Time) time.Time {
	t := now.In(c.host.Location(ctx))
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// ---- the apps' routes ----

func (c *Component) Routes() {
	c.host.Handle("GET /api/v1/assistant/urgent-call", c.getUrgentSettings)
	c.host.Handle("PUT /api/v1/assistant/urgent-call", c.putUrgentSettings)
	c.host.Handle("POST /api/v1/assistant/urgent-call/test", c.postUrgentTest)
	c.host.Handle("POST /api/v1/assistant/urgent-call/undo-tighten", c.postUrgentUndoTighten)
	c.host.Handle("GET /api/v1/assistant/calls", c.listUrgentCalls)
	c.host.Handle("GET /api/v1/assistant/calls/{id}", c.getUrgentCall)
	c.host.Handle("POST /api/v1/assistant/calls/{id}/state", c.postUrgentCallState)
	c.host.Handle("POST /api/v1/assistant/calls/{id}/feedback", c.postUrgentCallFeedback)
}

func urgentErr(w http.ResponseWriter, status int, code string) {
	apierr.WriteCode(w, status, "urgent_call_"+code, i18n.Err("assistant-urgent_call."+code))
}

// urgentSettingsView is the settings as the app's Settings › Urgent calls shows them: how many matters rang today.
func (c *Component) writeUrgentSettings(w http.ResponseWriter, r *http.Request, set CallSettings) {
	today := 0
	if st := c.CallStore(); st != nil {
		if calls, err := st.UrgentCallsSince(r.Context(), c.startOfDay(r.Context(), time.Now())); err == nil {
			today = countedMatters(calls)
		}
	}
	if set.Triggers == nil {
		set.Triggers = defaultTriggers()
	}
	on := set.ringsComputers()
	set.RingComputers = &on // said either way, so a client shows the switch as it is
	rt, _ := c.loadRuntime(r.Context())
	apierr.WriteJSON(w, map[string]any{
		"settings":          set,
		"builtin":           builtinUrgentRules,
		"today":             today,
		"can_write":         requestrole.Full(r),
		"oncall_candidates": rt.Candidates,
	})
}

func (c *Component) getUrgentSettings(w http.ResponseWriter, r *http.Request) {
	set, err := c.Settings(r.Context())
	if err != nil {
		urgentErr(w, 503, "store")
		return
	}
	c.writeUrgentSettings(w, r, set)
}

func (c *Component) putUrgentSettings(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	st := c.host.Store()
	if st == nil {
		urgentErr(w, 503, "store")
		return
	}
	var set CallSettings
	if err := reqbody.Decode(w, r, &set, 32<<10); err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	if set.Check() != nil {
		urgentErr(w, 400, "invalid")
		return
	}
	var beforeEnabled bool
	// The whole document: it replaces a stored one this version cannot read (replaceSettings).
	saved, err := c.replaceSettings(r.Context(), func(cur *CallSettings) (bool, error) {
		beforeEnabled = cur.Enabled
		next := set
		if next.RingComputers == nil {
			next.RingComputers = cur.RingComputers // a client that does not know it keeps what was saved
		}
		if next.Triggers == nil {
			next.Triggers = cur.Triggers
			next.OncallP0BreakQuiet = cur.OncallP0BreakQuiet
		}
		// Auto-tightenings are managed only by auto-tighten and undo-tighten so PUT never wipes undo records silently (S7).
		next.AutoTightenings = cur.AutoTightenings
		*cur = next
		return true, nil
	})
	if err != nil {
		urgentErr(w, 503, "store")
		return
	}
	if beforeEnabled != saved.Enabled {
		c.host.ToolsChanged() // the urgent_call tool comes and goes with the switch
	}
	// The rules are in the assistant's instructions: instructionsLoop writes them within a minute, and the node starts
	// the conversation again with them (and the tool list) on its next idle message.
	c.writeUrgentSettings(w, r, saved)
}

// urgentCallView is a call as the phone and the conversation's record row show it.
func urgentCallView(c db.UrgentCall) map[string]any {
	v := map[string]any{"id": c.ID, "title": c.Title, "body": c.Body, "why": c.Why, "happening": c.Happening,
		"machine_id": c.MachineID, "conversation_id": c.Conversation, "interaction_id": c.InteractionID, "state": c.State,
		"attempt": c.Attempt, "created_at": c.CreatedAt, "seconds": c.Seconds, "outcome": c.Outcome, "transcript": c.Transcript}
	if c.RuleID != "" {
		v["rule"] = map[string]any{"id": c.RuleID, "text": c.RuleText}
	}
	if review := reviewOfCall(c); review != "" {
		// A review meeting's call (#19127): the phone opens the review and walks it, for at most max_seconds.
		v["kind"], v["review"], v["max_seconds"] = assistantwire.UrgentCallKindReview, review, ReviewCallMaxSeconds
	}
	for k, t := range map[string]*time.Time{"rang_at": c.RangAt, "answered_at": c.AnsweredAt, "ended_at": c.EndedAt} {
		if t != nil {
			v[k] = *t
		}
	}
	return v
}

// What urgent calls know of a review meeting's call (#19127; booked through appointments).
const (
	// ReviewCallMaxSeconds is how long the phone lets a review call last (the owner's choice, 2026-12-02): Persona
	// wraps up and hangs up then.
	ReviewCallMaxSeconds = 600
	ReviewBusy           = 15 * time.Minute
	ReviewReuse          = 14 * 24 * time.Hour
	// ReviewMatterPrefix starts a review call's matter; the review's id follows.
	ReviewMatterPrefix      = "review:"
	appointmentMatterPrefix = "appointment:"
)

// reviewOfCall is the weekly review a review meeting's call is about ("" for any other call).
func reviewOfCall(c db.UrgentCall) assistantwire.WeeklyReviewID {
	if c.Why != WhyReview {
		return ""
	}
	matter := strings.TrimPrefix(c.Matter, appointmentMatterPrefix)
	return assistantwire.WeeklyReviewID(strings.TrimPrefix(matter, ReviewMatterPrefix))
}

// urgentListDays and urgentListMax bound GET /api/v1/assistant/calls: the calls a conversation shows as record rows.
const (
	urgentListDays = 30
	urgentListMax  = 50
)

// listUrgentCalls is a conversation's urgent calls of the last 30 days, oldest first (?conversation=<id>), for the
// record rows in the conversation; test calls are left out.
func (s *Component) listUrgentCalls(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	conv := r.URL.Query().Get("conversation")
	if conv == "" {
		urgentErr(w, 400, "invalid")
		return
	}
	st := s.CallStore()
	if st == nil {
		urgentErr(w, 503, "store")
		return
	}
	calls, err := st.UrgentCallsSince(r.Context(), time.Now().Add(-urgentListDays*24*time.Hour))
	if err != nil {
		urgentErr(w, 503, "store")
		return
	}
	out := []map[string]any{}
	rt, _ := s.loadRuntime(r.Context())
	for _, c := range calls {
		if c.Conversation == conv && c.Why != WhyTest {
			out = append(out, s.enrichCallView(r.Context(), urgentCallView(c), c, rt))
		}
	}
	if len(out) > urgentListMax {
		out = out[len(out)-urgentListMax:]
	}
	apierr.WriteJSON(w, map[string]any{"calls": out})
}

func (s *Component) getUrgentCall(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	st := s.CallStore()
	if st == nil {
		urgentErr(w, 503, "store")
		return
	}
	c, ok, err := st.UrgentCall(r.Context(), r.PathValue("id"))
	switch {
	case err != nil:
		urgentErr(w, 503, "store")
	case !ok:
		urgentErr(w, 404, "not_found")
	default:
		rt, _ := s.loadRuntime(r.Context())
		apierr.WriteJSON(w, s.enrichCallView(r.Context(), urgentCallView(c), c, rt))
	}
}

// What a phone reports about a call (POST /api/v1/assistant/calls/{id}/state).
const (
	CallRinging   = "ringing"
	CallAnswered  = "answered"
	CallDeclined  = "declined"
	CallMissed    = "missed"
	CallEnded     = "ended"
	CallFailed    = "failed"
	CallCancelled = "cancelled"
	callSeen      = "seen" // the owner opened the matter from a missed call's notification: no more reminders
)

// Limits of what a phone reports.
const (
	callTranscriptMax = 20000 // runes
	callOutcomeMax    = 500
	callSecondsMax    = 4 * 3600
)

func (s *Component) postUrgentCallState(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	st := s.CallStore()
	if st == nil {
		urgentErr(w, 503, "store")
		return
	}
	var body struct {
		State      string `json:"state"`
		Seconds    int    `json:"seconds"`
		Outcome    string `json:"outcome"`
		Transcript string `json:"transcript"`
	}
	if err := reqbody.Decode(w, r, &body, 256<<10); err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	switch body.State {
	case CallAnswered, CallDeclined, CallMissed, CallEnded, callSeen:
	default:
		urgentErr(w, 400, "invalid")
		return
	}
	report := callReport{state: body.State, seconds: min(max(body.Seconds, 0), callSecondsMax),
		outcome: textfmt.Cut(strings.TrimSpace(body.Outcome), callOutcomeMax), transcript: textfmt.Cut(strings.TrimSpace(body.Transcript), callTranscriptMax)}
	now := time.Now()
	c, err := s.reportCall(r.Context(), st, r.PathValue("id"), report, now)
	switch {
	case errors.Is(err, errCallNotFound):
		urgentErr(w, 404, "not_found")
	case errors.Is(err, errCallState):
		urgentErr(w, 409, "state")
	case err != nil:
		urgentErr(w, 503, "store")
	default:
		if reviewOfCall(c) != "" { // a review meeting's call is on the device that answered it (live_calls.go)
			s.host.ReviewCallLive(r.Context(), c, body.State, wireids.DeviceID(r.Header.Get(extwire.HeaderDevice)), now)
		}
		apierr.WriteJSON(w, urgentCallView(c))
	}
}

// postUrgentTest rings the phones once with a test call (Settings › Urgent calls › Test call): not a matter, never
// retried or followed by a push, and outside the day's count.
func (s *Component) postUrgentTest(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		urgentErr(w, 403, "read_only")
		return
	}
	st := s.CallStore()
	if st == nil {
		urgentErr(w, 503, "store")
		return
	}
	machine, main := s.host.MainConversation(r.Context())
	l := s.host.Lang(r.Context())
	now := time.Now()
	c := db.UrgentCall{ID: "call_" + randomHex(8), MachineID: machine, Conversation: main, Matter: "test:" + randomHex(4),
		Title: i18n.T(l, "assistant-urgent_call.test_title"), Body: i18n.T(l, "assistant-urgent_call.test_body"), Why: WhyTest,
		State: CallRinging, Attempt: 1, CreatedAt: now}
	res, err := s.RingNew(r.Context(), st, &c, now)
	if err != nil {
		urgentErr(w, 503, "store")
		return
	}
	apierr.WriteJSON(w, map[string]any{"call": urgentCallView(c), "devices": res.Devices, "reason": res.Reason})
}
