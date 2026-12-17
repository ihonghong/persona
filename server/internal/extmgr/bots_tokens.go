package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The bot app's token source (docs/extensions/lark-token-providers.md, docs/extensions/bots.md "Token source"). By
// default the hub exchanges the app secret for the app's tokens itself. The owner may instead choose an installed
// extension's lark_token_providers contribution: then every token the hub would get with the secret (the tenant
// token, the long connection's address, a user token from an authorization code or a refresh token) is asked of that
// extension (token_providers.go), no secret is kept, read or sent, and a failure of the extension fails the call:
// nothing falls back to a secret, not even one left in manager.json. What exchanging takes is the extension's business.
//
// Switching to an extension is tried first: one tenant token through it and the bot's info with that token; only
// when both work is the choice saved and the kept secret deleted. Switching back means entering an app secret again
// (PUT /api/v1/bots/feishu), which is checked as any new secret is.

// Token sources of the bot's app (FeishuBotSettings.TokenSource, FeishuBotConfig.TokenSource); "" is the secret.
const (
	botTokenSourceSecret    = "secret"
	botTokenSourceExtension = "extension"
)

// botTokenCalls name the provider calls in the status the settings show.
const (
	botTokenCallTenant   = "tenant"
	botTokenCallUser     = "user"
	botTokenCallEndpoint = "endpoint"
	botTokenCallTest     = "test"
)

// botTokenTestTimeout bounds a switch's try: one provider call for a tenant token and one bot info call.
var botTokenTestTimeout = 40 * time.Second

// checkTokenSource holds manager.json's token_source to its two values, any case. Another value is said once and read
// as an extension with none chosen: its calls fail until it is fixed, rather than using a secret the owner may have
// meant to give up. The bot view says so too (config_token_source_invalid), not only the manager's log.
func (c *FeishuBotConfig) checkTokenSource(warnings *[]string) {
	c.tokenSourceInvalid = false
	switch ts := strings.ToLower(strings.TrimSpace(c.TokenSource)); ts {
	case "", botTokenSourceSecret, botTokenSourceExtension:
		c.TokenSource = ts
	default:
		*warnings = append(*warnings, fmt.Sprintf("bots.feishu.token_source %q is neither %q nor %q: the bot's app gets no tokens "+
			"and its app_secret is not used until it is fixed (docs/extensions/bots.md \"Token source\")", c.TokenSource,
			botTokenSourceSecret, botTokenSourceExtension))
		c.TokenSource, c.TokenProvider, c.tokenSourceInvalid = botTokenSourceExtension, "", true
	}
}

// botConfigured: the app can get its tokens, an App ID with a stored secret or with tokens from an extension.
func botConfigured(appID string, secretStored, fromExtension bool) bool {
	return appID != "" && (secretStored || fromExtension)
}

// botTokenProviderLocked is the provider of the bot app's tokens and true when an extension supplies them, read from
// where botCredentialsLocked reads the app (the app's settings, else manager.json). The provider may be "" (a
// manager.json that names none): the calls then fail, they never fall back to a secret. h.bots.mu is held.
func (h *Manager) botTokenProviderLocked() (string, bool) {
	s := h.bots.set
	if s.AppID != "" && s.TokenSource == botTokenSourceExtension {
		return s.TokenProvider, true
	}
	if s.AppID != "" && s.SecretEnc != "" {
		return "", false
	}
	if c := h.cfg.Bots.Feishu; c.AppID != "" && c.TokenSource == botTokenSourceExtension {
		return c.TokenProvider, true
	}
	return "", false
}

// botAppTokens is the token source of the bot's app when an extension supplies its tokens, nil when it uses its app
// secret (the user sync's primary app, larksync_host.go).
func (h *Manager) botAppTokens(ctx context.Context) larksyncwire.TokenSource {
	if h == nil || h.cfg == nil {
		return nil
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.loadBotsLocked(ctx); err != nil {
		return nil
	}
	provider, ok := h.botTokenProviderLocked()
	if !ok {
		return nil
	}
	appID, _, domain, _, _ := h.botCredentialsLocked()
	return h.botTokenSource(provider, appID, domain)
}

// botTokenTurnOffWarnings are the warnings an extension's detail carries when the bot app's tokens come from a
// contribution of one of ids (the extension, and for a pack the members switching it off switches off): turning it off
// or uninstalling it leaves the bot, its daily sync and its meeting audio without tokens, as nothing falls back to a
// secret. Read from the saved choice, so it holds while the extension is already off. In l; nil when none is used.
func (h *Manager) botTokenTurnOffWarnings(ctx context.Context, ids []string, l i18n.Lang) []string {
	if h == nil || h.cfg == nil {
		return nil
	}
	b := &h.bots
	b.mu.Lock()
	if err := h.loadBotsLocked(ctx); err != nil {
		b.mu.Unlock()
		return nil
	}
	provider, fromExtension := h.botTokenProviderLocked()
	b.mu.Unlock()
	ext, contribution, ok := strings.Cut(provider, "/")
	if !fromExtension || !ok || ext == "" {
		return nil
	}
	canonical := func(id string) string { return id }
	if h.extensions != nil {
		canonical = h.extensions.reg.CanonicalID // an extension renamed since the choice still counts
	}
	ext = canonical(ext)
	if !slices.ContainsFunc(ids, func(id string) bool { return canonical(id) == ext }) {
		return nil
	}
	name := contribution
	if h.extensions != nil {
		if p, ok := h.extensions.reg.LarkTokenProviderFor(provider); ok {
			name = p.Name()
		}
	}
	return []string{i18n.T(l, "hub-extension_lark_tokens.turn_off_bot", i18n.Args{"provider": name})}
}

// botTokens asks provider for appID's tokens (botcard.TokenSource for the bot's client, larksyncwire.TokenSource for
// the user sync). It keeps no token: its callers keep what it returns for as long as it lasts.
type botTokens struct {
	h        *Manager
	calls    larkTokenCalls
	provider string
	appID    string
	// domain is the open platform's base URL (botcard.ResolveDomain), what the provider is told.
	domain string
}

var (
	_ botcard.TokenSource      = (*botTokens)(nil)
	_ larksyncwire.TokenSource = (*botTokens)(nil)
)

// larkTokenCalls are the provider calls botTokens makes: the manager's own (token_providers.go), which tests
// replace (botHub.tokenCalls).
type larkTokenCalls interface {
	larkTenantToken(ctx context.Context, provider, appID, domain string) (wire.LarkTenantTokenResult, error)
	larkUserToken(ctx context.Context, provider string, p wire.LarkUserTokenParams) (wire.LarkUserTokenResult, error)
	larkEndpoint(ctx context.Context, provider, appID, domain string) (wire.LarkEndpointResult, error)
}

func (h *Manager) botTokenSource(provider, appID, domain string) *botTokens {
	var calls larkTokenCalls = h
	if h.bots.tokenCalls != nil {
		calls = h.bots.tokenCalls
	}
	return &botTokens{h: h, calls: calls, provider: provider, appID: appID, domain: botcard.ResolveDomain(domain)}
}

// TenantToken is a new tenant token from the provider.
func (t *botTokens) TenantToken(ctx context.Context) (string, time.Duration, error) {
	res, err := t.calls.larkTenantToken(ctx, t.provider, t.appID, t.domain)
	t.h.noteBotTokens(botTokenCallTenant, err)
	if err != nil {
		return "", 0, err
	}
	return res.AccessToken, time.Duration(res.ExpiresIn) * time.Second, nil
}

// Endpoint is the long connection's address from the provider, with the ping interval it was given.
func (t *botTokens) Endpoint(ctx context.Context) (string, time.Duration, error) {
	res, err := t.calls.larkEndpoint(ctx, t.provider, t.appID, t.domain)
	t.h.noteBotTokens(botTokenCallEndpoint, err)
	if err != nil {
		return "", 0, err
	}
	var ping time.Duration
	if c := res.ClientConfig; c != nil && c.PingInterval > 0 {
		ping = time.Duration(c.PingInterval) * time.Second
	}
	return res.URL, ping, nil
}

// UserToken is a user token from the provider for an authorization code or a refresh token. Its failure is an
// *larksyncwire.Error of the kind the sync acts on: an invalid grant means authorizing again.
func (t *botTokens) UserToken(ctx context.Context, g larksyncwire.UserTokenGrant) (larksyncwire.UserTokenAnswer, error) {
	res, err := t.calls.larkUserToken(ctx, t.provider, wire.LarkUserTokenParams{AppID: wire.LarkAppID(t.appID), Domain: t.domain,
		GrantType: wire.LarkUserGrantType(g.GrantType), Code: g.Code, RedirectUri: g.RedirectURI, CodeVerifier: g.CodeVerifier,
		RefreshToken: g.RefreshToken})
	t.h.noteBotTokens(botTokenCallUser, err)
	if err != nil {
		return larksyncwire.UserTokenAnswer{}, larkUserTokenError(err)
	}
	return larksyncwire.UserTokenAnswer{AccessToken: res.AccessToken, ExpiresIn: int64(res.ExpiresIn),
		RefreshToken: res.RefreshToken, RefreshExpiresIn: int64(res.RefreshTokenExpiresIn), Scope: res.Scope,
		TokenType: larksyncwire.UserTokenType(res.TokenType)}, nil
}

// larkUserTokenError is a provider's failure as the sync's error kinds. The words are the provider error's own,
// which never carry a token, a code or a refresh token (token_providers.go).
func larkUserTokenError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	e := &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "token", Msg: err.Error()}
	var te *larkTokenError
	if !errors.As(err, &te) {
		return e
	}
	switch te.Code {
	case "invalid_grant":
		e.Kind = larksyncwire.ErrKindInvalidGrant
	case "rate_limited":
		e.Kind = larksyncwire.ErrKindRateLimited
		e.RetryAfter = time.Duration(te.RetryAfter * float64(time.Second))
	case "unavailable", "provider_off", "failed":
		e.Kind = larksyncwire.ErrKindTransient
	}
	return e
}

// botTokenStatus is the provider's last answer for the bot's app, for the settings page: when, which call, and its
// failure (never a value). Memory only: the next call after a restart says it again.
type botTokenStatus struct {
	mu   sync.Mutex
	at   time.Time
	call string
	err  error
}

func (h *Manager) noteBotTokens(call string, err error) {
	st := &h.bots.tokenStatus
	st.mu.Lock()
	st.at, st.call, st.err = time.Now(), call, err
	st.mu.Unlock()
}

// botTokenFields are the bot view's token source fields (GET /api/v1/bots/feishu).
type botTokenFields struct {
	// Configured: the app can get its tokens, an App ID with a stored secret or with tokens from an extension
	// (botConfigured). Every "is the bot set up" check reads it, the hub's own included; has_secret says the same for
	// clients from before the token source, so it stays true when an extension supplies the tokens.
	Configured bool `json:"configured"`
	// SecretStored: an App Secret is actually kept for the app (the settings' or manager.json's); false with tokens from
	// an extension.
	SecretStored      bool                   `json:"secret_stored"`
	TokenSource       string                 `json:"token_source"`
	TokenProvider     string                 `json:"token_provider,omitempty"`
	TokenProviderName string                 `json:"token_provider_name,omitempty"`
	TokenProviders    []botTokenProviderView `json:"token_providers"`
	TokenStatus       *botTokenStatusView    `json:"token_status,omitempty"`
	// ConfigSecretIgnored: manager.json still holds an app secret its token source makes the hub ignore.
	ConfigSecretIgnored bool `json:"config_secret_ignored,omitempty"`
	// ConfigTokenSourceInvalid: the app is manager.json's and its token_source there is neither "secret" nor "extension"
	// (checkTokenSource), so no extension is chosen and every token call fails until the file is fixed.
	ConfigTokenSourceInvalid bool `json:"config_token_source_invalid,omitempty"`
}

// botTokenProviderView is an installed provider the owner may choose for the app's cloud.
type botTokenProviderView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Extension string `json:"extension"`
}

type botTokenStatusView struct {
	At    int64  `json:"at"`
	OK    bool   `json:"ok"`
	Call  string `json:"call"`
	Error string `json:"error,omitempty"`
}

// botTokenKind is the provider kind of an app's cloud: "lark" for Lark's, "feishu" for Feishu's and private
// deployments.
func botTokenKind(domain string) string {
	if botcard.ResolveDomain(domain) == botcard.DomainLark {
		return "lark"
	}
	return "feishu"
}

// botTokenView fills v's token source fields; h.bots.mu is not held. configSecret and configInvalid are about
// manager.json: it still holds an app secret the extension mode ignores, and its token_source is not valid.
func (h *Manager) botTokenView(ctx context.Context, v *feishuBotView, provider string, fromExtension bool, domain string, configSecret, configInvalid bool) {
	v.TokenSource = botTokenSourceSecret
	v.TokenProviders = []botTokenProviderView{}
	for _, p := range h.larkTokenProviders(botTokenKind(domain)) {
		v.TokenProviders = append(v.TokenProviders, botTokenProviderView{ID: p.ID(), Name: p.Name(), Extension: p.Extension()})
		if fromExtension && p.ID() == provider {
			v.TokenProviderName = p.Name()
		}
	}
	if !fromExtension {
		return
	}
	v.TokenSource, v.TokenProvider, v.ConfigSecretIgnored = botTokenSourceExtension, provider, configSecret
	v.ConfigTokenSourceInvalid = configInvalid
	if v.TokenProviderName == "" {
		v.TokenProviderName = provider
	}
	st := &h.bots.tokenStatus
	st.mu.Lock()
	at, call, err := st.at, st.call, st.err
	st.mu.Unlock()
	if at.IsZero() {
		return
	}
	v.TokenStatus = &botTokenStatusView{At: at.Unix(), OK: err == nil, Call: call}
	if err != nil {
		v.TokenStatus.Error = botTokenErrorText(err, h.botLang(ctx))
	}
}

// botTokenErrorText is a provider failure in l's words, one line.
func botTokenErrorText(err error, l i18n.Lang) string {
	var te *larkTokenError
	if errors.As(err, &te) {
		return te.Text(l)
	}
	return clip(strings.Join(strings.Fields(i18n.Localize(err, l)), " "), 300)
}

func (h *Manager) botTokenRoutes(api *http.ServeMux) {
	// Switching the bot's app to tokens from an extension: tried before it is saved (switchBotTokenSource).
	api.HandleFunc("POST /api/v1/bots/feishu/token-source", func(w http.ResponseWriter, r *http.Request) {
		if err := h.loadBotSettings(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		var in struct {
			Provider string  `json:"provider"`
			AppID    *string `json:"app_id"`
			Domain   *string `json:"domain"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		status, err := h.switchBotTokenSource(r.Context(), strings.TrimSpace(in.Provider), in.AppID, in.Domain)
		if err != nil {
			writeErr(w, status, err)
			return
		}
		writeJSON(w, h.botView(r.Context()))
	})
	// Testing the token source in use, changing nothing (testBotTokenSource).
	api.HandleFunc("POST /api/v1/bots/feishu/token-source/test", func(w http.ResponseWriter, r *http.Request) {
		if err := h.loadBotSettings(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		if status, err := h.testBotTokenSource(r.Context()); err != nil {
			writeErr(w, status, err)
			return
		}
		writeJSON(w, h.botView(r.Context()))
	})
}

// removeManagedLarkCLIProfile removes lark-cli's managed profile when it holds the secret of the app that now gets
// its tokens from an extension (or of the app it had before): the secret must not stay behind in lark-cli's own store.
// lark-cli then uses its own default profile. Only the managed profile is touched, and only when lark-cli follows the
// bot's app (no profile fixed in manager.json or chosen in the app); a failure (lark-cli refuses to remove its only
// profile) is logged, without any value. Whenever the profile is still there with tokens from an extension, removed
// or not tried, the bot view says so (larkCLIBotView.ManagedKept), read from lark-cli's own list rather than from this
// attempt, so it holds after a restart and clears once the owner removes the profile.
func (h *Manager) removeManagedLarkCLIProfile(ctx context.Context, appIDs ...string) {
	if h == nil || h.cfg == nil || h.cfg.Lark.CLI == nil || h.configuredLarkCLIProfile() != "" || h.larkCLIProfileChoice(ctx) != "" {
		return
	}
	r := cliport.NewRunner(cliwire.Config{Bin: h.cfg.Lark.CLI.Bin, Timeout: 15 * time.Second})
	if r == nil {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	profiles, err := r.Profiles(pctx)
	if err != nil {
		h.logf("larkcli: list profiles before removing the managed one: %v", err)
		return
	}
	for _, p := range profiles {
		if p.Name != managedLarkCLIProfile || p.AppID == "" || !slices.Contains(appIDs, p.AppID) {
			continue
		}
		if err := r.RemoveProfile(pctx, managedLarkCLIProfile); err != nil {
			h.logf("larkcli: remove the managed profile %s of app %s: %v", managedLarkCLIProfile, p.AppID, err)
			return
		}
		h.logf("larkcli: removed the managed profile %s of app %s (its tokens come from an extension now)", managedLarkCLIProfile, p.AppID)
		return
	}
}

// testBotTokenSource tries the extension the bot's app gets its tokens from as it is saved: a new tenant token through
// it (on a client of its own, so the running bot's token is untouched) and the bot's info with that token. Only the
// status records it: nothing is saved, the bot is not reconnected and no credentials change is audited.
func (h *Manager) testBotTokenSource(ctx context.Context) (int, error) {
	b := &h.bots
	b.mu.Lock()
	if err := h.loadBotsLocked(ctx); err != nil {
		b.mu.Unlock()
		return http.StatusServiceUnavailable, err
	}
	provider, fromExtension := h.botTokenProviderLocked()
	id, _, dom, _, _ := h.botCredentialsLocked()
	b.mu.Unlock()
	if !fromExtension {
		return http.StatusConflict, i18n.Err("hub-bots.token_source_not_extension")
	}
	if !botport.Available(h.modules()) {
		return http.StatusServiceUnavailable, botport.ErrUnavailable
	}
	l := h.botLang(ctx)
	vctx, cancel := context.WithTimeout(ctx, botTokenTestTimeout)
	_, err := botport.NewWithTokens(id, h.botTokenSource(provider, id, dom), dom, nil).BotInfo(vctx)
	cancel()
	h.noteBotTokens(botTokenCallTest, err)
	if err != nil {
		return http.StatusBadGateway, errors.New(i18n.T(l, "hub-bots.token_source_test_failed", i18n.Args{"error": botTokenErrorText(err, l)}))
	}
	return http.StatusOK, nil
}

// switchBotTokenSource makes provider the source of the bot app's tokens (appID and domain, when given, replace the
// app's): one tenant token through it and the bot's info with it first; only when both work is it saved, the kept
// secret deleted and the bot reconnected. On failure nothing changes and the status says why; the HTTP status of
// the answer comes with the error.
func (h *Manager) switchBotTokenSource(ctx context.Context, provider string, appID, domain *string) (int, error) {
	if provider == "" {
		return http.StatusBadRequest, i18n.Err("hub-bots.token_provider_needed")
	}
	release, err := h.acquireFeishuBind(ctx)
	if err != nil {
		return http.StatusConflict, err
	}
	defer release()
	b := &h.bots
	b.mu.Lock()
	if err := h.loadBotsLocked(ctx); err != nil {
		b.mu.Unlock()
		return http.StatusServiceUnavailable, err
	}
	id, _, dom, _, _ := h.botCredentialsLocked()
	_, fromExtension := h.botTokenProviderLocked()
	b.mu.Unlock()
	curID, curDom := id, dom
	if appID != nil {
		id = strings.TrimSpace(*appID)
	}
	if domain != nil {
		dom = strings.TrimSpace(*domain)
	}
	if id == "" {
		return http.StatusBadRequest, i18n.Err("hub-bots.token_source_needs_app")
	}
	if fromExtension && (id != curID || botcard.ResolveDomain(dom) != botcard.ResolveDomain(curDom)) {
		// While an extension supplies the tokens the app stays as it is: a switch never moves the bot to another app (and
		// ends its pairing) because an App ID was edited. Another app comes through its App Secret, or after clearing it.
		return http.StatusConflict, i18n.Err("hub-bots.token_source_app_locked")
	}
	if !botport.Available(h.modules()) {
		return http.StatusServiceUnavailable, botport.ErrUnavailable
	}
	l := h.botLang(ctx)
	vctx, cancel := context.WithTimeout(ctx, botTokenTestTimeout)
	_, err = botport.NewWithTokens(id, h.botTokenSource(provider, id, dom), dom, nil).BotInfo(vctx)
	cancel()
	h.noteBotTokens(botTokenCallTest, err)
	if err != nil {
		return http.StatusBadGateway, errors.New(i18n.T(l, "hub-bots.token_source_failed", i18n.Args{"error": botTokenErrorText(err, l)}))
	}

	b.mu.Lock()
	if ctx.Err() != nil {
		b.mu.Unlock()
		return http.StatusServiceUnavailable, ctx.Err()
	}
	cur := &b.set
	previous := cur.copy()
	next := cur.copy()
	next.AppID, next.Domain, next.SecretEnc = id, dom, ""
	next.TokenSource, next.TokenProvider = botTokenSourceExtension, provider
	d := map[string]any{"app_id": id, "token_source": botTokenSourceExtension, "token_provider": provider}
	if dom != "" {
		d["domain"] = dom
	}
	ownerLeft := false // another app: the paired owner goes, and with them the meeting joins they picked
	if id != cur.AppID {
		if cur.Owner != nil {
			d["owner_reset"] = true
			ownerLeft = true
		}
		cur.Owner, cur.Pairing, cur.TopicChats, cur.AISources, cur.Handoff, cur.GroupAccess, cur.GuestSources = nil, nil, nil, nil, nil, nil, nil
	}
	cur.Registration, cur.RegistrationDeviceEnc, cur.RegistrationSecretEnc = nil, "", ""
	h.clearBotConfigureOnChangeLocked(next)
	cur.AppID, cur.Domain, cur.SecretEnc = next.AppID, next.Domain, ""
	cur.TokenSource, cur.TokenProvider = next.TokenSource, next.TokenProvider
	if err := h.saveBotSettingsLocked(); err != nil {
		b.set = previous
		b.mu.Unlock()
		return http.StatusServiceUnavailable, errBotSettingsSave
	}
	b.mu.Unlock()
	h.auditBot(ctx, botRecord{auditBotCredentials, d})
	if ownerLeft {
		h.larkMeeting().ForgetOwner(ctx) // the joins the owner picked go with them, quietly
		h.revokeMeetings(ctx)            // and the bookings, at once and for good
	}
	h.restartBot()
	syncCtx := h.ctx
	if syncCtx == nil {
		syncCtx = context.Background()
	}
	h.removeManagedLarkCLIProfile(syncCtx, previous.AppID, id)
	h.refreshLarkCLIConnector(syncCtx)
	h.sendReport()
	return http.StatusOK, nil
}
