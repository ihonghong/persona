package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

func tokenReply(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestAccessFollowsAccountAndGrant(t *testing.T) {
	s, _ := newOAuthService(t)
	var calls atomic.Int32
	s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return tokenReply(fmt.Sprintf(`{"access_token":%q}`, r.FormValue("client_id"))), nil
	})}
	for _, id := range []string{"one", "two"} {
		a := commitTestAccount(id)
		a.Provider = ProviderGmail
		a.OAuth.ClientID = OAuthClientID(id)
		a.OAuth.RefreshToken = "same-opaque-value"
		if _, err := s.upsertAccount(a); err != nil {
			t.Fatal(err)
		}
		snap, _ := s.account(id)
		if tok, err := s.oauthToken(t.Context(), snap); err != nil || tok != id {
			t.Error("account used another grant")
		}
	}
	old, _ := s.account("one")
	if err := s.DeleteAccount("one"); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.oauthToken(t.Context(), old); err == nil || tok != "" {
		t.Error("deleted account still authorized")
	}
	if calls.Load() != 2 {
		t.Errorf("got %d exchanges, want one per live grant", calls.Load())
	}
	other, _ := s.account("two")
	if tok, err := s.oauthToken(t.Context(), other); err != nil || tok != "two" {
		t.Error("deletion affected another account")
	}
}

func TestDeleteDuringRefresh(t *testing.T) {
	s, recs := newOAuthService(t)
	a := commitTestAccount("pending")
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-finish
		return tokenReply(`{"access_token":"late","refresh_token":"rotated"}`), nil
	})}
	result := make(chan bool, 1)
	go func() {
		tok, err := s.oauthToken(t.Context(), a)
		result <- tok == "" && err != nil
	}()
	<-started
	err := s.DeleteAccount(a.ID.String())
	close(finish)
	if !<-result || err != nil {
		t.Error("late token escaped deletion")
	}
	assertAccountRestart(t, s, recs)
}

func TestPasswordRetiredBeforeAuthentication(t *testing.T) {
	s, _ := newOAuthService(t)
	a, err := s.AddAccount(addRequest("one@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := s.account(a.ID.String())
	client, err := s.smtpAuth(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(a.ID.String()); err != nil {
		t.Fatal(err)
	}
	if _, payload, err := client.Start(); err == nil || len(payload) > 0 {
		t.Error("prepared SMTP login released a deleted password")
	}
	if _, err := s.smtpAuth(context.Background(), snapshot); err == nil {
		t.Error("deleted password reused")
	}
}

// Protocol fixtures that bypass AddAccount still need a committed destination.
func registerTestAccount(s *Service, a *MailAccount) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accts[a.ID.String()] = cloneAccount(a)
}

func TestRevokedGrantRetiresPreparedLoginAndHealthRecovers(t *testing.T) {
	s, _ := newOAuthService(t)
	a := commitTestAccount("revoked")
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return tokenReply(`{"access_token":"cached"}`), nil
		}
		res := tokenReply(`{"error":"invalid_grant","error_description":"cached"}`)
		res.StatusCode = 400
		return res, nil
	})}
	prepared, err := s.smtpAuth(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	s.mu.Lock()
	s.intake = map[string]*intakeEntry{a.ID.String(): {boxes: []string{"INBOX"}, expires: s.now().Add(intakeTTL)}}
	s.mu.Unlock()
	for range 2 {
		if token, err := s.oauthToken(t.Context(), a); token != "" || !errors.Is(err, errGoogleRevoked) {
			t.Fatal("revoked provider grant still works")
		}
	}
	s.mu.Lock()
	cached := s.intake[a.ID.String()] != nil
	s.mu.Unlock()
	if cached {
		t.Fatal("revoked grant retained mailbox cache")
	}
	if calls.Load() != 2 {
		t.Error("refused refresh was repeated")
	}
	if _, payload, err := prepared.Start(); err == nil || len(payload) > 0 {
		t.Error("prepared login survived revocation")
	}
	if list, _ := s.ListAccounts(); list[0].Status != "error" || strings.Contains(list[0].Error, "cached") {
		t.Error("unsafe public status")
	}
	replacement := cloneAccount(a)
	replacement.OAuth.RefreshToken = "new-login"
	if _, err := s.upsertAccount(replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := s.oauthToken(t.Context(), a); err == nil {
		t.Error("old snapshot adopted a replacement grant")
	}
	if s.recordLogin(a, errGoogleRevoked) {
		t.Error("old rejection contaminated a new sign-in")
	}
	if list, _ := s.ListAccounts(); list[0].Status != "ok" {
		t.Error("repair left stale health")
	}
}

func TestCheckAccountSynchronizesHealth(t *testing.T) {
	s, _ := newOAuthService(t)
	a, err := s.AddAccount(addRequest("me@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err  error
		want MailAccountStatus
	}{{errGoogleRevoked, "error"}, {context.DeadlineExceeded, "error"}, {nil, "ok"}} {
		s.verify = func(context.Context, *MailAccount) error { return tc.err }
		if err := s.TestAccount(a.ID.String()); !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
		list, _ := s.ListAccounts()
		if list[0].Status != tc.want {
			t.Errorf("status %v, want %v", list[0].Status, tc.want)
		}
	}
}

func TestDeleteDuringLoginCannotReinstallConnection(t *testing.T) {
	s := newHealthService(t)
	a, _ := s.account("acc_test")
	connected, release := make(chan struct{}), make(chan struct{})
	s.imapDial = func(a *MailAccount) (*imapclient.Client, error) {
		c, err := dialAndLogin(a, "", nil)
		close(connected)
		<-release
		return c, err
	}
	done := make(chan error, 1)
	go func() { _, err := s.getConn(t.Context(), a); done <- err }()
	<-connected
	err := s.DeleteAccount(a.ID.String())
	close(release)
	if <-done == nil || err != nil {
		t.Fatal("deleted login returned a connection")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) != 0 || len(s.access) != 0 {
		t.Fatal("old connection or grant reinstalled")
	}
}

func TestSignInStateBoundToProviderAndPublicWire(t *testing.T) {
	s, _ := newOAuthService(t)
	s.SetMicrosoft(testMSClient, "")
	google, err := s.StartGoogleOAuth("")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := s.StartMicrosoftOAuth(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		start *OAuthStart
		scope string
	}{
		{google, "https://mail.google.com/ openid email"},
		{ms, "https://outlook.office.com/IMAP.AccessAsUser.All https://outlook.office.com/SMTP.Send offline_access openid email"},
	} {
		u, err := url.Parse(tc.start.AuthURL)
		if err != nil || u.Query().Get("scope") != tc.scope {
			t.Fatal("consent expanded")
		}
		body, err := json.Marshal(tc.start)
		var fields map[string]string
		if err != nil || json.Unmarshal(body, &fields) != nil || len(fields) != 3 || fields["state"] != string(tc.start.Nonce) || fields["callback_scheme"] == "" || fields["auth_url"] == "" {
			t.Fatal("start wire changed")
		}
		var req OAuthFinishRequest
		if err := json.Unmarshal([]byte(`{"state":"`+fields["state"]+`","code":"x","error":"access_denied","error_description":"hidden"}`), &req); err != nil || req.Failure != "access_denied" || req.Nonce != tc.start.Nonce {
			t.Fatal("finish wire changed")
		}
		wrong, right := s.FinishMicrosoftOAuth, s.FinishGoogleOAuth
		if tc.start == ms {
			wrong, right = right, wrong
		}
		if _, err := wrong(t.Context(), req); err == nil || !strings.Contains(err.Error(), "invalid or expired") {
			t.Error("accepted another provider's challenge")
		}
		if _, err := right(t.Context(), req); err == nil || strings.Contains(err.Error(), "invalid or expired") || strings.Contains(err.Error(), "hidden") {
			t.Error("provider cancellation was mishandled")
		}
		if _, err := right(t.Context(), req); err == nil || !strings.Contains(err.Error(), "invalid or expired") {
			t.Error("state replayed")
		}
	}
}

func TestDeletedAccountWinsOverPendingReauthorization(t *testing.T) {
	s, recs := newOAuthService(t)
	a := commitTestAccount("existing")
	a.Email = "me@gmail.com"
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	state, challenge := startFlow(t, s)
	fakeGoogle(t, &challenge, "replacement")
	s.verify = func(ctx context.Context, candidate *MailAccount) error {
		if token, err := s.oauthToken(ctx, candidate); err != nil || token != "at-1" {
			t.Fatal("candidate could not use its own token")
		}
		if token, err := s.oauthToken(ctx, cloneAccount(candidate)); err == nil || token != "" {
			t.Fatal("candidate credential escaped verification")
		}
		return s.DeleteAccount(a.ID.String())
	}
	if _, err := s.FinishGoogleOAuth(t.Context(), OAuthFinishRequest{Nonce: state, Code: "the-code"}); err == nil {
		t.Fatal("pending login recreated deleted account")
	}
	if list, _ := s.ListAccounts(); len(list) != 0 {
		t.Fatal("account reappeared")
	}
	assertAccountRestart(t, s, recs)
}

func TestGmailRejectionEvictsBearer(t *testing.T) {
	s, _ := newOAuthService(t)
	a := commitTestAccount("gmail")
	a.Provider = ProviderGmail
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	var exchanges atomic.Int32
	s.googleHTTP = &http.Client{Transport: accountTokenTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == googleTokenURL {
			return tokenReply(fmt.Sprintf(`{"access_token":"bearer-%d"}`, exchanges.Add(1))), nil
		}
		res := tokenReply(`{"error":{"message":"bearer-1"}}`)
		res.StatusCode = 401
		return res, nil
	})}
	if err := s.gmailAPICheck(t.Context(), a); err == nil || strings.Contains(err.Error(), "bearer-1") {
		t.Fatal("Gmail rejection lost or leaked a credential")
	}
	if token, err := s.oauthToken(t.Context(), a); err != nil || token != "bearer-2" {
		t.Fatal("reused rejected bearer")
	}
}

func serveAccessToken(t *testing.T, s *Service, token string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"access_token": token})
	}))
	t.Cleanup(srv.Close)
	s.oauth = portable.NewOAuth(s.store.box, time.Now, func(bool) (*http.Client, string) { return srv.Client(), srv.URL })
}
