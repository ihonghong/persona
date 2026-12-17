package program

import (
	"context"
	"fmt"
	"strings"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

// ListAccounts returns every configured account without secrets.
func (s *Service) ListAccounts() ([]MailAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accts.List(s.loginErr), nil
}

// account returns a copy of the account with the given ID.
func (s *Service) account(id string) (*MailAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.accts[id]
	if !ok {
		return nil, &UnknownAccountError{account: id}
	}
	return cloneAccount(a), nil
}

func cloneAccount(a *MailAccount) *MailAccount { return portable.CloneAccount(a) }

func publicAccount(a *MailAccount) *MailAccount { return portable.PublicAccount(a) }

func (s *Service) snapshotLocked() []*MailAccount { return s.accts.Snapshot() }

func accountExists(email string) error {
	return fmt.Errorf("%s %w；要换服务器或授权码，先删掉原来的账号再添加", email, ErrAccountExists)
}

func (s *Service) checkAddress(email string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accts.ByEmail(email) != nil {
		return accountExists(email)
	}
	return nil
}

func (s *Service) AddAccount(req AddAccountRequest) (*MailAccount, error) {
	a, err := portable.PreparePassword(context.Background(), req, s.checkAddress, s.verifyCandidate)
	if err != nil {
		return nil, err
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	// An address may have been added during verification.
	if err := s.checkAddress(a.Email); err != nil {
		return nil, err
	}
	if err := s.commitAccount(a.ID.String(), a, false, nil); err != nil {
		return nil, err
	}
	return publicAccount(a), nil
}

// Remember only public identity while exchanging a code. A concurrent
// deletion must win over a reauthorization already in progress.
func (s *Service) signInCommit() portable.CommitSignIn {
	s.mu.Lock()
	before := make(map[string]MailAccountID, len(s.accts))
	for _, a := range s.accts {
		before[strings.ToLower(a.Email)] = a.ID
	}
	s.mu.Unlock()
	return func(a *MailAccount, g *portable.Grant) (*MailAccount, error) { return s.commitSignIn(a, g, before) }
}

func (s *Service) commitSignIn(a *MailAccount, grant *portable.Grant, before map[string]MailAccountID) (*MailAccount, error) {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	s.mu.Lock()
	if id, ok := before[strings.ToLower(a.Email)]; ok && s.accts[id.String()] == nil {
		s.mu.Unlock()
		return nil, portable.ErrRetired
	}
	a = s.accts.Replacement(a)
	s.mu.Unlock()
	if err := s.commitAccount(a.ID.String(), a, true, func() {
		if grant != nil {
			s.access[a.ID.String()] = grant
		}
	}); err != nil {
		return nil, err
	}
	return publicAccount(a), nil
}

// DeleteAccount removes an account and closes its connection.
func (s *Service) DeleteAccount(id string) error {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	s.mu.Lock()
	if _, ok := s.accts[id]; !ok {
		s.mu.Unlock()
		return &UnknownAccountError{account: id}
	}
	s.mu.Unlock()
	return s.commitAccount(id, nil, true, nil)
}

// commitAccount persists a detached candidate, then publishes it and retires
// health/connections together when credentials changed or the account was removed.
// A nil account removes id; publish updates associated caches under s.mu.
// The caller holds accountMu, never across network verification.
func (s *Service) commitAccount(id string, a *MailAccount, retire bool, publish func()) error {
	select {
	case <-s.stop:
		return portable.ErrRetired
	default:
	}
	s.mu.Lock()
	candidate := s.accts.With(id, a)
	s.mu.Unlock()
	if err := s.store.save(candidate); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.intake, id)
	if a == nil {
		delete(s.accts, id)
		s.rotation.forget(MailAccountID(id))
	} else {
		s.accts[id] = cloneAccount(a)
	}
	var c *conn
	if retire {
		delete(s.loginErr, id)
		if g := s.access[id]; g != nil {
			g.Retire()
			delete(s.access, id)
		}
		c = s.conns[id]
		delete(s.conns, id)
	}
	if publish != nil {
		publish()
	}
	s.mu.Unlock()
	if c != nil {
		c.c.Close()
	}
	return nil
}
