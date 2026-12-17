package program

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/nwverse/persona/sdk/go/mailwire"
)

// QQ-style IMAP4rev1 accepts plain LIST. The nested and non-ASCII names returned here must work verbatim in SELECT.
func TestIntakeMailboxes(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}})
	srv.ignoreListReturn(t)
	for _, name := range []string{"GitHub", "GitHub/通知", "Important", "草稿箱", " INBOX "} {
		if err := srv.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, box := range []string{"GitHub/通知", " INBOX "} {
		srv.appendMessage(t, box, rawMessage("CI failed", "ci@example.test", "build result"))
	}
	s := newServiceWithAccount(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	boxes, err := s.IntakeMailboxes(ctx, "acc_test")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"INBOX", " INBOX ", "Archive", "GitHub", "GitHub/通知", "Important"}; !slices.Equal(boxes, want) {
		t.Fatalf("folders = %q, want %q", boxes, want)
	}
	for _, box := range []string{"GitHub/通知", " INBOX "} {
		page, err := s.ListMessages(ctx, ListOptions{AccountID: "acc_test", Mailbox: box})
		if err != nil || len(page.Messages) != 1 || page.Messages[0].Mailbox != box || page.Messages[0].Seen {
			t.Fatalf("rule-delivered message in %q = %+v, %v", box, page, err)
		}
	}
}

func TestIntakeCacheInvalidation(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	read := func() []string {
		t.Helper()
		boxes, err := s.IntakeMailboxes(t.Context(), "acc_test")
		if err != nil {
			t.Fatal(err)
		}
		return boxes
	}
	read()[0] = "Changed"
	add := func(name string) {
		t.Helper()
		if err := srv.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	add("Projects")
	if boxes := read(); boxes[0] != "INBOX" || slices.Contains(boxes, "Projects") {
		t.Fatalf("cache miss or shared slice: %v", boxes)
	}
	s.mu.Lock()
	s.intake["acc_test"].expires = time.Time{}
	s.mu.Unlock()
	if !slices.Contains(read(), "Projects") {
		t.Fatal("expired list reused")
	}
	add("Notes")
	if _, err := s.Mailboxes(t.Context(), "acc_test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(read(), "Notes") {
		t.Fatal("manual refresh ignored")
	}
	add("Receipts")
	a, err := s.account("acc_test")
	if err != nil {
		t.Fatal(err)
	}
	a.Name = "Updated"
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(read(), "Receipts") {
		t.Fatal("account update ignored")
	}
	s.rotation.order([]MailAccount{*a})
	pending := s.rotation.begin(*a)
	if err := s.DeleteAccount("acc_test"); err != nil {
		t.Fatal(err)
	}
	if s.rotation.finish(pending, "") || len(s.rotation.accounts) != 0 {
		t.Fatal("deleted account retained rotation state")
	}
	if _, err := s.IntakeMailboxes(t.Context(), "acc_test"); err == nil {
		t.Fatal("deleted account retained cached folders")
	}
}

func TestIntakeConcurrentDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Service{now: time.Now}
		var calls atomic.Int32
		release := make(chan struct{})
		list := func() ([]string, error) {
			calls.Add(1)
			<-release
			return []string{"INBOX"}, nil
		}
		results := make(chan []string, 2)
		for range 2 {
			go func() {
				boxes, err := s.cachedIntake(t.Context(), "alpha", list)
				if err != nil {
					t.Error(err)
				}
				results <- boxes
			}()
		}
		synctest.Wait()
		if calls.Load() != 1 {
			t.Errorf("concurrent lists: %d", calls.Load())
		}
		close(release)
		a, b := <-results, <-results
		a[0] = "changed"
		if b[0] != "INBOX" || calls.Load() != 1 {
			t.Fatal("discovery was not shared safely")
		}
	})
}

func TestIntakeDetachedAndFailedDiscovery(t *testing.T) {
	s := newHealthService(t)
	a, err := s.account("acc_test")
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := s.cachedIntake(t.Context(), "acc_test", func() ([]string, error) {
			close(started)
			<-release
			return []string{"Old"}, nil
		})
		finished <- err
	}()
	<-started
	s.recordLogin(a, errGoogleRevoked)
	s.mu.Lock()
	detached := s.intake["acc_test"] == nil
	s.mu.Unlock()
	close(release)
	if err := <-finished; err != nil || !detached {
		t.Fatalf("refusal did not detach discovery: %v", err)
	}
	for _, failure := range []error{mailwire.ErrLoginRefused, context.Canceled, errors.New("unavailable")} {
		_, err := s.cachedIntake(t.Context(), "acc_test", func() ([]string, error) { return nil, failure })
		if !errors.Is(err, failure) {
			t.Fatalf("cached failed discovery: %v", err)
		}
	}
	boxes, err := s.cachedIntake(t.Context(), "acc_test", func() ([]string, error) { return []string{"New"}, nil })
	if err != nil || !slices.Equal(boxes, []string{"New"}) {
		t.Fatalf("stale result %v %v", boxes, err)
	}
}
