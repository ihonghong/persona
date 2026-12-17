package program

import (
	"context"
	"log"
	"net/http"
	"net/url"

	"sync"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	_ "github.com/emersion/go-message/charset" // register GBK etc. charset decoders

	portable "github.com/nwverse/persona/server/extensions/mail"
)

const (
	// networkTimeout bounds every single network operation (dial, command).
	networkTimeout = 20 * time.Second
	// idleTimeout closes a cached IMAP connection that has been unused this long. It is longer than the mail rounds
	// (the inbox's every 3 minutes, the knowledge base's every 6), so a round reuses the last one's login instead of
	// a fresh TCP + TLS + LOGIN per account; RFC 3501 servers keep an idle session at least 30 minutes.
	idleTimeout = 10 * time.Minute
	// defaultMaxConnAge proactively rotates a cached IMAP connection before servers enforce a hard session age limit
	// (commonly 2 hours) on actively polled accounts that never sit idle long enough for idleTimeout (#22224).
	defaultMaxConnAge = 45 * time.Minute
	// sweepInterval is how often idle connections are checked.
	sweepInterval = 30 * time.Second
)

// Service owns the account cache and IMAP sessions of one Mail process.
type Service struct {
	dir   string
	store *store

	// accountMu serializes candidate capture, persistence and publication. Network
	// verification happens before taking it; readers see only committed accounts.
	accountMu accountCommitMutex
	mu        sync.Mutex
	accts     portable.Accounts // by ID, as loaded from disk
	intake    map[string]*intakeEntry
	rotation  archiveRotation
	conns     map[string]*conn // by account ID
	// loginErr is why an account's last login was refused, by ID (account_health.go); in memory only.
	loginErr map[string]string
	opMu     map[string]accountLock // per-account IMAP serialization (imap.go)

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	// now is swappable in tests.
	now func() time.Time
	// imapDial and sendMail are swappable in tests; nil means the real network.
	imapDial    func(a *MailAccount) (*imapclient.Client, error)
	oauth       *portable.OAuth
	googleProxy *url.URL                   // hub.json google.proxy for Gmail traffic (proxy.go), nil = direct
	googleHTTP  *http.Client               // talks to Google's OAuth and Gmail API endpoints
	access      map[string]*portable.Grant // access tokens, by account ID
	// verify replaces the IMAP + SMTP login check of new accounts in tests.
	verify func(ctx context.Context, a *MailAccount) error
	// scan bounds one page of a local header search, fetch a page's summary fetch; tests shrink them.
	scan  localScan
	fetch pageFetch
	// probe is when a cached connection is checked before it is reused; tests shrink it.
	probe connProbe
	// maxConnAge is the maximum age of a cached IMAP connection before proactive rotation; zero uses defaultMaxConnAge.
	maxConnAge time.Duration
	// sendMail delivers a rendered message over SMTP; nil uses the real network.
	sendMail func(ctx context.Context, a *MailAccount, from string, to []string, raw []byte) error
	// beforeBatchChunk runs before each write chunk in moveMessagesChecked; tests use it to synchronize disconnects.
	beforeBatchChunk func(chunk int, c *imapclient.Client)
}

// accountCommitMutex has a usable zero value, including for Services without a
// store. A channel lets concurrency tests wait for blocked writers deterministically.
type accountCommitMutex struct {
	once sync.Once
	ch   chan struct{}
}

func (m *accountCommitMutex) Lock() {
	m.once.Do(func() { m.ch = make(chan struct{}, 1) })
	m.ch <- struct{}{}
}

func (m *accountCommitMutex) Unlock() { <-m.ch }

// Open creates one account and connection cache for a single connector process.
func Open(dataDir string, recs Records, box portable.Box) (*Service, error) {
	st := &store{recs: recs, box: box}
	s := &Service{
		dir:        dataDir,
		store:      st,
		accts:      make(map[string]*MailAccount),
		conns:      make(map[string]*conn),
		loginErr:   make(map[string]string),
		googleHTTP: httpClient,
		access:     make(map[string]*portable.Grant),
		stop:       make(chan struct{}),
		now:        time.Now,
		scan:       defaultLocalScan,
		fetch:      defaultPageFetch,
		probe:      defaultConnProbe,
	}
	s.oauth = portable.NewOAuth(st.box, func() time.Time { return s.now() }, func(ms bool) (*http.Client, string) {
		if ms {
			return httpClient, microsoftTokenURL
		}
		return s.googleHTTP, googleTokenURL
	})
	accounts, err := st.load()
	if err != nil {
		return nil, err
	}
	for _, a := range accounts {
		s.accts[a.ID.String()] = a
	}
	s.wg.Add(1)
	go s.sweep()
	return s, nil
}

// SetGoogleClientID enables "Sign in with Google" for Gmail with an iOS OAuth client ID.
func (s *Service) SetGoogleClientID(id string) { s.oauth.SetGoogleClientID(id) }

// Close closes every cached connection and stops the idle sweeper.
func (s *Service) Close() error {
	s.stopOnce.Do(func() {
		s.accountMu.Lock()
		defer s.accountMu.Unlock()
		close(s.stop)
	})
	s.wg.Wait()
	s.mu.Lock()
	for _, g := range s.access {
		g.Retire()
	}
	clear(s.access)
	clear(s.accts)
	conns := s.conns
	s.conns = make(map[string]*conn)
	s.mu.Unlock()
	for _, c := range conns {
		c.c.Close()
	}
	return nil
}

// sweep closes IMAP connections that have been idle for too long.
func (s *Service) sweep() {
	defer s.wg.Done()
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		s.sweepOnce()
	}
}

func (s *Service) connMaxAge() time.Duration {
	if s.maxConnAge > 0 {
		return s.maxConnAge
	}
	return defaultMaxConnAge
}

// sweepOnce closes every idle cached connection that has been unused past idleTimeout or alive past maxConnAge.
// Connections whose account currently holds its IMAP lock are skipped so in-flight commands are not interrupted.
func (s *Service) sweepOnce() {
	now := s.now()
	maxAge := s.connMaxAge()
	s.mu.Lock()
	var stale []*conn
	for id, c := range s.conns {
		if now.Sub(c.lastUsed) <= idleTimeout && !c.aged(now, maxAge) {
			continue
		}
		l := s.opMu[id]
		if l != nil && !l.tryAcquire() {
			continue
		}
		stale = append(stale, c)
		delete(s.conns, id)
		if l != nil {
			l.release()
		}
	}
	s.mu.Unlock()
	for _, c := range stale {
		c.c.Close()
	}
}

// logf is a thin indirection so tests can silence output.
var logf = func(format string, args ...any) { log.Printf(format, args...) }
