package program

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	portable "github.com/nwverse/persona/server/extensions/mail"
)

type budgetSource struct {
	now               time.Time
	reads             []string
	failure           error
	discoveryDeadline time.Time
	cancel            context.CancelFunc
}

func (s *budgetSource) ListAccounts() ([]MailAccount, error) {
	return []MailAccount{{ID: "alpha"}, {ID: "beta"}}, nil
}

func (s *budgetSource) IntakeMailboxes(ctx context.Context, id string) ([]string, error) {
	if s.cancel != nil {
		s.cancel()
		return nil, context.Canceled
	}
	if id == "alpha" && s.failure != nil {
		s.discoveryDeadline, _ = ctx.Deadline()
		return nil, s.failure
	}
	return []string{"INBOX", "Projects"}, nil
}

type budgetReader struct{ *portable.Archive }

func (budgetReader) GetMessage(context.Context, string, uint32, string) (*MailMessage, error) {
	return &MailMessage{}, nil
}

func (s *budgetSource) OpenArchive(cursor string) mailwire.Archive {
	return budgetReader{portable.NewArchive(cursor, func(_ context.Context, o ListOptions) (*ListResult, error) {
		s.reads = append(s.reads, portable.FolderKey(o.AccountID, o.Mailbox))
		s.now = s.now.Add(archiveSoftBudget / 2)
		return &ListResult{Messages: []MailSummary{{UID: 3}}}, nil
	}, s.now)}
}

func TestArchiveBudgetRotation(t *testing.T) {
	s := &budgetSource{now: time.Now()}
	var r archiveRotation
	clock := func() time.Time { return s.now }
	a, b := portable.FolderKey("alpha", "Projects"), portable.FolderKey("beta", "Projects")
	raw, _ := json.Marshal(map[string]uint32{a: 1, b: 2})
	first, err := r.collect(t.Context(), s, string(raw), clock)
	var uids map[string]uint32
	if err != nil || !first.More || len(first.Batches) != 2 || json.Unmarshal([]byte(first.Next), &uids) != nil || uids["alpha"] != 3 || uids["beta"] != 3 || uids[a] != 1 || uids[b] != 2 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	second, err := r.collect(t.Context(), s, first.Next, clock)
	if err != nil || len(second.Batches) != 2 || json.Unmarshal([]byte(second.Next), &uids) != nil || uids[a] != 3 || uids[b] != 3 || !slices.Equal(s.reads, []string{"alpha", "beta", a, b}) {
		t.Fatalf("second page: %+v %v reads %v", second, err, s.reads)
	}
}

func TestArchiveRefusedAccount(t *testing.T) {
	s := &budgetSource{now: time.Now(), failure: mailwire.ErrLoginRefused}
	out, err := CollectArchive(t.Context(), s, "")
	if err != nil || out.Failure != "login_refused" || !slices.Equal(s.reads, []string{"beta", portable.FolderKey("beta", "Projects")}) || out.Next == "" {
		t.Fatalf("result: %+v %v reads %v", out, err, s.reads)
	}
}

func TestArchiveDiscoveryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &budgetSource{cancel: cancel}
	out, err := CollectArchive(ctx, s, "{}")
	if !errors.Is(err, context.Canceled) || len(s.reads) != 0 || out.Next != "{}" {
		t.Fatalf("result: %+v %v", out, err)
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	out, err = CollectArchive(ctx, s, "{}")
	if err != nil || !out.More || len(s.reads) != 0 || out.Next != "{}" {
		t.Fatalf("deadline reserve: %+v %v", out, err)
	}
}

func TestArchiveDiscoveryTimeoutIsolated(t *testing.T) {
	s := &budgetSource{now: time.Now(), failure: context.DeadlineExceeded}
	out, err := CollectArchive(t.Context(), s, "")
	if err != nil || out.Failure != "timeout" || !slices.Equal(s.reads, []string{"beta", portable.FolderKey("beta", "Projects")}) || out.Next == "" {
		t.Fatalf("result: %+v %v reads %v", out, err, s.reads)
	}
	if s.discoveryDeadline.IsZero() || time.Until(s.discoveryDeadline) > networkTimeout {
		t.Fatal("discovery does not bound the lock wait")
	}
}
