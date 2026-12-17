package program

import portable "github.com/nwverse/persona/server/extensions/mail"

func loginRefused(err error) bool { return portable.LoginRefused(err) }

// An old operation must not mark a new sign-in unhealthy.
func (s *Service) recordLogin(a *MailAccount, err error) bool {
	s.mu.Lock()
	if !s.currentLocked(a) {
		s.mu.Unlock()
		return false
	}
	id := a.ID.String()
	g := s.access[id]
	if g != nil && g.Check() != nil {
		s.mu.Unlock()
		return false
	}
	changed := s.noteLoginLocked(id, err)
	var c *conn
	if loginRefused(err) && g != nil && a.Auth == AuthOAuth2 {
		g.Retire()
		delete(s.access, id)
		c = s.conns[id]
		delete(s.conns, id)
	}
	s.mu.Unlock()
	if c != nil {
		c.c.Close()
	}
	return changed
}

func (s *Service) noteLogin(id string, err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noteLoginLocked(id, err)
}

func (s *Service) noteLoginLocked(id string, err error) bool {
	if s.accts[id] == nil {
		return false
	}
	if loginRefused(err) {
		delete(s.intake, id)
	}
	if s.loginErr == nil {
		s.loginErr = make(map[string]string)
	}
	return portable.RecordLogin(s.loginErr, id, err)
}
