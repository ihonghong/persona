package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	digestKey = "digest."

	digestKeptDays = 35

	digestAfter = 3 * time.Hour

	digestRetry   = time.Hour
	digestTimeout = 2 * time.Minute

	digestTokens  = 900
	digestTextMax = 2000
)

var errSummarize = errors.New("the model could not condense the day")
var errIncompleteActivity = errors.New("incomplete activity")

type contentOn struct {
	conversations, agents, chats, knowledge bool
}

func contentOf(source reviewSettingsSources) contentOn {
	return contentOn{conversations: source.Conversations, agents: source.Agents, chats: source.Chats, knowledge: source.Knowledge}
}

func (sources contentOn) any() bool {
	return sources.conversations || sources.agents || sources.chats || sources.knowledge
}

func (sources contentOn) key() string {
	var key strings.Builder
	for _, source := range []struct {
		on   bool
		flag byte
	}{{sources.conversations, 'c'}, {sources.agents, 'A'}, {sources.chats, 'g'}, {sources.knowledge, 'k'}} {
		if source.on {
			key.WriteByte(source.flag)
		}
	}
	return key.String()
}

type digest struct {
	Timezone   string `json:"timezone"`
	Language   string `json:"language"`
	Date       string `json:"date"`
	Text       string `json:"text"`
	Read       string `json:"read"`
	Words      int    `json:"words"`
	AgentWords int    `json:"agent_words,omitempty"`
	Agents     int    `json:"agents"`
	ChatDays   int    `json:"chat_days"`
	Lines      int    `json:"lines"`
	Meetings   int    `json:"meetings"`
	// Missing are the sources a bound cut short that day: the digest is made from what was read, never dropped.
	Missing []reviewSource `json:"missing,omitempty"`
	Made    string         `json:"made"`
}

func (svc *service) weekDigests(ctx context.Context, on contentOn, lang string, loc *time.Location, from, until time.Time) ([]digest, error) {
	loc = zoneOrUTC(loc)
	from, until = from.In(loc), until.In(loc)
	var out []digest
	var incomplete error
	for day := from; day.Before(until); day = day.AddDate(0, 0, 1) {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		entry, err := svc.digestFor(ctx, on, lang, loc, day, until)
		if err != nil {
			log.Printf("digest %s: %v", day.Format(time.DateOnly), err)
			incomplete = errors.Join(incomplete, err)
			continue
		}
		out = append(out, entry)
	}
	return out, incomplete
}

func (svc *service) digestFor(ctx context.Context, on contentOn, lang string, loc *time.Location, day, until time.Time) (digest, error) {
	loc = zoneOrUTC(loc)
	day, until = day.In(loc), until.In(loc)
	date := day.Format(time.DateOnly)
	end := day.AddDate(0, 0, 1)
	whole := !end.After(until)
	if whole {
		if raw, _, err := svc.load(ctx, digestKey+date); err == nil && len(raw) > 0 && string(raw) != "null" {
			var kept digest
			if json.Unmarshal(raw, &kept) == nil && kept.Read == on.key() && kept.Timezone == loc.String() && kept.Language == lang {
				return kept, nil
			}
		}
	} else {
		end = until
	}
	ev, entry, err := svc.evidence(ctx, on, day, end)
	if err != nil {
		return entry, err
	}
	entry.Date, entry.Read = date, on.key()
	entry.Timezone, entry.Language = loc.String(), lang
	if ev.any() {
		user, _ := json.Marshal(ev)
		cctx, cancel := context.WithTimeout(ctx, digestTimeout)
		text, err := svc.summarize(cctx, "digest", renderPrompt("digest", promptData{Language: languageName(lang)}), user, digestTokens, digestTimeout)
		cancel()
		if err != nil {
			return entry, fmt.Errorf("%w: %v", errSummarize, err)
		}
		entry.Text = clip(strings.TrimSpace(text), digestTextMax)
	}
	entry.Made = stamp(svc.now(), loc)
	if whole {
		if err := svc.keepDigest(ctx, day, entry); err != nil {
			return entry, err
		}
	}
	return entry, nil
}

func (svc *service) digestDaily(ctx context.Context) {
	set, _, err := svc.settings(ctx)
	if err != nil {
		return
	}
	on := contentOf(set.Sources)
	if !set.Enabled || !on.any() {
		return
	}
	loc := svc.loc
	now := svc.now()
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	day := today.AddDate(0, 0, -1)
	date := day.Format(time.DateOnly)
	key := date + on.key() + ":" + loc.String() + ":" + svc.lang
	if now.Sub(today) < digestAfter || svc.digested == key || now.Before(svc.digestRetryAt) {
		return
	}
	if _, err := svc.digestFor(ctx, on, svc.lang, loc, day, today); err != nil {
		if ctx.Err() == nil {
			log.Printf("digest %s: %v", date, err)
			svc.digestRetryAt = now.Add(digestRetry)
		}
		return
	}
	svc.digested = key
}

type evidence struct {
	Date       string               `json:"date"`
	Words      []evidenceWords      `json:"owner_wrote,omitempty"`
	AgentWords []evidenceAgentWords `json:"owner_told_agents,omitempty"`
	Agents     []evidenceAgent      `json:"agents_concluded,omitempty"`
	Chats      []evidenceChat       `json:"chats,omitempty"`
	Lines      []evidenceLine       `json:"project_timelines,omitempty"`
	Meetings   []evidenceMinute     `json:"meetings,omitempty"`
	Incomplete []string             `json:"incomplete,omitempty"`
}

type evidenceWords struct {
	At           string `json:"at"`
	Conversation string `json:"conversation"`
	Text         string `json:"text"`
}

type evidenceAgentWords struct {
	At    string `json:"at"`
	Agent string `json:"agent"`
	Text  string `json:"text"`
}

type evidenceAgent struct {
	At    string `json:"at"`
	Agent string `json:"agent"`
	Line  string `json:"line"`
}

type evidenceChat struct {
	Chat  string   `json:"chat"`
	Kind  string   `json:"kind"`
	Lines []string `json:"lines"`
}

type evidenceLine struct {
	Project string `json:"project"`
	Line    string `json:"line"`
}

type evidenceMinute struct {
	Title     string   `json:"title"`
	At        string   `json:"at"`
	Points    []string `json:"points,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
	Actions   []string `json:"actions,omitempty"`
}

func (data evidence) any() bool {
	return len(data.Words)+len(data.AgentWords)+len(data.Agents)+len(data.Chats)+len(data.Lines)+len(data.Meetings) > 0
}

// evidence is the day's activity for the digest. A source the hub cut short still counts with what it returned: a busy
// day is always cut short (the Agents' turns keep a few per Agent), so treating that as a failure loses the day for
// good. The cut-short parts are named for the model and kept on the digest as its missing sources.
func (svc *service) evidence(ctx context.Context, on contentOn, from, to time.Time) (evidence, digest, error) {
	ev := evidence{Date: from.Format(time.DateOnly)}
	var entry digest
	clock := func(at time.Time) string { return at.In(from.Location()).Format("15:04") }
	cut := func(result wire.ActivityReadResult, source reviewSource, part string) {
		if !result.Truncated {
			return
		}
		ev.Incomplete = append(ev.Incomplete, part)
		if !slices.Contains(entry.Missing, source) {
			entry.Missing = append(entry.Missing, source)
		}
	}
	if on.conversations {
		words, err := svc.activity(ctx, wire.ActivityReadParamsOwnerWords, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read what the owner wrote to Persona: %w", err)
		}
		cut(words, reviewSourceConversations, "owner_wrote")
		for _, word := range words.Words {
			ev.Words = append(ev.Words, evidenceWords{At: clock(word.At), Conversation: word.Conversation, Text: word.Text})
		}
		entry.Words = len(words.Words)
	}
	if on.agents {

		words, err := svc.activity(ctx, wire.ActivityReadParamsOwnerAgentWords, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read what the owner sent their Agents: %w", err)
		}
		cut(words, reviewSourceAgents, "owner_told_agents")
		for _, word := range words.AgentWords {
			ev.AgentWords = append(ev.AgentWords, evidenceAgentWords{At: clock(word.At), Agent: word.Agent, Text: word.Text})
		}
		entry.AgentWords = len(words.AgentWords)
		lines, err := svc.activity(ctx, wire.ActivityReadParamsAgentConclusions, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read the Agents' turns: %w", err)
		}
		cut(lines, reviewSourceAgents, "agents_concluded")
		for _, conclusion := range lines.Conclusions {
			ev.Agents = append(ev.Agents, evidenceAgent{At: clock(conclusion.At), Agent: conclusion.Agent, Line: conclusion.Line})
		}
		entry.Agents = len(lines.Conclusions)
	}
	if on.chats {
		days, err := svc.activity(ctx, wire.ActivityReadParamsChatDays, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read the chats: %w", err)
		}
		cut(days, reviewSourceChats, "chats")
		for _, chat := range days.Days {
			ev.Chats = append(ev.Chats, evidenceChat{Chat: chat.Chat, Kind: string(chat.Kind), Lines: chat.Lines})
		}
		entry.ChatDays = len(days.Days)
	}
	if on.knowledge {
		lines, err := svc.activity(ctx, wire.ActivityReadParamsProjectActivity, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read the project timelines: %w", err)
		}
		cut(lines, reviewSourceKnowledge, "project_timelines")
		for _, project := range lines.Projects {
			ev.Lines = append(ev.Lines, evidenceLine{Project: project.Project, Line: project.Line})
		}
		meetings, err := svc.activity(ctx, wire.ActivityReadParamsMeetingMinutes, from, to)
		if err != nil {
			return ev, entry, fmt.Errorf("read the meetings: %w", err)
		}
		cut(meetings, reviewSourceKnowledge, "meetings")
		for _, meeting := range meetings.Meetings {
			ev.Meetings = append(ev.Meetings, evidenceMinute{Title: meeting.Title, At: clock(meeting.At), Points: meeting.Points, Decisions: meeting.Decisions, Actions: meeting.Actions})
		}
		entry.Lines, entry.Meetings = len(lines.Projects), len(meetings.Meetings)
	}
	return ev, entry, nil
}

func languageName(lang string) string {
	switch lang {
	case "en":
		return "English"
	case "ja":
		return "日本語"
	}
	return ""
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && text[limit]&0xC0 == 0x80 {
		limit--
	}
	return text[:limit]
}
