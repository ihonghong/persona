package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyStatusTimeout     = 1500 * time.Millisecond
	agyStatusCacheTTL    = 5 * time.Minute
	agyUsageMinInterval  = 5 * time.Minute
	agyUsageErrorBackoff = 30 * time.Minute
	agyUsageProbeTimeout = 25 * time.Second
	// agyUsageCLITimeout bounds `agy usage --json` (about 4 s on agy 1.5.24) inside agyUsageProbeTimeout.
	agyUsageCLITimeout     = 15 * time.Second
	agyUsageCLIOutputLimit = 1 << 20
	// agyUsageCLIRetry is how long a wrapper whose agy lacks `usage` is read through ACP alone before trying again, so
	// an upgrade is noticed within a day. A launcher whose usage-only read gave no quota while its source read did is
	// read on its source for as long.
	agyUsageCLIRetry = 24 * time.Hour
	// agyWrapperIdentityTTL is how long a wrapper's account from GetUserStatus labels its `usage --json` readings.
	agyWrapperIdentityTTL = 6 * time.Hour
	// agyWrapperIdentityRetry is how long a failed account read waits before the next ACP start.
	agyWrapperIdentityRetry = agyUsageErrorBackoff
	agyUsageParallel        = 3
	agyUsagePrefix          = "agy-launcher:"
	agyNativeService        = "/exa.language_server_pb.LanguageServerService/"
)

var (
	agyNativeHTTPPortRE = lazyre.New(`(?m)random port at (\d+) for HTTP(?:\r?\n|$)`)
	agyLocalUserStatus  = probeLocalAgyUserStatus
	agyUsageProbeFunc   = probeAgyWrapperUsage
	agyUsageCLIProbe    = probeAgyWrapperUsageCLI
	agyUsageACPProbe    = probeAgyWrapperUsageACP
	agyWrapperGeminiOf  = readAgyWrapperGemini
	// agyUsageUnsupportedRE matches how an agy before 1.5.22 refuses the `usage` subcommand.
	agyUsageUnsupportedRE = lazyre.New(`(?i)unexpected argument|unknown (?:sub)?command|unrecognized (?:sub)?command|no such (?:sub)?command`)
	agyUsageNow           = time.Now
)

type agyUsageProbe struct {
	next   time.Time
	failed bool
}

type agyUsageLauncher struct {
	name       string
	path       string
	profileID  string
	profileEnv map[string]string
	// usageRoot is the folder of usage-only directories (usagedir.Folder in the node's data directory), "" for none.
	usageRoot string
	// gemini is the ~/.gemini this launcher's agy uses when it is known: a profile's, or the one a wrapper's agy
	// process was seen with in its last ACP probe. "" reads the quota where the launcher's agy would anyway.
	gemini string
}

func (l agyUsageLauncher) sourceKey() string {
	if l.profileID != "" {
		return agyProfileScope(l.profileID)
	}
	return proto.AgyLauncherUsageSource(l.name)
}

func agyWrapperStateKey(launcher agyUsageLauncher) string {
	return launcher.name + "\x00" + launcher.path
}

// isAgyWrapperLauncher: a per-account agy wrapper the usage poller asks through `<launcher> usage --json` or
// `<launcher> acp`. A remote-agent
// launcher is none: `agy acp` takes no --remote-agent, and the built-in remote row is no command of its own.
func isAgyWrapperLauncher(l proto.Launcher) bool {
	return l.Agent == agyAgent && l.Name != "" && l.Name != agyAgent && !l.RemoteAgent && (l.Source == "path" || l.Source == "zshrc")
}

// agyUsageLaunchers uses the existing launcher discovery. A cached list without wrappers needs no background shell scan.
func (n *Node) agyUsageLaunchers(ctx context.Context) []proto.Launcher {
	launcherCache.Lock()
	cached := launcherCache.list
	launcherCache.Unlock()
	if cached == nil {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ := n.launchers(ctx)
		return list
	}
	for _, l := range cached {
		if isAgyWrapperLauncher(l) {
			return n.cachedLaunchers()
		}
	}
	return n.withAgyProfileLaunchers(nil)
}

// collectAgyWrapperUsage polls due wrappers outside the usage lock. Empty or failed reads back off, invalidate cached
// wrapper identity, and retain the last sample. Manual refreshes bypass interval/backoff throttling and re-verify
// wrapper identities via ACP GetUserStatus. Scheduled rounds that observe distinct Antigravity AccountKeys sharing
// identical non-empty timed window ResetsAt values (to the second) run at most one bounded ACP recheck pass.
func (n *Node) collectAgyWrapperUsage(
	ctx context.Context,
	previous map[string]agyUsageProbe,
	existing map[string]proto.UsageNodeAccount,
	found map[string]proto.UsageNodeAccount,
	mode usageRefreshMode,
) map[string]agyUsageProbe {
	if ctx.Err() != nil {
		return nil
	}
	launchers := n.agyUsageLaunchers(ctx)
	if len(launchers) == 0 || ctx.Err() != nil {
		return nil
	}
	launcherCache.Lock()
	scripts := maps.Clone(launcherCache.scripts)
	launcherCache.Unlock()

	force := mode == usageRefreshManual
	now := agyUsageNow()
	usageRoot := ""
	if n.dir != "" {
		usageRoot = filepath.Join(n.dir, usagedir.Folder)
		usagedir.Sweep(usageRoot, now)
	}
	allWrappers := make(map[string]agyUsageLauncher)
	var due []agyUsageLauncher
	for _, l := range launchers {
		if !isAgyWrapperLauncher(l) && l.Source != agyProfileSource {
			continue
		}
		target := agyUsageLauncher{name: l.Name, usageRoot: usageRoot}
		if l.Source == agyProfileSource {
			target.profileID = string(l.ProfileID)
		} else if l.Source == "path" {
			target.path = scripts[l.Name]
		}
		sourceKey := target.sourceKey()
		if _, seen := allWrappers[sourceKey]; seen {
			continue
		}
		allWrappers[sourceKey] = target
		if !force && now.Before(previous[l.Name].next) {
			continue
		}
		due = append(due, target)
	}
	if len(due) == 0 || ctx.Err() != nil {
		return nil
	}

	updates := make(map[string]agyUsageProbe)
	failedSources := make(map[string]bool)
	var mu sync.Mutex
	probeTargets := func(targets []agyUsageLauncher, forceIdentity bool) {
		var probes errgroup.Group
		probes.SetLimit(agyUsageParallel)
		for _, target := range targets {
			if ctx.Err() != nil {
				break
			}
			target := target
			probes.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				if forceIdentity || previous[target.name].failed {
					agyWrapperState.invalidateIdentity(agyWrapperStateKey(target))
				}
				started := agyUsageNow()
				probeCtx, cancel := context.WithTimeout(ctx, agyUsageProbeTimeout)
				defer cancel()
				var account proto.UsageNodeAccount
				if target.profileID != "" {
					account = n.probeAgyProfileUsage(probeCtx, target)
				} else {
					account = agyUsageProbeFunc(probeCtx, target)
				}
				if ctx.Err() != nil {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				sourceKey := target.sourceKey()
				if probeCtx.Err() != nil || len(account.Windows) == 0 {
					agyWrapperState.invalidateIdentity(agyWrapperStateKey(target))
					updates[target.name] = agyUsageProbe{next: started.Add(agyUsageErrorBackoff), failed: true}
					failedSources[sourceKey] = true
					delete(found, sourceKey)
					return nil
				}
				updates[target.name] = agyUsageProbe{next: started.Add(agyUsageMinInterval)}
				delete(failedSources, sourceKey)
				account.SourceKey = sourceKey
				account.Launchers = []string{target.name}
				found[sourceKey] = account
				return nil
			})
		}
		_ = probes.Wait()
	}

	probeTargets(due, force)
	if ctx.Err() != nil {
		return nil
	}
	if !force {
		if colliding := collidingAgyWrapperTargets(existing, found, allWrappers, failedSources, agyUsageNow()); len(colliding) > 0 {
			probeTargets(colliding, true)
			if ctx.Err() != nil {
				return nil
			}
		}
	}
	return updates
}

func (n *Node) probeAgyProfileUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	ctx, done := n.trackAgyProfileCall(ctx, launcher.profileID)
	defer done()
	var empty proto.UsageNodeAccount
	env, err := enabledAgyProfileEnv(n.home, launcher.profileID)
	if err != nil {
		return empty
	}
	launcher.path, launcher.profileEnv = n.builtinAgyExecutable(), env
	launcher.gemini = filepath.Join(env["HOME"], ".gemini")
	if launcher.path == "" {
		return empty
	}
	before, signedIn, err := readAgyProfileSignIn(n.home, launcher.profileID)
	if err != nil || !signedIn {
		return empty
	}
	account, result := agyUsageCLIProbe(ctx, launcher)
	after, _, err := readAgyProfileSignIn(n.home, launcher.profileID)
	if !result.read || err != nil || before != after {
		return empty
	}
	account.AccountKey = agySignInDigest(before)
	return account
}

func (n *Node) filterAgyProfileUsage(view map[string]proto.UsageNodeAccount) {
	var eligible map[string]bool
	for source := range view {
		if !strings.HasPrefix(source, agyProfileSource+":") {
			continue
		}
		if eligible == nil {
			eligible = make(map[string]bool)
			for _, profile := range n.withAgyProfileLaunchers(nil) {
				eligible[profile.QuotaScope] = true
			}
		}
		if !eligible[source] {
			delete(view, source)
		}
	}
}

type agyTimedReset struct {
	minutes int
	model   string
	reset   int64
}

// agyTimedResetSignature canonicalizes the non-empty, non-expired timed windows (exact to the second) of an
// Antigravity sample. Open/full windows without a ResetsAt timestamp are excluded so two idle full accounts never
// look like a cross-account collision.
func agyTimedResetSignature(windows []proto.UsageWindow, now time.Time) (string, bool) {
	var timed []agyTimedReset
	for _, w := range windows {
		if w.ResetsAt == nil || !w.ResetsAt.After(now) {
			continue
		}
		timed = append(timed, agyTimedReset{
			minutes: w.WindowMinutes,
			model:   strings.ToLower(strings.TrimSpace(w.Model)),
			reset:   w.ResetsAt.UTC().Unix(),
		})
	}
	if len(timed) == 0 {
		return "", false
	}
	slices.SortFunc(timed, func(a, b agyTimedReset) int {
		if c := cmp.Compare(a.minutes, b.minutes); c != 0 {
			return c
		}
		if c := cmp.Compare(a.model, b.model); c != 0 {
			return c
		}
		return cmp.Compare(a.reset, b.reset)
	})
	var b strings.Builder
	for i, t := range timed {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strconv.Itoa(t.minutes))
		b.WriteByte('\x00')
		b.WriteString(t.model)
		b.WriteByte('\x00')
		b.WriteString(strconv.FormatInt(t.reset, 10))
	}
	return b.String(), true
}

// collidingAgyWrapperTargets finds wrapper launchers participating in a same-host Antigravity timed-reset collision
// where at least two distinct non-empty AccountKeys share the exact same timed window ResetsAt signature and at least
// one colliding sample was collected in this round.
func collidingAgyWrapperTargets(
	existing, found map[string]proto.UsageNodeAccount,
	wrappers map[string]agyUsageLauncher,
	failedSources map[string]bool,
	now time.Time,
) []agyUsageLauncher {
	merged := make(map[string]proto.UsageNodeAccount, len(existing)+len(found))
	for source, account := range existing {
		if !isAgyUsageProvider(account.Provider) || now.Sub(account.SampledAt) > usageWindowsMaxAge {
			continue
		}
		merged[source] = account
	}
	for source, account := range found {
		if !isAgyUsageProvider(account.Provider) {
			continue
		}
		merged[source] = account
	}

	type sigGroup struct {
		accountKeys map[string]struct{}
		sources     []string
		hasFound    bool
	}
	groups := make(map[string]*sigGroup)
	for source, account := range merged {
		if account.AccountKey == "" {
			continue
		}
		sig, ok := agyTimedResetSignature(account.Windows, now)
		if !ok {
			continue
		}
		g := groups[sig]
		if g == nil {
			g = &sigGroup{accountKeys: make(map[string]struct{})}
			groups[sig] = g
		}
		g.accountKeys[account.AccountKey] = struct{}{}
		g.sources = append(g.sources, source)
		if _, inFound := found[source]; inFound {
			g.hasFound = true
		}
	}

	var out []agyUsageLauncher
	seen := make(map[string]bool)
	for _, g := range groups {
		if len(g.accountKeys) < 2 || !g.hasFound {
			continue
		}
		for _, source := range g.sources {
			if seen[source] || failedSources[source] {
				continue
			}
			target, ok := wrappers[source]
			if !ok {
				continue
			}
			seen[source] = true
			out = append(out, target)
		}
	}
	slices.SortFunc(out, func(a, b agyUsageLauncher) int { return cmp.Compare(a.name, b.name) })
	return out
}

func isAgyUsageProvider(provider string) bool {
	return strings.EqualFold(provider, agyAgent) || strings.EqualFold(provider, "antigravity")
}

// replaceSingleAgyRuntimeUsage preserves replacement for a legacy companion with one account. Once a runtime has
// reported multiple accounts, a locally inferred identity cannot safely replace any of them.
func replaceSingleAgyRuntimeUsage(accounts map[string]proto.UsageNodeAccount, base string, sampledAt time.Time) bool {
	if legacy, ok := accounts[base]; ok && isAgyUsageProvider(legacy.Provider) && sampledAt.Before(legacy.SampledAt) {
		return false
	}
	var previous string
	for source, account := range accounts {
		if strings.HasPrefix(source, base+":") && isAgyUsageProvider(account.Provider) {
			if previous != "" || sampledAt.Before(account.SampledAt) {
				return false
			}
			previous = source
		}
	}
	delete(accounts, previous)
	return true
}

// replaceBuiltinAgyRuntimeUsage ensures the single-slot built-in "runtime:agy" source evicts any older
// "runtime:agy" / "runtime:agy:*" Antigravity entries when switching accounts or refreshing a verified account.
// It rejects out-of-order reports older than an existing "runtime:agy" Antigravity reading and never touches
// other runtimes ("runtime:agydesktop*", "runtime:antigravity-desktop*", "agy-launcher:*", custom runtimes) or
// non-Antigravity providers.
func replaceBuiltinAgyRuntimeUsage(accounts map[string]proto.UsageNodeAccount, targetSource string, sampledAt time.Time) bool {
	const base = "runtime:" + agyRuntimeID
	const prefix = base + ":"
	var stale []string
	for source, account := range accounts {
		if (source != base && !strings.HasPrefix(source, prefix)) || !isAgyUsageProvider(account.Provider) {
			continue
		}
		if sampledAt.Before(account.SampledAt) {
			return false
		}
		if source != targetSource {
			stale = append(stale, source)
		}
	}
	for _, source := range stale {
		delete(accounts, source)
	}
	return true
}

// hasBuiltinAgyNamedOrKeyedEntry reports whether accounts already holds an identified built-in "runtime:agy"
// Antigravity entry (either a keyed "runtime:agy:<key>" slot or a non-placeholder named "runtime:agy" entry).
func hasBuiltinAgyNamedOrKeyedEntry(accounts map[string]proto.UsageNodeAccount) bool {
	const base = "runtime:" + agyRuntimeID
	const prefix = base + ":"
	for k, existing := range accounts {
		if !isAgyUsageProvider(existing.Provider) {
			continue
		}
		if strings.HasPrefix(k, prefix) {
			return true
		}
		if k == base && agyUsageLabel(existing.UsageAccount) != "" {
			return true
		}
	}
	return false
}

func invalidateAgyIdentityCache() {
	agyIdentityCache.mu.Lock()
	agyIdentityCache.checked = false
	agyIdentityCache.at = time.Time{}
	agyIdentityCache.value = agyUserIdentity{}
	agyIdentityCache.mu.Unlock()
}

func isBuiltinAgyRuntimeSource(source string) bool {
	return source == "runtime:"+agyRuntimeID || strings.HasPrefix(source, "runtime:"+agyRuntimeID+":")
}

func mergeUsageLaunchers(existing, extra []string) []string {
	var out []string
	add := func(items []string) {
		for _, raw := range items {
			name := strings.TrimSpace(raw)
			if name != "" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	add(existing)
	add(extra)
	slices.Sort(out)
	return out
}

func agySampleLaunchers(source string, account proto.UsageNodeAccount) []string {
	if isBuiltinAgyRuntimeSource(source) {
		return mergeUsageLaunchers(account.Launchers, []string{agyAgent})
	}
	return mergeUsageLaunchers(nil, account.Launchers)
}

func (n *Node) backfillAgyWrapperLaunchers(view map[string]proto.UsageNodeAccount) {
	need := false
	for source, account := range view {
		if strings.HasPrefix(source, agyUsagePrefix) && len(account.Launchers) == 0 {
			need = true
			break
		}
	}
	if !need {
		return
	}
	bySource := make(map[string]string)
	for _, l := range n.cachedLaunchers() {
		if !isAgyWrapperLauncher(l) {
			continue
		}
		source := proto.AgyLauncherUsageSource(l.Name)
		if _, exists := bySource[source]; !exists {
			bySource[source] = l.Name
		}
	}
	for source, account := range view {
		if strings.HasPrefix(source, agyUsagePrefix) && len(account.Launchers) == 0 {
			if name := bySource[source]; name != "" {
				account.Launchers = []string{name}
				view[source] = account
			}
		}
	}
}

// dedupeAgyUsage keeps the newest sample per account, using an unambiguous email when a key is missing.
// A tied runtime sample wins. Launchers from deduplicated sources are preserved on the surviving sample.
func dedupeAgyUsage(accounts map[string]proto.UsageNodeAccount) {
	isAgySample := func(source string, account proto.UsageNodeAccount) bool {
		return isAgyUsageProvider(account.Provider) &&
			(strings.HasPrefix(source, "runtime:agy") || strings.HasPrefix(source, agyUsagePrefix))
	}
	emailKeys := make(map[string]string)
	for source, account := range accounts {
		if !isAgySample(source, account) || account.AccountKey == "" {
			continue
		}
		if email := agyUsageEmail(cmp.Or(account.AccountLabel, account.Name)); email != "" {
			if key, seen := emailKeys[email]; seen && key != account.AccountKey {
				emailKeys[email] = "" // The email cannot identify a unique keyed account.
			} else {
				emailKeys[email] = account.AccountKey
			}
		}
	}

	latest := make(map[string]string)
	for source, account := range accounts {
		if !isAgySample(source, account) {
			continue
		}
		account.Launchers = agySampleLaunchers(source, account)
		accounts[source] = account
		group := "key:" + account.AccountKey
		if account.AccountKey == "" {
			email := agyUsageEmail(cmp.Or(account.AccountLabel, account.Name))
			key, seen := emailKeys[email]
			if email == "" || seen && key == "" {
				continue
			}
			if key == "" {
				group = "email:" + email
			} else {
				group = "key:" + key
				account.AccountKey = key
				accounts[source] = account
			}
		}
		previous, seen := latest[group]
		if !seen {
			latest[group] = source
			continue
		}
		prevAccount := accounts[previous]
		mergedLaunchers := mergeUsageLaunchers(account.Launchers, prevAccount.Launchers)
		order := account.SampledAt.Compare(prevAccount.SampledAt)
		if order > 0 || order == 0 && source > previous {
			account.Launchers = mergedLaunchers
			accounts[source] = account
			delete(accounts, previous)
			latest[group] = source
		} else {
			prevAccount.Launchers = mergedLaunchers
			accounts[previous] = prevAccount
			delete(accounts, source)
		}
	}
}

func agyUsageEmail(name string) string {
	if !strings.Contains(name, "@") {
		return ""
	}
	return strings.ToLower(cleanAgyText(name, 0))
}

// probeAgyWrapperUsage reads one wrapper's quota. agy 1.5.22 and later answer `<wrapper> usage --json` without a
// model request or a language server, so that is the usual read. The subcommand reports no account, while
// dedupeAgyUsage needs the account key to merge a wrapper with the companion or with another wrapper on the same
// sign-in. The account therefore comes from the ACP worker's GetUserStatus, cached per wrapper for
// agyWrapperIdentityTTL: a wrapper whose identity is unknown or due is read through ACP as before, which yields its
// quota and its account in one start, and the rounds in between use the subcommand with the cached account. The account
// is never read from agy's credential files; only the token's end time is (usagedir.TokenDue), to read on the
// source when agy is about to renew it. A wrapper is a per-account launcher, so a sign-in change inside it is
// rare; the cost of the TTL is that such a change keeps the old name and key for at most that long. An agy that does
// not know the subcommand is remembered for agyUsageCLIRetry and read through ACP alone, so an old agy runs one
// process per round, not two.
func probeAgyWrapperUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	key := agyWrapperStateKey(launcher)
	id, idFresh := agyWrapperState.identity(key, agyUsageNow())
	if launcher.gemini == "" {
		launcher.gemini = agyWrapperState.dirs.Gemini(key)
	}
	cli := agyWrapperState.cliSupported(key, agyUsageNow())
	if cli && idFresh {
		account, result := agyUsageCLIProbe(ctx, launcher)
		switch result {
		case agyUsageCLIRead:
			if len(account.Windows) == 0 {
				agyWrapperState.invalidateIdentity(key)
				return account
			}
			return withAgyWrapperIdentity(account, id)
		case agyUsageCLIUnsupported:
			agyWrapperState.markCLIUnsupported(key, agyUsageNow())
		}
		if ctx.Err() != nil {
			agyWrapperState.invalidateIdentity(key)
			return proto.UsageNodeAccount{}
		}
		cli = false // Tried this round: fall back to the ACP worker.
	}
	account, id, ok := agyUsageACPProbe(ctx, launcher)
	if ctx.Err() != nil {
		agyWrapperState.invalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	if len(account.Windows) > 0 {
		agyWrapperState.storeIdentity(key, id, ok, agyUsageNow())
		return account
	}
	if !cli {
		agyWrapperState.invalidateIdentity(key)
		return account
	}
	cliAccount, result := agyUsageCLIProbe(ctx, launcher)
	if ctx.Err() != nil {
		agyWrapperState.invalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	switch result {
	case agyUsageCLIRead:
		if len(cliAccount.Windows) > 0 {
			// The ACP worker gave no quota while the subcommand succeeded. Wait agyWrapperIdentityRetry before
			// another ACP start so an agy whose ACP worker keeps failing still reports quota meanwhile.
			agyWrapperState.storeIdentity(key, agyUserIdentity{}, false, agyUsageNow())
			return cliAccount
		}
	case agyUsageCLIUnsupported:
		agyWrapperState.markCLIUnsupported(key, agyUsageNow())
	}
	agyWrapperState.invalidateIdentity(key)
	return account
}

func withAgyWrapperIdentity(account proto.UsageNodeAccount, id agyUserIdentity) proto.UsageNodeAccount {
	if len(account.Windows) == 0 {
		return account
	}
	account.Name = cmp.Or(id.plan, "Antigravity")
	account.AccountLabel = id.name
	account.Plan = id.plan
	account.AccountKey = id.accountKey
	return account
}

// agyUsageCLIResult is what one `usage` probe settled, as the facts it learned rather than a numbered state. Neither
// fact: a timeout, a failed read or an unusable answer, and ACP is tried this round.
type agyUsageCLIResult struct {
	read        bool // a usage answer; its windows may be empty
	unsupported bool // an agy before 1.5.22: no `usage` subcommand
}

var (
	agyUsageCLIFailed      = agyUsageCLIResult{}
	agyUsageCLIRead        = agyUsageCLIResult{read: true}
	agyUsageCLIUnsupported = agyUsageCLIResult{unsupported: true}
)

type agyWrapperIdentityEntry struct {
	value agyUserIdentity
	ok    bool
	at    time.Time
}

// agyWrapperState is what the wrapper probes remember between rounds, keyed by launcher name and path. It lives as
// long as the node and holds one entry per discovered wrapper.
var agyWrapperState = &agyWrapperMemory{}

type agyWrapperMemory struct {
	mu                  sync.Mutex
	ids                 map[string]agyWrapperIdentityEntry
	cliUnsupportedUntil map[string]time.Time
	dirs                usagedir.Memory // a wrapper's ~/.gemini goes with its identity
}

// identity returns the cached account and whether it is still fresh. A failed read is fresh for
// agyWrapperIdentityRetry, with no account, so the subcommand reports the quota anonymously meanwhile.
func (m *agyWrapperMemory) identity(key string, now time.Time) (agyUserIdentity, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, seen := m.ids[key]
	if !seen {
		return agyUserIdentity{}, false
	}
	ttl := agyWrapperIdentityTTL
	if !e.ok {
		ttl = agyWrapperIdentityRetry
	}
	age := now.Sub(e.at)
	return e.value, age >= 0 && age < ttl
}

func (m *agyWrapperMemory) storeIdentity(key string, id agyUserIdentity, ok bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids = map[string]agyWrapperIdentityEntry{}
	}
	if !ok {
		id = agyUserIdentity{}
	}
	m.ids[key] = agyWrapperIdentityEntry{value: id, ok: ok, at: now}
}

func (m *agyWrapperMemory) invalidateIdentity(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ids, key)
	m.dirs.Learn(key, "")
}

func (m *agyWrapperMemory) cliSupported(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !now.Before(m.cliUnsupportedUntil[key])
}

func (m *agyWrapperMemory) markCLIUnsupported(key string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cliUnsupportedUntil == nil {
		m.cliUnsupportedUntil = map[string]time.Time{}
	}
	m.cliUnsupportedUntil[key] = now.Add(agyUsageCLIRetry)
}

func (m *agyWrapperMemory) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids, m.cliUnsupportedUntil = nil, nil
	m.dirs.Reset()
}

// probeAgyWrapperUsageCLI runs `<wrapper> usage --json` in a private directory with the same environment as the ACP
// worker, in a session of its own whose whole group is killed on timeout or cancel; where the launcher's ~/.gemini is
// known, on its usage-only directory first (usagedir.Read).
func probeAgyWrapperUsageCLI(ctx context.Context, launcher agyUsageLauncher) (account proto.UsageNodeAccount, result agyUsageCLIResult) {
	key, source := agyWrapperStateKey(launcher), ""
	if agyWrapperState.dirs.UsageOnly(key, agyUsageNow()) {
		source = launcher.gemini
	}
	if usagedir.Read(launcher.usageRoot, source, agyUsageNow(), func(gemini string) (bool, bool) {
		started := time.Now()
		account, result = runAgyUsageCLI(ctx, launcher, gemini)
		return result == agyUsageCLIRead && len(account.Windows) > 0, ctx.Err() != nil || time.Since(started) >= agyUsageCLITimeout
	}) {
		agyWrapperState.dirs.SourceOnly(key, agyUsageNow().Add(agyUsageCLIRetry))
	}
	return account, result
}

// readAgyWrapperGemini is the ~/.gemini the agy processes below pid (a wrapper's ACP probe) use
// (usagedir.GeminiBelow); "" where it can't be told (Windows has no environment reader).
func readAgyWrapperGemini(ctx context.Context, pid int) string {
	procs, err := listProcs(ctx)
	if err != nil {
		return ""
	}
	parents, names := map[int]int{}, map[int]string{}
	for p, info := range procs {
		parents[p], names[p] = info.ppid, info.cmd
	}
	args := func(p int) []byte {
		raw, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p), "cmdline")) // macOS: procEnvBytes starts with it
		return raw
	}
	return usagedir.GeminiBelow(pid, parents, names, args, procEnvBytes, agyRootsMaxProcs)
}

// runAgyUsageCLI runs one `usage --json` read, with --gemini_dir gemini before the subcommand when gemini is set.
func runAgyUsageCLI(ctx context.Context, launcher agyUsageLauncher, gemini string) (proto.UsageNodeAccount, agyUsageCLIResult) {
	var empty proto.UsageNodeAccount
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, agyUsageCLIFailed
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, agyUsageCLIFailed
	}
	ctx, cancel := context.WithTimeout(ctx, agyUsageCLITimeout)
	defer cancel()
	args, shellArgs := []string{"usage", "--json"}, "usage --json"
	if gemini != "" {
		args = append([]string{"--gemini_dir", gemini}, args...)
		shellArgs = "--gemini_dir " + scriptPath(gemini) + " " + shellArgs
	}
	cmd := agyWrapperCommand(ctx, launcher, dir, args, shellArgs)
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	stdout := &cappedBuffer{max: agyUsageCLIOutputLimit}
	stderr := &cappedBuffer{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return empty, agyUsageCLIFailed
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return empty, agyUsageCLIFailed
	}
	if runErr == nil && stdout.dropped > 0 {
		return empty, agyUsageCLIFailed
	}
	sampledAt := agyUsageNow().UTC()
	windows, result := parseAgyUsageCLI(stdout.buf, stderr.buf, runErr == nil, sampledAt)
	if result != agyUsageCLIRead {
		return empty, result
	}
	return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
		Provider: agyAgent, Name: "Antigravity", SampledAt: sampledAt, Windows: windows,
	}}, agyUsageCLIRead
}

// parseAgyUsageCLI reads `agy usage --json`: {"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name",
// "buckets":[{"id","window","remaining_fraction","reset_time"}]}]}}} (agy 1.5.24, checked on 2026-12-04). Top-level
// data.buckets are read too. Shell startup output before the JSON line is skipped. An agy before 1.5.22 exits non-zero
// with `unexpected argument "usage"`; any failed exit without a usage answer counts as that.
func parseAgyUsageCLI(stdout, stderr []byte, exited bool, now time.Time) ([]proto.UsageWindow, agyUsageCLIResult) {
	type cliGroup struct {
		Name        string                        `json:"name"`
		DisplayName string                        `json:"displayName"`
		Buckets     agyQuotaList[json.RawMessage] `json:"buckets"`
	}
	type cliUsageEnv struct {
		Status  string `json:"status"`
		Command *struct {
			Name string `json:"name"`
			Data *struct {
				Buckets agyQuotaList[json.RawMessage] `json:"buckets"`
				Groups  agyQuotaList[cliGroup]        `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	var env cliUsageEnv
	decoded := false
	for line := range quota.Candidates(stdout) {
		var cand cliUsageEnv
		if json.Unmarshal(line, &cand) == nil && cand.Command != nil && cand.Command.Name == "usage" {
			env = cand
			decoded = true
			break
		}
	}
	if !decoded {
		if !exited || agyUsageUnsupportedRE.Match(stdout) || agyUsageUnsupportedRE.Match(stderr) {
			return nil, agyUsageCLIUnsupported
		}
		return nil, agyUsageCLIFailed
	}
	if !exited || env.Command.Data == nil || env.Status != "" && !strings.EqualFold(env.Status, "SUCCESS") {
		return nil, agyUsageCLIFailed
	}
	groups := []agyQuotaGroup{{buckets: env.Command.Data.Buckets}}
	for _, g := range env.Command.Data.Groups {
		groups = append(groups, agyQuotaGroup{name: cmp.Or(g.Name, g.DisplayName), buckets: g.Buckets})
	}
	return agyQuotaWindows(groups, decodeAgyCLIBucket, now), agyUsageCLIRead
}

func decodeAgyCLIBucket(raw json.RawMessage) (agyQuotaBucket, bool) {
	var b struct {
		ID                string   `json:"id"`
		BucketID          string   `json:"bucketId"`
		Window            any      `json:"window"`
		RemainingFraction *float64 `json:"remaining_fraction"`
		RemainingCamel    *float64 `json:"remainingFraction"`
		ResetTime         any      `json:"reset_time"`
		ResetCamel        any      `json:"resetTime"`
		ModelID           string   `json:"model_id"`
		ModelCamel        string   `json:"modelId"`
		Disabled          bool     `json:"disabled"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return agyQuotaBucket{}, false
	}
	return agyQuotaBucket{
		ID: cmp.Or(b.ID, b.BucketID), Window: b.Window, RemainingFraction: cmp.Or(b.RemainingFraction, b.RemainingCamel),
		ResetTime: cmp.Or(b.ResetTime, b.ResetCamel), ModelID: cmp.Or(b.ModelID, b.ModelCamel), Disabled: b.Disabled,
	}, true
}

// probeAgyWrapperUsageACP starts a private ACP worker, reads its quota and signed-in identity, then stops its process
// group. ok reports whether GetUserStatus answered with an account.
func probeAgyWrapperUsageACP(ctx context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
	var empty proto.UsageNodeAccount
	var none agyUserIdentity
	// The legacy companion lookup scans persona-agy-*; keep these per-launcher logs out of that lookup.
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, none, false
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, none, false
	}
	logPath := filepath.Join(dir, "native.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return empty, none, false
	}
	cmd := agyUsageCommand(ctx, launcher, logPath, dir)
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return empty, none, false
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return empty, none, false
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// Closing our pipe ends also unblocks reads if a descendant kept stdout open.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return empty, none, false
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()

	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	requests := json.NewEncoder(in)
	if !agyUsageACPCall(requests, lines, 1, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "persona", "version": "0.1.0"},
	}) || !agyUsageACPCall(requests, lines, 2, "session/list", map[string]any{}) {
		return empty, none, false
	}
	port := waitAgyUsagePort(ctx, logPath)
	if port == 0 {
		return empty, none, false
	}
	gemini := ""
	if launcher.profileEnv == nil {
		gemini = agyWrapperGeminiOf(ctx, cmd.Process.Pid)
	}
	client := agyNativeHTTPClient()
	quota, err := readAgyNativeJSON(ctx, client, port, "RetrieveUserQuotaSummary", `{"request":{"forceRefresh":false}}`, 1<<20)
	if err != nil {
		return empty, none, false
	}
	sampledAt := agyUsageNow().UTC()
	windows := parseAgyQuotaWindows(quota, sampledAt)
	if len(windows) == 0 {
		return empty, none, false
	}
	id, ok := queryAgyUserStatusPort(ctx, client, port)
	if ctx.Err() != nil {
		return empty, none, false
	}
	if launcher.profileEnv == nil {
		agyWrapperState.dirs.Learn(agyWrapperStateKey(launcher), gemini)
	}
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider: agyAgent, Name: cmp.Or(id.plan, "Antigravity"), Plan: id.plan, AccountLabel: id.name,
			SampledAt: sampledAt, Windows: windows,
		},
		AccountKey: id.accountKey,
	}, id, ok
}

// agyUsageCommand runs the launcher's ACP worker in dir.
func agyUsageCommand(ctx context.Context, launcher agyUsageLauncher, logPath, dir string) *exec.Cmd {
	return agyWrapperCommand(ctx, launcher, dir, []string{"acp", "--log-file", logPath}, "acp --log-file "+scriptPath(logPath))
}

// agyWrapperCommand runs the launcher with args in dir: directly when it is a script on PATH, else through the login
// shell with shellArgs, the same words quoted for it. Dir is set before the environment is read, so a changed
// environment still carries PWD=dir.
func agyWrapperCommand(ctx context.Context, launcher agyUsageLauncher, dir string, args []string, shellArgs string) *exec.Cmd {
	if launcher.profileEnv != nil {
		cmd := exec.CommandContext(ctx, launcher.path, args...)
		cmd.Dir = dir
		cmd.Env = agyProfileProcessEnv(cmd.Environ(), launcher.profileEnv)
		return cmd
	}
	var cmd *exec.Cmd
	if launcher.path != "" && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, launcher.path, args...)
	} else {
		command := shellQuote(launcher.name)
		if launcher.path != "" {
			command = scriptPath(launcher.path)
		}
		if runtime.GOOS == "windows" {
			name := launcher.name
			if launcher.path != "" {
				name = launcher.path
			}
			cmd = loginShell(ctx, "& "+powerShellQuote(name)+localShellArgs(args))
		} else {
			cmd = loginShell(ctx, command+" "+shellArgs)
		}
	}
	cmd.Dir = dir
	const configDir = "ANTIGRAVITY_CLI_CONFIG_DIR"
	dataDir := os.Getenv(configDir)
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
			cmd.Env = append(cmd.Environ(), configDir+"="+abs)
		}
	}
	if dataDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cmd
		}
		dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if env := cmd.Environ(); agyKeepsFileSignIn(env, dataDir) {
		cmd.Env = append(env, agyFileSignInEnv+"=1")
	}
	return cmd
}

// agyUsageACPCall waits for the matching ACP reply, skipping shell startup output and unrelated notifications.
func agyUsageACPCall(out *json.Encoder, lines *bufio.Scanner, id int, method string, params map[string]any) bool {
	if err := out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return false
	}
	for lines.Scan() {
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(lines.Bytes(), &reply) == nil && reply.ID == id && (reply.Result != nil || reply.Error != nil) {
			return reply.Result != nil && reply.Error == nil
		}
	}
	return false
}

// waitAgyUsagePort allows the native log to be flushed after session/list has replied.
func waitAgyUsagePort(ctx context.Context, path string) int {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if f, err := os.Open(path); err == nil {
			raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
			_ = f.Close()
			if err == nil {
				if port := agyNativeHTTPPort(raw); port != 0 {
					return port
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
	return 0
}

type agyQuotaList[T any] []T

func (l *agyQuotaList[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return errors.New("quota collection must be an array")
	}
	return json.Unmarshal(data, (*[]T)(l))
}

// parseAgyQuotaWindows reads the quota envelope from RetrieveUserQuotaSummary.
func parseAgyQuotaWindows(payload []byte, now time.Time) []proto.UsageWindow {
	var quota struct {
		Response *struct {
			Buckets agyQuotaList[json.RawMessage] `json:"buckets"`
			Groups  agyQuotaList[struct {
				DisplayName string                        `json:"displayName"`
				Buckets     agyQuotaList[json.RawMessage] `json:"buckets"`
			}] `json:"groups"`
		} `json:"response"`
	}
	if json.Unmarshal(payload, &quota) != nil || quota.Response == nil {
		return nil
	}
	groups := []agyQuotaGroup{{buckets: quota.Response.Buckets}}
	for _, g := range quota.Response.Groups {
		groups = append(groups, agyQuotaGroup{name: g.DisplayName, buckets: g.Buckets})
	}
	return agyQuotaWindows(groups, decodeAgyNativeBucket, now)
}

// agyQuotaBucket is one quota bucket as either source spells it.
type agyQuotaBucket struct {
	ID                string
	Window            any
	RemainingFraction *float64
	ResetTime         any
	ModelID           string
	Disabled          bool
}

// agyQuotaGroup is a named group of raw buckets; the top-level buckets are a group without a name.
type agyQuotaGroup struct {
	name    string
	buckets []json.RawMessage
}

func decodeAgyNativeBucket(raw json.RawMessage) (agyQuotaBucket, bool) {
	var b struct {
		ID                string   `json:"bucketId"`
		Window            any      `json:"window"`
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         any      `json:"resetTime"`
		ModelID           string   `json:"modelId"`
		Disabled          bool     `json:"disabled"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return agyQuotaBucket{}, false
	}
	return agyQuotaBucket(b), true
}

// agyQuotaWindows turns buckets into usage windows. An earlier group (the top-level buckets first) wins if a later one
// repeats the same model and window length. An unset or epoch-zero reset is an open window, while an elapsed reset
// drops it. A bucket without a remaining fraction, a disabled one, or one with no readable length is skipped.
func agyQuotaWindows(groups []agyQuotaGroup, decode func(json.RawMessage) (agyQuotaBucket, bool), now time.Time) []proto.UsageWindow {
	type windowKey struct {
		minutes int
		model   string
	}
	seen := map[windowKey]bool{}
	var windows []proto.UsageWindow
	for _, group := range groups {
		for _, raw := range group.buckets {
			bucket, ok := decode(raw)
			if !ok || bucket.RemainingFraction == nil || bucket.Disabled {
				continue
			}
			window, _ := bucket.Window.(string)
			minutes := quota.Minutes(window, bucket.ID)
			model := cleanAgyText(cmp.Or(bucket.ModelID, group.name), 256)
			key := windowKey{minutes, model}
			if minutes == 0 || seen[key] {
				continue
			}
			var resetsAt *time.Time
			if value, ok := bucket.ResetTime.(string); ok {
				if reset, err := time.Parse(time.RFC3339Nano, value); err == nil && reset.After(time.Unix(0, 0)) {
					if !reset.After(now) {
						continue
					}
					utc := reset.UTC()
					resetsAt = &utc
				}
			}
			seen[key] = true
			windows = append(windows, proto.UsageWindow{
				Label: proto.WindowLabel(minutes), WindowMinutes: minutes,
				UsedPercent: clampPercent((1 - *bucket.RemainingFraction) * 100), ResetsAt: resetsAt, Model: model,
			})
		}
	}
	return liveWindows(windows, now)
}

type agyUserIdentity struct {
	name       string
	plan       string
	accountKey string
}

var agyIdentityCache struct {
	mu      sync.Mutex
	at      time.Time
	checked bool
	value   agyUserIdentity
}

// enrichLegacyAgyUsage fills a legacy companion's missing account identity from its email or local user status.
// It returns true when local user status supplied the key or display name for a generic sample.
func enrichLegacyAgyUsage(a *proto.UsageAccount, accountKey *string, now time.Time) bool {
	if !isAgyUsageProvider(a.Provider) || *accountKey != "" {
		return false
	}
	if email := agyUsageEmail(agyUsageLabel(*a)); email != "" {
		*accountKey = agyAccountKey(email)
		return false
	}
	if agyUsageLabel(*a) != "" {
		return false
	}
	id, ok := cachedAgyUserStatus(now)
	if !ok {
		return false
	}
	if id.name != "" {
		a.Name = id.name
	}
	if a.Plan == "" && id.plan != "" {
		a.Plan = id.plan
	}
	*accountKey = id.accountKey
	return id.accountKey != "" || id.name != ""
}

func cachedAgyUserStatus(now time.Time) (agyUserIdentity, bool) {
	agyIdentityCache.mu.Lock()
	if agyIdentityCache.checked {
		age := now.Sub(agyIdentityCache.at)
		if age >= 0 && age < agyStatusCacheTTL {
			val := agyIdentityCache.value
			agyIdentityCache.mu.Unlock()
			return val, val.name != "" || val.accountKey != ""
		}
	}
	agyIdentityCache.mu.Unlock()

	val, ok := agyLocalUserStatus()
	agyIdentityCache.mu.Lock()
	agyIdentityCache.at = now
	agyIdentityCache.checked = true
	if ok {
		agyIdentityCache.value = val
	} else {
		agyIdentityCache.value = agyUserIdentity{}
	}
	agyIdentityCache.mu.Unlock()
	return val, ok
}

func probeLocalAgyUserStatus() (agyUserIdentity, bool) {
	logs, _ := filepath.Glob(filepath.Join(os.TempDir(), "persona-agy-*", "native.log"))
	if len(logs) == 0 {
		return agyUserIdentity{}, false
	}
	client := agyNativeHTTPClient()
	for i := len(logs) - 1; i >= 0; i-- {
		raw, err := os.ReadFile(logs[i])
		if err != nil {
			continue
		}
		port := agyNativeHTTPPort(raw)
		if port == 0 {
			continue
		}
		if id, ok := queryAgyUserStatusPort(context.Background(), client, port); ok {
			return id, true
		}
	}
	return agyUserIdentity{}, false
}

func agyNativeHTTPPort(log []byte) int {
	m := agyNativeHTTPPortRE.FindSubmatch(log)
	if m == nil {
		return 0
	}
	port, err := strconv.Atoi(string(m[1]))
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func agyNativeHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func queryAgyUserStatusPort(ctx context.Context, client *http.Client, port int) (agyUserIdentity, bool) {
	ctx, cancel := context.WithTimeout(ctx, agyStatusTimeout)
	defer cancel()
	payload, err := readAgyNativeJSON(ctx, client, port, "GetUserStatus", `{"metadata":{}}`, 64<<10)
	if err != nil {
		return agyUserIdentity{}, false
	}
	return parseAgyUserStatusJSON(payload)
}

func readAgyNativeJSON(ctx context.Context, client *http.Client, port int, method, body string, limit int64) ([]byte, error) {
	url := "http://127.0.0.1:" + strconv.Itoa(port) + agyNativeService + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Antigravity native request failed")
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, errors.New("Antigravity native response exceeds size limit")
	}
	return payload, nil
}

func parseAgyUserStatusJSON(payload []byte) (agyUserIdentity, bool) {
	var env struct {
		UserStatus *struct {
			Email      string `json:"email"`
			Name       string `json:"name"`
			PlanStatus struct {
				PlanInfo struct {
					PlanName string `json:"planName"`
				} `json:"planInfo"`
			} `json:"planStatus"`
			UserTier struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"userTier"`
		} `json:"userStatus"`
		PlanInfo struct {
			PlanName string `json:"planName"`
		} `json:"planInfo"`
	}
	if json.Unmarshal(payload, &env) != nil || env.UserStatus == nil {
		return agyUserIdentity{}, false
	}
	us := env.UserStatus
	rawEmail := cleanAgyText(us.Email, 0)
	name := cleanAgyText(us.Email, 128)
	if name == "" {
		name = cleanAgyText(us.Name, 128)
	}
	plan := cleanAgyText(us.UserTier.Name, 128)
	if plan == "" {
		plan = cleanAgyText(us.PlanStatus.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanAgyText(env.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanAgyText(us.UserTier.ID, 128)
	}
	accountKey := agyAccountKey(rawEmail)
	if name == "" && accountKey == "" {
		return agyUserIdentity{}, false
	}
	return agyUserIdentity{name: name, plan: plan, accountKey: accountKey}, true
}

func agyAccountKey(cleanEmail string) string {
	if cleanEmail == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("agy:" + strings.ToLower(cleanEmail)))
	return hex.EncodeToString(sum[:])
}

func cleanAgyText(s string, maxBytes int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if maxBytes <= 0 || len(cleaned) <= maxBytes {
		return cleaned
	}
	n := 0
	for i := range cleaned {
		_, w := utf8.DecodeRuneInString(cleaned[i:])
		if i+w > maxBytes {
			break
		}
		n = i + w
	}
	return strings.TrimSpace(cleaned[:n])
}

// Older companions used the account label as the title. Keep that metadata without changing identity keys.
func normalizeAgyUsageTitle(a *proto.UsageAccount) {
	if a.ReadingSource == proto.UsageReadingLocalFile || !isAgyUsageProvider(a.Provider) {
		return
	}
	a.AccountLabel = cleanAgyText(agyUsageLabel(*a), 128)
	a.Name = cmp.Or(a.Plan, "Antigravity")
}

func agyUsageLabel(a proto.UsageAccount) string {
	if a.AccountLabel != "" {
		return a.AccountLabel
	}
	if a.Name == a.Plan || strings.EqualFold(strings.TrimSpace(a.Name), "Antigravity") {
		return ""
	}
	return a.Name
}
