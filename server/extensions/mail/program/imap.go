package program

import (
	"context"

	"github.com/emersion/go-imap/v2"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

type accountLock portable.AccountLock

func (l accountLock) acquire(ctx context.Context) error { return portable.AccountLock(l).Acquire(ctx) }

func (l accountLock) release() { portable.AccountLock(l).Release() }

func (l accountLock) tryAcquire() bool { return portable.AccountLock(l).TryAcquire() }

// accountLock returns the lock serializing IMAP use of one account.
func (s *Service) accountLock(id string) accountLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opMu == nil {
		s.opMu = make(map[string]accountLock)
	}
	l, ok := s.opMu[id]
	if !ok {
		l = make(accountLock, 1)
		s.opMu[id] = l
	}
	return l
}

func (s *Service) Mailboxes(ctx context.Context, id string) ([]Mailbox, error) {
	out, err := s.imap().Mailboxes(ctx, id)
	s.mu.Lock()
	delete(s.intake, id)
	s.mu.Unlock()
	return out, hostError(err)
}

func listOptions(caps imap.CapSet, status *imap.StatusOptions) *imap.ListOptions {
	return portable.ListOptionsFor(caps, status)
}

var roleOf = portable.RoleOf
