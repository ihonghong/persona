package github

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// tagsOf is what a notification's thing is about: its repository, who made the newest move (a person's PR / issue
// move; CI has nobody), a CI failure's branch.
func tagsOf(n Notification, run CIRun, kind wire.InboxKind, sender string) []wire.Tag {
	repo := n.Repository.FullName
	tags := []wire.Tag{{Key: "repo", Value: strings.ToLower(repo), Name: repo}}
	if kind == wire.InboxCIFailed {
		return append(tags, wire.Tag{Key: "branch", Value: run.Branch(), Name: run.Branch()})
	}
	if sender != "" {
		tags = append(tags, wire.Tag{Key: "sender", Value: strings.ToLower(sender), Name: sender})
	}
	return tags
}

// classify says whether a notification is for the inbox: its kind and its tag. The tier is the rules' (describe,
// describeCI).
func classify(n Notification) (kind wire.InboxKind, label string) {
	switch n.Reason {
	case "review_requested":
		return wire.InboxReviewRequested, "请你 review"
	case "mention":
		return wire.InboxMention, "@我"
	case "team_mention":
		return wire.InboxTeamMention, "@了你的团队"
	case "assign":
		return wire.InboxAssign, "分配给你"
	case "author":
		if n.Subject.Type == wire.SubjectPullRequest {
			return wire.InboxAuthor, "你的 PR 有新动静"
		}
		if n.Subject.Type == wire.SubjectIssue {
			return wire.InboxAuthor, "你的 issue 有新动静"
		}
	case "ci_activity":
		if n.Subject.Type == wire.SubjectCheckSuite || n.Subject.URL == "" {
			return wire.InboxCIFailed, "CI 失败"
		}
	}
	return "", ""
}

// move is a comment or a review, for the preview and the context.
type move struct {
	id              string
	who, verb, text string
	at              time.Time
	bot             bool
	state           string // a review's: APPROVED, CHANGES_REQUESTED, COMMENTED
	by              User   // who made it, for the row's picture (rowAvatar)
}

// describe reads what the notification is about: the PR / issue, its newest comments and reviews, whether it is
// over (merged, closed, the review request withdrawn) or the user has answered.
func (c *Poller) describe(ctx context.Context, n Notification, me, previousLast string, epoch uint64) (wire.InboxThing, error) {
	t := wire.InboxThing{Title: n.Subject.Title, At: n.UpdatedAt}
	repo, number, ok := Subject(n.Subject.URL)
	if !ok { // a CI run: there is nothing to read or answer, only the failure to look at
		t.Sender, t.Preview, t.URL = "GitHub Actions", n.Subject.Title, n.Repository.HTMLURL+"/actions"
		t.Context = fmt.Sprintf("仓库 %s 的 CI（GitHub Actions）：%s", n.Repository.FullName, n.Subject.Title)
		t.Avatar = c.ownerAvatar(ctx, n)
		return t, nil
	}
	var it struct {
		Title string           `json:"title"`
		State wire.ThreadState `json:"state"`
		Head  struct {
			SHA string `json:"sha"`
		} `json:"head"`
		User           User   `json:"user"`
		Body           string `json:"body"`
		HTMLURL        string `json:"html_url"`
		Comments       int    `json:"comments"`
		ReviewComments int    `json:"review_comments"`
		Merged         bool   `json:"merged"`
		Locked         bool   `json:"locked"`
		Reviewers      []User `json:"requested_reviewers"`
		Teams          []struct {
			Slug string `json:"slug"`
		} `json:"requested_teams"`
	}
	pr := n.Subject.Type == wire.SubjectPullRequest
	path := fmt.Sprintf("/repos/%s/issues/%s", repo, number)
	if pr {
		path = fmt.Sprintf("/repos/%s/pulls/%s", repo, number)
	}
	if _, err := c.request.get(ctx, path, &it); err != nil {
		return t, err
	}
	if pr { // a PR's conversation comments are counted on its issue
		var iss struct {
			Comments int `json:"comments"`
		}
		if _, err := c.request.get(ctx, fmt.Sprintf("/repos/%s/issues/%s", repo, number), &iss); err != nil {
			return t, err
		}
		it.Comments = iss.Comments
	}
	var moves, messages, legacyMessages []move
	var latestInlineAt time.Time
	cs, err := c.latestIssueComments(ctx, repo, number, it.Comments)
	if err != nil {
		return t, err
	}
	for _, cm := range cs {
		message := move{id: fmt.Sprintf("comment:%d", cm.ID), who: cm.User.DisplayName(), text: strings.TrimSpace(cm.Body), at: cm.CreatedAt, bot: cm.User.IsBot(), by: cm.User}
		moves = append(moves, message)
		messages = append(messages, message)
	}
	reviewed := false
	if pr {
		// Reviews come oldest first with no count on the PR: the Link header names the last page, which holds the newest.
		var rs []Remark
		h, err := c.request.get(ctx, fmt.Sprintf("/repos/%s/pulls/%s/reviews?per_page=100", repo, number), &rs)
		if err != nil {
			return t, err
		}
		last, err := ListLastPage(strings.Join(h.Values("Link"), ", "))
		if err != nil {
			return t, err
		}
		if last > 1 {
			var tail []Remark
			if _, err := c.request.get(ctx, fmt.Sprintf("/repos/%s/pulls/%s/reviews?per_page=100&page=%d", repo, number, last), &tail); err != nil {
				return t, err
			}
			rs = append(rs, tail...)
		}
		for _, r := range rs {
			verb := reviewVerb(r.State)
			if verb == "" || r.SubmittedAt.IsZero() {
				continue
			}
			message := move{id: fmt.Sprintf("review:%d", r.ID), who: r.User.DisplayName(), verb: verb, text: strings.TrimSpace(r.Body), at: r.SubmittedAt, bot: r.User.IsBot(), state: r.State, by: r.User}
			messages = append(messages, message)
			if Mine(r.User.Login, me) {
				reviewed = true
			}
			if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
				continue
			}
			moves = append(moves, message)
		}
		// A review can consist entirely of comments on lines. They live on the pull request's comments endpoint.
		if it.ReviewComments > 0 {
			legacyMessages = messages
			var lines []Remark
			path := fmt.Sprintf("/repos/%s/pulls/%s/comments?sort=created&direction=desc&per_page=100", repo, number)
			if _, err := c.request.get(ctx, path, &lines); err != nil {
				return t, err
			}
			for _, cm := range lines {
				if text := strings.TrimSpace(cm.Body); text != "" && !cm.CreatedAt.IsZero() {
					if cm.CreatedAt.After(latestInlineAt) {
						latestInlineAt = cm.CreatedAt
					}
					message := move{id: fmt.Sprintf("review-comment:%d", cm.ID), who: cm.User.DisplayName(), text: text, at: cm.CreatedAt, bot: cm.User.IsBot(), by: cm.User}
					moves, messages = append(moves, message), append(messages, message)
				}
			}
		}
	}
	sort.SliceStable(moves, func(i, j int) bool { return moves[i].at.Before(moves[j].at) })
	t.Avatar = c.rowAvatar(ctx, moves, it.User, n, me)

	what := "issue"
	if pr {
		what = "PR"
	}
	ref := ThreadRef(repo, number)
	t.Title, t.URL = it.Title, it.HTMLURL
	if pr {
		t.HeadOID = wire.CommitOID(it.Head.SHA)
	}
	t.ReplyTo, t.CanReply = "评论到 "+ref+"（仓库可见的人都能看到）", !it.Locked
	t.Sender, t.Preview = it.User.String(), FirstLine(it.Body)
	if !strings.HasPrefix(UnmarkedLast(previousLast), MessageLastPrefix) {
		previousLast = c.io.PreviousLast(ctx, ref)
	}
	lastStamp, newestID := newestMessageLast(messages, previousLast)
	t.Last = lastStamp
	// 0.5.7 had no login epoch or inline comments in its cursor. An inline reply
	// newer than the notification can be real activity that arrived during this read.
	if epoch == 0 && !latestInlineAt.IsZero() && !latestInlineAt.After(n.UpdatedAt) {
		if legacy, _ := newestMessageLast(legacyMessages, previousLast); legacy != lastStamp && !strings.Contains(legacy, `"review-comment:`) {
			t.LegacyLast = legacy
		}
	}
	var last move
	if len(moves) > 0 {
		last = moves[len(moves)-1]
		for i := len(moves) - 1; newestID != "" && i >= 0; i-- {
			if moves[i].id == newestID {
				last = moves[i]
				break
			}
		}
		t.Sender, t.Preview = last.who, strings.TrimSpace(last.verb+" "+FirstLine(last.text))
	}

	switch {
	case it.Merged || it.State == wire.ThreadClosed:
		t.Done = "read"
	case len(moves) > 0 && SameAccount(strings.TrimSuffix(last.who, " (bot)"), me):
		t.Done = "replied"
	case n.Reason == "review_requested" && len(it.Teams) == 0 && !hasLogin(it.Reviewers, me):
		// no longer asked: reviewed (answered) or the request withdrawn
		if reviewed {
			t.Done = "replied"
		} else {
			t.Done = "read"
		}
	}

	var latest *move
	if len(moves) > 0 {
		latest = &last
	}
	t.Tier, t.Why = tierOfMove(n.Reason, it.User, latest)

	var b strings.Builder
	t.ThreadState = it.State
	if it.Merged {
		t.ThreadState = wire.ThreadMerged
	}
	fmt.Fprintf(&b, "GitHub %s %s：%s\n状态：%s · 作者 %s", what, ref, it.Title, t.ThreadState, it.User)
	if len(it.Reviewers) > 0 {
		names := make([]string, len(it.Reviewers))
		for i, reviewer := range it.Reviewers {
			names[i] = reviewer.String()
		}
		fmt.Fprintf(&b, " · 等这些人 review：%s", strings.Join(names, ", "))
	}
	fmt.Fprintf(&b, "\n%s\n\n描述：\n", it.HTMLURL)
	if body := strings.TrimSpace(it.Body); body != "" {
		writeContext(&b, body, 1500)
	} else {
		b.WriteString("（没有描述）")
	}
	if len(moves) > 0 {
		from := max(0, len(moves)-contextMoves)
		fmt.Fprintf(&b, "\n\n最近的评论和 review（旧的在前，共 %d 条）：", len(moves))
		for _, mv := range moves[from:] {
			when := "?"
			if !mv.at.IsZero() {
				when = mv.at.UTC().Format("2006-01-02 15:04Z")
			}
			fmt.Fprintf(&b, "\n\n%s %s", when, mv.who)
			if mv.verb != "" {
				b.WriteString(" " + mv.verb)
			}
			if mv.text != "" {
				b.WriteString("：\n")
				writeContext(&b, mv.text, 600)
			}
		}
	}
	t.Context = b.String()
	return t, nil
}

// latestIssueComments reads the newest comments on an issue or PR, following Link pagination when
// the reported comment count lags behind, recovering via page 1 when an overestimated page is empty,
// and backfilling the preceding page when the final page has fewer than contextMoves entries.
func (c *Poller) latestIssueComments(ctx context.Context, repo, number string, count int) ([]Remark, error) {
	base := fmt.Sprintf("/repos/%s/issues/%s/comments?per_page=100&page=", repo, number)
	var cs []Remark
	page := max(1, (count+99)/100)
	h, err := c.request.get(ctx, base+strconv.Itoa(page), &cs)
	if err != nil {
		return nil, err
	}
	last, err := ListLastPage(strings.Join(h.Values("Link"), ", "))
	if err != nil {
		return nil, err
	}
	var cachedPage int
	var cached []Remark
	if last > page {
		cachedPage, cached = page, cs
		cs = nil
		if _, err := c.request.get(ctx, base+strconv.Itoa(last), &cs); err != nil {
			return nil, err
		}
		page = last
	} else if len(cs) == 0 && page > 1 {
		var first []Remark
		h1, err := c.request.get(ctx, base+"1", &first)
		if err != nil {
			return nil, err
		}
		last1, err := ListLastPage(strings.Join(h1.Values("Link"), ", "))
		if err != nil {
			return nil, err
		}
		if last1 == 1 {
			cs, page = first, 1
		} else {
			cachedPage, cached = 1, first
			cs = nil
			if _, err := c.request.get(ctx, base+strconv.Itoa(last1), &cs); err != nil {
				return nil, err
			}
			page = last1
		}
	}
	if page > 1 && len(cs) < contextMoves {
		var prev []Remark
		if cachedPage == page-1 {
			prev = cached
		} else if _, err := c.request.get(ctx, base+strconv.Itoa(page-1), &prev); err != nil {
			return nil, err
		}
		cs = append(prev, cs...)
	}
	return cs, nil
}

func hasLogin(us []User, login string) bool {
	for _, u := range us {
		if SameAccount(u.Login, login) {
			return true
		}
	}
	return false
}

func FirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > 140 {
		s = string(r[:140]) + "…"
	}
	return s
}

func tierOfMove(reason string, author User, last *move) (tier string, why string) {
	byBot := author.IsBot()
	if last != nil {
		byBot = last.bot
	}
	switch reason {
	case "review_requested":
		if author.IsBot() {
			return "fyi", "规则：机器人的 PR 请你 review"
		}
		return "action", "规则：请你 review"
	case "mention":
		if byBot {
			return "fyi", "规则：机器人 @ 了你"
		}
		return "action", "规则：真人 @ 了你"
	case "assign":
		return "action", "规则：分配给你"
	case "team_mention":
		return "fyi", "规则：@ 的是你所在的团队"
	case "author":
		switch {
		case last == nil:
			return "", ""
		case last.bot:
			return "fyi", "规则：机器人在你的 PR / issue 上留言"
		case last.state == "CHANGES_REQUESTED":
			return "action", "规则：要求修改"
		case last.state == "APPROVED":
			return "fyi", "规则：批准了"
		}
	}
	return "", ""
}

// Keep the existing byte budget and omission count in subscription rows.
func writeContext(b *strings.Builder, text string, limit int) {
	if len(text) <= limit {
		b.WriteString(text)
		return
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	b.WriteString(text[:limit])
	fmt.Fprintf(b, "\n[… %d more characters cut]", utf8.RuneCountInString(text[limit:]))
}
