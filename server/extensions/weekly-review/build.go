package weeklyreview

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type facts struct {
	todosOn, assistantOn bool
	todos                []todo
	todosErr             error
	messages             []wire.ActivityHour
	messagesErr          error

	content   contentOn
	digests   []digest
	digestErr error
}

func (inputs facts) todosRead() bool    { return inputs.todosOn && inputs.todosErr == nil }
func (inputs facts) messagesRead() bool { return inputs.assistantOn && inputs.messagesErr == nil }
func (inputs facts) digestsRead() bool  { return inputs.content.any() && len(inputs.digests) > 0 }

func (inputs facts) narrate() bool {
	return inputs.digestsRead() && !errors.Is(inputs.digestErr, errSummarize)
}

func (inputs facts) nothingRead() bool {
	return (inputs.todosOn || inputs.assistantOn || inputs.content.any()) && !inputs.todosRead() && !inputs.messagesRead() && !inputs.digestsRead()
}

const (
	doneItems    = 10
	stuckItems   = 8
	effortBars   = 6
	stuckAfter   = 72 * time.Hour
	rhythmWindow = 3
)

func pagesOf(lang string, loc *time.Location, from, to time.Time, inputs facts) ([]reviewPage, []reviewSourceUse) {
	translate := func(key string, args ...arguments) string { return textFor(lang, key, args...) }

	var done, created, stuck, worked []todo
	if inputs.todosRead() {
		for _, td := range inputs.todos {
			in := func(at time.Time) bool { return !at.IsZero() && !at.Before(from) && at.Before(to) }
			if !td.Cancelled && in(td.Closed) {
				done = append(done, td)
			}
			if in(td.Created) {
				created = append(created, td)
			}
			if td.Closed.IsZero() && td.Created.Before(to) && to.Sub(td.Updated) >= stuckAfter {
				stuck = append(stuck, td)
			}
			if in(td.Created) || in(td.Closed) || (td.Closed.IsZero() && in(td.Updated)) {
				worked = append(worked, td)
			}
		}
	}

	var pages []reviewPage
	summary := reviewPage{Kind: reviewPageKindSummary, Title: translate("page_summary")}
	switch {
	case inputs.todosRead():
		summary.Lead = translate("lead_summary", arguments{"done": strconv.Itoa(len(done)), "new": strconv.Itoa(len(created))})
		summary.Measures = append(summary.Measures,
			reviewMeasure{Label: translate("measure_done"), Value: len(done), Unit: reviewUnitTodos},
			reviewMeasure{Label: translate("measure_new"), Value: len(created), Unit: reviewUnitTodos})
	case inputs.messagesRead():
		summary.Lead = translate("lead_summary_messages", arguments{"count": strconv.Itoa(messageCount(inputs.messages))})
	case inputs.digestsRead():
		summary.Lead = translate("lead_summary_days", arguments{"count": strconv.Itoa(len(inputs.digests))})
	default:
		summary.Lead = translate("lead_summary_empty")
	}
	if inputs.messagesRead() {
		summary.Measures = append(summary.Measures, reviewMeasure{
			Label: translate("measure_messages"), Value: messageCount(inputs.messages), Unit: reviewUnitMessages})
	}
	pages = append(pages, summary)

	if inputs.todosRead() {
		pages = append(pages, donePage(translate, loc, done), stuckPage(translate, to, stuck), effortPage(translate, worked))
	}
	if inputs.messagesRead() {
		pages = append(pages, rhythmPage(translate, loc, from, to, inputs.messages))
	}
	sourcesPage, uses := sourcesOf(translate, loc, from, to, inputs)
	return append(pages, sourcesPage), uses
}

func donePage(translate func(string, ...arguments) string, loc *time.Location, done []todo) reviewPage {
	page := reviewPage{Kind: reviewPageKindDone, Title: translate("page_done")}
	slices.SortFunc(done, func(left, right todo) int {
		return cmp.Or(right.Closed.Compare(left.Closed), strings.Compare(left.ID, right.ID))
	})
	if len(done) == 0 {
		page.Lead = translate("lead_done_none")
		return page
	}
	for position, td := range done {
		if position == doneItems {
			page.More = len(done) - doneItems
			break
		}
		page.Items = append(page.Items, reviewItem{Text: td.Title, Project: td.Project, At: stamp(td.Closed, loc)})
	}
	return page
}

func stuckPage(translate func(string, ...arguments) string, to time.Time, stuck []todo) reviewPage {
	page := reviewPage{Kind: reviewPageKindStuck, Title: translate("page_stuck")}
	slices.SortFunc(stuck, func(left, right todo) int {
		return cmp.Or(left.Updated.Compare(right.Updated), strings.Compare(left.ID, right.ID))
	})
	if len(stuck) == 0 {
		page.Lead = translate("lead_stuck_none")
		return page
	}
	page.Lead = translate("lead_stuck", arguments{"count": strconv.Itoa(len(stuck))})
	for position, td := range stuck {
		if position == stuckItems {
			page.More = len(stuck) - stuckItems
			break
		}
		days := int(to.Sub(td.Updated) / (24 * time.Hour))
		page.Items = append(page.Items, reviewItem{
			Text: td.Title, Project: td.Project, Detail: translate("stuck_days", arguments{"count": strconv.Itoa(days)})})
	}
	return page
}

func effortPage(translate func(string, ...arguments) string, worked []todo) reviewPage {
	page := reviewPage{Kind: reviewPageKindEffort, Title: translate("page_effort")}
	if len(worked) == 0 {
		page.Lead = translate("lead_effort_none")
		return page
	}
	count := map[string]int{}
	for _, td := range worked {
		count[td.Project]++
	}
	projects := make([]string, 0, len(count))
	for name := range count {
		projects = append(projects, name)
	}
	slices.SortFunc(projects, func(left, right string) int {
		return cmp.Or(count[right]-count[left], noProjectLast(left, right), strings.Compare(left, right))
	})
	label := func(project string) string {
		if project == "" {
			return translate("no_project")
		}
		return project
	}
	rest := 0
	for position, name := range projects {
		if position >= effortBars-1 && len(projects) > effortBars {
			rest += count[name]
			continue
		}
		page.Measures = append(page.Measures, reviewMeasure{
			Label: label(name), Value: count[name], Unit: reviewUnitTodos})
	}
	if rest > 0 {
		page.Measures = append(page.Measures, reviewMeasure{
			Label: translate("other_projects"), Value: rest, Unit: reviewUnitTodos})
	}
	top := projects[0]
	page.Lead = translate("lead_effort", arguments{"project": label(top), "share": strconv.Itoa(count[top] * 100 / len(worked))})
	return page
}

func rhythmPage(translate func(string, ...arguments) string, loc *time.Location, from, to time.Time, messages []wire.ActivityHour) reviewPage {
	page := reviewPage{Kind: reviewPageKindRhythm, Title: translate("page_rhythm")}
	first := from.In(loc)
	last := to.In(loc).Add(-time.Nanosecond)
	index := map[string]int{}
	for day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, loc); !day.After(last); day = day.AddDate(0, 0, 1) {
		date := day.Format(time.DateOnly)
		index[date] = len(page.Days)
		page.Days = append(page.Days, reviewDay{Date: date, Hours: make([]int, 24)})
	}
	var byHour [24]int
	for _, message := range messages {
		if position, ok := index[message.Date]; ok {
			page.Days[position].Hours[message.Hour] += message.Count
			byHour[message.Hour] += message.Count
		}
	}
	if messageCount(messages) == 0 {
		page.Lead = translate("lead_rhythm_none")
		return page
	}
	best, start := -1, 0
	for hour := 0; hour+rhythmWindow <= 24; hour++ {
		sum := 0
		for offset := hour; offset < hour+rhythmWindow; offset++ {
			sum += byHour[offset]
		}
		if sum > best {
			best, start = sum, hour
		}
	}
	clock := func(hour int) string { return time.Date(2000, 1, 1, hour%24, 0, 0, 0, time.UTC).Format("15:04") }
	page.Lead = translate("lead_rhythm", arguments{"count": strconv.Itoa(messageCount(messages)), "from": clock(start), "to": clock(start + rhythmWindow)})
	return page
}

func sourcesOf(translate func(string, ...arguments) string, loc *time.Location, from, to time.Time, inputs facts) (reviewPage, []reviewSourceUse) {
	const at = "2006-01-02 15:04"
	page := reviewPage{
		Kind: reviewPageKindSources, Title: translate("page_sources"),
		Lead: translate("lead_sources", arguments{"from": from.In(loc).Format(at), "to": to.In(loc).Format(at)}),
	}
	use := func(source reviewSource, on bool, err error, total int, name, detail string) reviewSourceUse {
		usage := reviewSourceUse{Source: source}
		switch {
		case !on:
			usage.Note = translate("source_off")
		case errors.Is(err, errIncompleteActivity):
			usage.Note = translate("source_incomplete")
		case err != nil:
			usage.Note = translate("source_failed")
		default:
			usage.Used, usage.Count = true, total
		}
		item := reviewItem{Text: name, Detail: detail}
		if !usage.Used {
			item.Detail = usage.Note
		}
		page.Items = append(page.Items, item)
		return usage
	}

	var sum digest
	for _, day := range inputs.digests {
		sum.Words, sum.Agents, sum.ChatDays = sum.Words+day.Words, sum.Agents+day.Agents, sum.ChatDays+day.ChatDays
		sum.Lines, sum.Meetings = sum.Lines+day.Lines, sum.Meetings+day.Meetings
		for _, source := range day.Missing {
			if !slices.Contains(sum.Missing, source) {
				sum.Missing = append(sum.Missing, source)
			}
		}
	}
	var digestErr error
	if len(inputs.digests) == 0 {
		digestErr = inputs.digestErr
	}
	content := func(source reviewSource, on bool, total int, name, detail string) reviewSourceUse {
		usage := use(source, on, digestErr, total, name, detail)
		if on && slices.Contains(sum.Missing, source) {
			usage.Note = translate("source_incomplete")
			page.Items[len(page.Items)-1].Detail = usage.Note
		} else if on && errors.Is(inputs.digestErr, errSummarize) {
			usage.Note = translate("source_unsummarized")
			page.Items[len(page.Items)-1].Detail = usage.Note
		}
		return usage
	}
	uses := []reviewSourceUse{
		use(reviewSourceTodos, inputs.todosOn, inputs.todosErr, len(inputs.todos),
			translate("source_todos"), translate("source_todos_detail", arguments{"count": strconv.Itoa(len(inputs.todos))})),
		use(reviewSourceAssistant, inputs.assistantOn, inputs.messagesErr, messageCount(inputs.messages),
			translate("source_assistant"), translate("source_assistant_detail")),
		content(reviewSourceConversations, inputs.content.conversations, sum.Words,
			translate("source_conversations"), translate("source_conversations_detail", arguments{"count": strconv.Itoa(sum.Words)})),
		content(reviewSourceAgents, inputs.content.agents, sum.Agents,
			translate("source_agents"), translate("source_agents_detail", arguments{"count": strconv.Itoa(sum.Agents)})),
		content(reviewSourceChats, inputs.content.chats, sum.ChatDays,
			translate("source_chats"), translate("source_chats_detail", arguments{"count": strconv.Itoa(sum.ChatDays)})),
		content(reviewSourceKnowledge, inputs.content.knowledge, sum.Lines+sum.Meetings,
			translate("source_knowledge"), translate("source_knowledge_detail", arguments{"lines": strconv.Itoa(sum.Lines), "meetings": strconv.Itoa(sum.Meetings)})),
	}
	return page, uses
}

func noProjectLast(left, right string) int {
	switch {
	case left == "" && right != "":
		return 1
	case left != "" && right == "":
		return -1
	}
	return 0
}
