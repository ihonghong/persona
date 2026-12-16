package program

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	gh "github.com/nwverse/persona/server/extensions/github"
)

// Package settings filter incoming notifications independently of the
// connector's account-wide CI and mute options.
type inboxFilter struct {
	Repos        []string `json:"repos"`
	ExcludeRepos []string `json:"exclude_repos"`
	SkipKinds    []string `json:"skip_kinds"`
}

func (f inboxFilter) includes(repo, kind string) bool {
	repo = strings.ToLower(repo)
	match := func(pattern string) bool {
		ok, _ := path.Match(strings.ToLower(pattern), repo)
		return ok
	}
	return !slices.Contains(f.SkipKinds, kind) && (len(f.Repos) == 0 || slices.ContainsFunc(f.Repos, match)) &&
		!slices.ContainsFunc(f.ExcludeRepos, match)
}

type options struct {
	CI             string   `json:"ci"`
	MutedRepos     []string `json:"muted_repos"`
	IgnoreBranches []string `json:"ignore_branches"`
}

func (o options) rules() gh.Rules { return gh.NewRules(o.CI, o.MutedRepos, o.IgnoreBranches) }

func (c *connector) options() options {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.opts
	r := o.rules()
	o.CI, o.IgnoreBranches = r.CI(), r.BranchPatterns()
	if o.MutedRepos == nil {
		o.MutedRepos = []string{}
	}
	return o
}

func (c *connector) setOptions(_ context.Context, p wire.ConnectorOptionsParams) (wire.Empty, error) {
	var o options
	if err := json.Unmarshal(p.Options, &o); err != nil {
		return wire.Empty{}, err
	}
	if err := o.rules().Validate(validRepo); err != nil {
		return wire.Empty{}, err
	}
	c.mu.Lock()
	c.opts = o
	c.inbox.ApplyRules(o.rules())
	c.mu.Unlock()
	return wire.Empty{}, nil
}

func (c *connector) previous(ctx context.Context, thread string) string {
	ctx, epoch := c.inbox.Bind(ctx)
	if last, ok := c.inbox.Last(thread, epoch); ok {
		return last
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	last := c.saved.InboxMessages[thread].Last
	if c.acct.Epoch() != epoch || gh.LastEpoch(last) != epoch {
		return ""
	}
	return last
}

func (c *connector) checkpoint(ctx context.Context, updates map[string]gh.MessageRecord, epoch uint64, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.acct.Epoch() {
		return gh.ErrAccountChanged
	}
	next := c.saved
	next.InboxMessages = gh.MergeCursors(maps.Clone(next.InboxMessages), updates, epoch, now)
	// A restart rebuilds the Inbox from GitHub. Replayed cursors should
	// not require a second write of the credential and checkpoint.
	if maps.Equal(next.InboxMessages, c.saved.InboxMessages) {
		return nil
	}
	return c.saveLocked(ctx, next)
}

func (c *connector) settle(ctx context.Context, p wire.ConnectorSettleParams) (wire.ConnectorSettled, error) {
	settled, _ := c.inbox.Settle(p.Threads, c.options().rules(), c.messages["previous"], func(epoch uint64) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if epoch != c.acct.Epoch() {
			return false
		}
		next := c.saved
		record := c.acct.Record(false)
		next.Account = &record
		return c.saveLocked(ctx, next) == nil
	})
	return wire.ConnectorSettled{Settled: settled}, nil
}

func (c *connector) newPoller(maxDetails int, ciRecheck time.Duration) *gh.Poller {
	return c.inbox.Poller(c.read, c.options().rules(), gh.InboxIO{
		Account: func(context.Context) string { return c.current().Login() }, RatesLow: c.ratesLow, PauseLeft: c.pauseLeft,
		Include: c.filter.includes, AvatarRef: c.avatarRef, PreviousLast: c.previous, SaveCursors: c.checkpoint, MaxDetails: maxDetails, CIRecheck: ciRecheck,
	})
}

// One loop per process, started only after the host replays auth and
// options. A restart gets the same encrypted checkpoint before polling.
func (c *connector) watch(ctx context.Context) {
	defer c.client.CloseIdleConnections()
	var check time.Time
	for {
		wait := gh.PollDefault
		if !time.Now().Before(check) && c.pauseLeft() == 0 {
			a, err := gh.Resolve(ctx, false, gh.Ask, c.tokenNow, c.identify)
			if ctx.Err() != nil {
				return
			}
			check = time.Now().Add(30 * time.Minute)
			if err != nil {
				check = time.Now().Add(time.Minute)
				c.mu.Lock()
				if a.Generation() == c.acct.Generation() {
					c.status = wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn}
					if !errors.Is(err, gh.ErrUnauthorized) {
						c.status.State = wire.ConnectorStateError
					}
				}
				c.mu.Unlock()
			}
			_ = c.hub.ConnectorChanged(id, wire.ConnectorScopeInbox)
		}
		if c.current().Known() {
			poll := c.newPoller(gh.DefaultMaxDetails, gh.DefaultCIRecheck)
			delay, moved, _ := poll.Poll(ctx)
			wait = max(wait, delay)
			if c.inbox.TakeLeft() || moved {
				_ = c.hub.ConnectorChanged(id, wire.ConnectorScopeInbox)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			check = time.Time{}
		case <-time.After(wait):
		}
	}
}

func (c *connector) collect(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorCollectResult, error) {
	var result wire.ConnectorCollectResult
	account := c.current()
	if !account.Known() {
		return result, nil
	}
	write := c.canWrite(account)
	for _, t := range c.inbox.Collect() {
		item := wire.ConnectorInboxThing{Thread: t.Thread, Kind: string(t.Kind), Label: t.Label, Title: t.Title, Sender: t.Sender,
			Preview: t.Preview, Context: t.Context, At: t.At, Last: t.Last, LegacyLast: t.LegacyLast,
			URL: t.URL, ThreadState: string(t.ThreadState), HeadOid: wire.ConnectorCommitOID(t.HeadOID),
			ReplyTo: t.ReplyTo, CanReply: write && t.CanReply, Avatar: t.Avatar, Rules: c.triageRules, Tier: t.Tier, Why: t.Why, Done: t.Done, Read: t.Read}
		for _, tag := range t.Tags {
			item.Tags = append(item.Tags, wire.ConnectorTag(tag))
		}
		result.Things = append(result.Things, item)
	}
	return result, nil
}

func (c *connector) reply(ctx context.Context, p wire.ConnectorInboxReply) (wire.Empty, error) {
	ctx, epoch := c.inbox.Bind(ctx)
	if epoch != gh.LastEpoch(p.Last) {
		return wire.Empty{}, gh.ErrAccountChanged
	}
	args, _ := json.Marshal(map[string]string{"chat": p.Thread, "text": p.Text})
	_, err := c.post(ctx, "github_comment", args)
	if err == nil {
		c.inbox.Replied(p.Thread, epoch)
	}
	return wire.Empty{}, err
}

func (c *connector) changes(ctx context.Context, p wire.ConnectorChangesParams) (wire.ConnectorChangesResult, error) {
	ctx, _ = c.inbox.Bind(ctx)
	account := c.current()
	if !account.Known() {
		return wire.ConnectorChangesResult{Next: p.Cursor}, nil
	}
	reader := gh.NewArchive(c.read, c.ratesLow, c.searchQuotaLow, gh.ArchiveListPages, gh.ArchiveForget)
	page, next, more, err := reader.Changes(ctx, p.Cursor, p.Limit, account.Login())
	result := wire.ConnectorChangesResult{Next: next, More: more}
	for _, b := range page {
		chat := b.Chat
		batch := wire.ConnectorChatBatch{Chat: &wire.ConnectorArchiveChat{ID: string(chat.ID), Name: chat.Name, Kind: string(chat.Kind), State: string(chat.State), StateAt: chat.StateAt, UpdatedAt: chat.UpdatedAt, SourceURL: chat.SourceURL}}
		for _, m := range b.Messages {
			line := wire.ConnectorArchiveMessage{ID: string(m.ID), SenderID: string(m.SenderID), SenderName: m.SenderName, Mine: m.Mine, Type: string(m.Type), Text: m.Text, At: m.At}
			if m.Type == "TEXT" {
				line.SenderHandles = []wire.KBHandle{{Kind: "github", Value: line.SenderID}}
			}
			batch.Messages = append(batch.Messages, line)
		}
		result.Batches = append(result.Batches, batch)
	}
	return result, err
}

func (c *connector) post(ctx context.Context, name string, args json.RawMessage) (wire.ConnectorCallResult, error) {
	post := gh.Post(func(ctx context.Context, path string, body []byte, out any) error {
		_, _, err := c.request(ctx, http.MethodPost, path, nil, body, out)
		return err
	})
	done, err := post.DoRef(ctx, name, args, validRepo)
	if err == nil {
		c.forget(done.Repo, done.Number)
	}
	return wire.ConnectorCallResult{Text: done.Text, MessageRef: done.MessageRef}, err
}
