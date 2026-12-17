package program

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/sdk/go/wire"
	portable "github.com/nwverse/persona/server/extensions/mail"
)

type ArchiveSource interface {
	ListAccounts() ([]MailAccount, error)
	IntakeMailboxes(context.Context, string) ([]string, error)
	OpenArchive(string) mailwire.Archive
}

func (s *Service) changes(ctx context.Context, p wire.ConnectorChangesParams) (mailwire.Changes, error) {
	return CollectArchive(ctx, s, p.Cursor)
}

const archiveSoftBudget = 45 * time.Second

// Keep both scheduling and recovery state out of the persisted UID map.
type archiveRotation struct {
	mu       sync.Mutex
	sequence uint64
	accounts map[MailAccountID]*archiveProgress
}

type archiveProgress struct {
	attempt uint64
	folders map[string]folderProgress
}

type folderProgress struct {
	lastArchivedAt time.Time
	covered        bool
}

type accountScan struct {
	account                MailAccount
	progress               *archiveProgress
	code, summaries, gaps  string
	discovered, more, skip bool
}

type folderScan struct {
	owner    *accountScan
	box, key string
	last     time.Time
}

func (r *archiveRotation) forget(id MailAccountID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.accounts, id)
}

// Order by discovery attempt, including timeouts. A sequence also orders
// attempts made within the same clock tick.
func (r *archiveRotation) order(accounts []MailAccount) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accounts == nil {
		r.accounts = make(map[MailAccountID]*archiveProgress)
	}
	live := make(map[MailAccountID]bool, len(accounts))
	for _, a := range accounts {
		live[a.ID] = true
		if r.accounts[a.ID] == nil {
			r.accounts[a.ID] = &archiveProgress{}
		}
	}
	for id := range r.accounts {
		if !live[id] {
			delete(r.accounts, id)
		}
	}
	slices.SortStableFunc(accounts, func(a, b MailAccount) int {
		return cmp.Compare(r.accounts[a.ID].attempt, r.accounts[b.ID].attempt)
	})
}

// A scan works on its own snapshot. A deletion or a newer attempt detaches
// it, so late results cannot repopulate retired accounts.
func (r *archiveRotation) begin(a MailAccount) *accountScan {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.accounts[a.ID]
	if previous == nil {
		return nil
	}
	r.sequence++
	progress := &archiveProgress{attempt: r.sequence, folders: previous.folders}
	r.accounts[a.ID] = progress
	return &accountScan{account: a, progress: &archiveProgress{attempt: progress.attempt, folders: maps.Clone(progress.folders)}}
}

func (scan *accountScan) inventory(boxes []string) []folderScan {
	current := make(map[string]folderProgress, len(boxes))
	var work []folderScan
	for _, box := range boxes {
		key := portable.FolderKey(scan.account.ID, box)
		state := scan.progress.folders[key]
		current[key] = state
		work = append(work, folderScan{scan, box, key, state.lastArchivedAt})
	}
	// A fallback inbox is not evidence that other folders disappeared.
	if scan.discovered || scan.progress.folders == nil {
		scan.progress.folders = current
	}
	return work
}

// Each folder must finish without errors or outstanding gaps in this
// recovery cycle. A failure or a complete observation starts a new cycle.
func (r *archiveRotation) finish(scan *accountScan, code string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := scan.account.ID
	if active := r.accounts[id]; active == nil || active.attempt != scan.progress.attempt {
		return false
	}
	complete := scan.discovered && code == "" && !scan.more
	for _, state := range scan.progress.folders {
		complete = complete && state.covered
	}
	if complete || code != "" {
		for key, state := range scan.progress.folders {
			state.covered = false
			scan.progress.folders[key] = state
		}
	}
	r.accounts[id] = scan.progress
	return complete
}

// CollectArchive returns a private checkpoint for publication after ingestion.
func CollectArchive(ctx context.Context, s ArchiveSource, cursor string) (mailwire.Changes, error) {
	if service, ok := s.(*Service); ok {
		return service.rotation.collect(ctx, s, cursor, service.now)
	}
	return new(archiveRotation).collect(ctx, s, cursor, time.Now)
}

func (r *archiveRotation) collect(parent context.Context, s ArchiveSource, cursor string, now func() time.Time) (mailwire.Changes, error) {
	var out mailwire.Changes
	out.Next = cursor
	budget := archiveSoftBudget
	if d, ok := parent.Deadline(); ok {
		budget = min(budget, time.Until(d)-10*time.Second)
	}
	deadline := now().Add(budget)
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	stopped := func() bool { return ctx.Err() != nil || !now().Before(deadline) }
	if stopped() {
		out.More = true
		return out, parent.Err()
	}
	accounts, err := s.ListAccounts()
	note := func(stage string, id MailAccountID, code string) {
		out.Notes = append(out.Notes, mailwire.SyncNote{Stage: "archive_" + stage, Account: id, Code: code})
	}
	note("accounts", "", readCode(err))
	if err != nil {
		out.Failure = readCode(err)
		return out, parent.Err()
	}
	archive := s.OpenArchive(cursor)
	for _, a := range accounts {
		out.Accounts = append(out.Accounts, a.ID)
	}
	accounts = slices.Clone(accounts)
	r.order(accounts)
	var scans []*accountScan
	var folders []folderScan
	truncated := false
	// Reserve time to read discovered folders even if multiple LISTs stall.
	// A timed-out account moves to the back on the next page.
	discoveryLimit := now().Add(networkTimeout)
	for _, a := range accounts {
		if stopped() || len(folders) > 0 && !now().Before(discoveryLimit) {
			truncated = true
			break
		}
		scan := r.begin(a)
		if scan == nil {
			continue
		}
		discovery, done := context.WithTimeout(ctx, networkTimeout)
		boxes, err := s.IntakeMailboxes(discovery, a.ID.String())
		done()
		if stopped() {
			truncated = true
			break
		}
		scan.code, scan.discovered = readCode(err), err == nil
		scans = append(scans, scan)
		note("folders", a.ID, scan.code)
		if scan.code == "login_refused" || scan.code == "timeout" {
			continue
		}
		if err != nil {
			boxes = []string{"INBOX"}
		}
		folders = append(folders, scan.inventory(boxes)...)
	}
	slices.SortStableFunc(folders, func(a, b folderScan) int {
		if order := a.last.Compare(b.last); order != 0 {
			return order
		}
		// Break ties in favor of inboxes across all accounts on cold start.
		if strings.EqualFold(a.box, "INBOX") != strings.EqualFold(b.box, "INBOX") {
			if strings.EqualFold(a.box, "INBOX") {
				return -1
			}
			return 1
		}
		return 0
	})
	for _, f := range folders {
		scan := f.owner
		if scan.skip {
			continue
		}
		if stopped() {
			truncated = true
			break
		}
		a := scan.account
		// Include lock acquisition, leaving room for another account. Individual
		// IMAP operations still have their own limits when filling gaps.
		folderCtx, done := context.WithTimeout(ctx, archiveSoftBudget-networkTimeout)
		page, err := archive.ReadFolder(folderCtx, a.ID, f.box)
		done()
		if err != nil {
			if ctx.Err() != nil {
				truncated = true
				break
			}
			if readCode(err) != "timeout" && !errors.Is(err, mailwire.ErrLoginRefused) {
				return mailwire.Changes{}, err
			}
			page.FirstErr = err
		}
		first, gap := readCode(page.FirstErr), readCode(page.GapErr)
		scan.summaries, scan.gaps = prefer(scan.summaries, first), prefer(scan.gaps, gap)
		scan.more = scan.more || page.More
		out.More = out.More || page.More
		// A page deadline must leave an interrupted folder's priority and coverage intact.
		scan.progress.folders[f.key] = folderProgress{
			lastArchivedAt: now(),
			covered:        first == "" && gap == "" && !page.More,
		}
		scan.skip = first == "timeout" || gap == "timeout" || first == "login_refused" || gap == "login_refused"
		// ReadFolder already advanced the checkpoint. Finish all receipts with
		// snippets if the budget expires while fetching optional bodies.
		for _, item := range page.Messages {
			m := item.Summary
			text := m.Snippet
			if len(out.Batches) < 10 && !scan.skip && scan.code != "login_refused" && !stopped() {
				full, err := archive.GetMessage(ctx, a.ID.String(), m.UID, f.box)
				if full != nil && strings.TrimSpace(full.Text) != "" {
					text = full.Text
				}
				if !stopped() {
					if errors.Is(err, mailwire.ErrLoginRefused) {
						// A refused IMAP session also blocks folder reads. Other
						// sources may still provide summaries after a body refusal.
						scan.skip = errors.Is(err, portable.ErrLoginRefused)
						scan.code = "login_refused"
					}
					code := ""
					if err != nil || full == nil || full.BodyDegraded {
						code = "body_unavailable"
					}
					note("body", a.ID, code)
				}
			}
			out.Batches = append(out.Batches, archiveMessage(a, m, item.Receipt, text))
		}
	}
	for _, scan := range scans {
		id := scan.account.ID
		code := prefer(prefer(scan.code, scan.summaries), scan.gaps)
		complete := r.finish(scan, code)
		if scan.summaries != "" || complete {
			note("summaries", id, scan.summaries)
		}
		if scan.gaps != "" || complete {
			note("gap", id, scan.gaps)
		}
		if code != "" || complete {
			note("account", id, code)
		}
		out.Failure = prefer(out.Failure, code)
	}

	out.More = out.More || truncated
	out.Next = archive.Cursor(out.Failure == "" && !truncated)
	return out, parent.Err()
}

func prefer(current, next string) string {
	if current == "" || next == "login_refused" {
		return next
	}
	return current
}

func readCode(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, mailwire.ErrLoginRefused):
		return "login_refused"
	case errors.Is(err, ErrTimedOut) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return "failed"
}

func archiveMessage(a MailAccount, m MailSummary, receipt, text string) wire.ConnectorChatBatch {
	at, _ := time.Parse(time.RFC3339, m.Date)
	addr, name := strings.ToLower(m.From.Email), m.From.Name
	if name == "" {
		name = addr
	}
	return wire.ConnectorChatBatch{
		Chat: &wire.ConnectorArchiveChat{ID: a.ID.String() + "-" + addr, Name: name + " · 邮件", Kind: "mail"},
		Messages: []wire.ConnectorArchiveMessage{{ID: receipt, SenderID: addr, SenderName: name, At: at, Type: "TEXT",
			SenderHandles: []wire.KBHandle{{Kind: "email", Value: addr}},
			Mine:          strings.EqualFold(addr, a.Email),
			Text:          "【" + m.Subject + "】" + textfmt.Clip(strings.TrimSpace(text), 4000)}},
	}
}
