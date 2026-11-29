package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// promptCaching1hEnv makes Claude Code mark its cache breakpoints {"type":"ephemeral","ttl":"1h"}.
const promptCaching1hEnv = "ENABLE_PROMPT_CACHING_1H"

// cacheProxyLoopbackNoProxy exempts the local cache-warm reverse proxy from HTTP(S)/ALL_PROXY.
const cacheProxyLoopbackNoProxy = "127.0.0.1,localhost"

var proxyEnvKeys = []string{
	"HTTP_PROXY", "http_proxy",
	"HTTPS_PROXY", "https_proxy",
	"ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy",
}

type assistantCacheEntry struct {
	proxy     *cachewarm.Proxy
	launcher  string
	execution modelExecution
	stamp     string
	checking  bool
}
type assistantCachePool struct {
	mu      sync.Mutex
	entries map[string]*assistantCacheEntry
}

func (n *Node) cacheWarmPool() *assistantCachePool {
	if k := n.keeper; k != nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.cacheWarm == nil {
			k.cacheWarm = &assistantCachePool{entries: map[string]*assistantCacheEntry{}}
		}
		return k.cacheWarm
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cacheWarm == nil {
		n.cacheWarm = &assistantCachePool{entries: map[string]*assistantCacheEntry{}}
	}
	return n.cacheWarm
}
func (b *assistantCachePool) put(id string, p *cachewarm.Proxy, launcher string, e modelExecution, stamp string) {
	b.mu.Lock()
	old := b.entries[id]
	b.entries[id] = &assistantCacheEntry{proxy: p, launcher: launcher, execution: e, stamp: stamp}
	b.mu.Unlock()
	if old != nil {
		old.proxy.Close()
	}
}
func (b *assistantCachePool) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, e := range b.entries {
		e.proxy.Close()
		delete(b.entries, id)
	}
}
func (n *Node) forgetCacheWarm(id string) {
	if id == "" {
		return
	}
	b := n.cacheWarmPool()
	b.mu.Lock()
	e := b.entries[id]
	b.mu.Unlock()
	if e != nil {
		e.proxy.Forget()
	}
}
func (n *Node) inputCacheWarm(id string) {
	if id == "" {
		return
	}
	b := n.cacheWarmPool()
	b.mu.Lock()
	e := b.entries[id]
	b.mu.Unlock()
	if e != nil {
		e.proxy.Input()
	}
}

func (n *Node) startCacheWarm(id, launcher string, c assistantCompaction, e modelExecution, excluded bool) *cachewarm.Proxy {
	p, _, _ := n.startCacheWarmWith(id, launcher, "", "", "", c, e, excluded)
	return p
}

func (n *Node) startCacheWarmWith(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*cachewarm.Proxy, string, string) {
	if excluded || e.Strict || e.CacheKeepalive == nil || !e.CacheKeepalive.Enabled || !e.CacheKeepalive.Valid() || proto.IsExternalLauncher(launcher) || !c.endpointKnown {
		return nil, "", ""
	}
	// A disconnected managed runtime can fall back to an unknown shell probe in
	// assistantAgent. Its catalog identity still rules it out for Claude replay.
	if managed, ok := n.managedCatalog(launcher); ok && managed.AgentType() != "claude" {
		return nil, "", ""
	}
	agent, err := n.assistantAgent(context.Background(), launcher)
	if err != nil || agent != "claude" {
		return nil, "", ""
	}
	upstream := c.endpoint
	if upstream == "" {
		upstream = "https://api.anthropic.com"
	}
	proxyEnv := n.claudeEffectiveProxyEnv(launcher, cwd, settings, configPath, c)
	p, err := cachewarm.NewWithProxy(id, upstream, cacheWarmProxyFunc(proxyEnv), n.logger.Printf)
	if err != nil {
		return nil, "", ""
	}
	upper, lower := addNoProxy(cacheProxyLoopbackNoProxy, func(k string) string { return proxyEnv[k] })
	return p, upper, lower
}

// claudeEffectiveProxyEnv resolves the effective proxy environment (both spellings of
// HTTP_PROXY, HTTPS_PROXY, ALL_PROXY and NO_PROXY) for a Claude assistant start,
// mirroring Claude Code's precedence (administrator policy > Persona settings >
// launcher/project/user settings > effective process environment) and managed-launcher
// dead-proxy stripping.
func (n *Node) claudeEffectiveProxyEnv(launcher, cwd, settings, configPath string, c assistantCompaction) map[string]string {
	profileDir := cmp.Or(configPath, c.profile)
	if l, managed := n.managedLauncher(launcher); managed {
		if profileDir == "" {
			if d := providerEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"]; d != "" {
				profileDir = proto.ExpandHome(d, n.home)
			} else {
				profileDir = n.defaultClaudeDir()
			}
		}
		own := managedEnv(l)
		clear := envClearFor(l)
		if mergesNoProxy(l) {
			userNP := n.userNoProxy(l, profileDir)
			own = withInheritedNoProxy(own, func(k string) string { return cmp.Or(userNP[k], os.Getenv(k)) })
		}
		procList := append(withoutEnv(os.Environ(), clear), own...)
		procList = withoutDeadProxies(procList, own, c.endpoint, nil)
		base := envListToMap(procList)

		var layers []map[string]string
		for _, f := range claudeManagedEnvLayers() {
			layers = append(layers, readSettingsEnvMap(f, cwd, n.home))
		}
		if settings != "" {
			layers = append(layers, readSettingsEnvMap(settings, cwd, n.home))
		} else {
			layers = append(layers, n.managedSettingsProxyLayer(l, profileDir, c.endpoint))
		}
		layers = append(layers, readSettingsEnvMap(c.ownSettings, cwd, n.home))
		if cwd != "" {
			layers = append(layers,
				readSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.local.json"), cwd, n.home),
				readSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.json"), cwd, n.home),
			)
		}
		if profileDir != "" {
			layers = append(layers, readSettingsEnvMap(filepath.Join(profileDir, "settings.json"), cwd, n.home))
		}
		return resolveProxyEnvFromLayers(layers, base)
	}

	if profileDir == "" {
		profileDir = filepath.Join(n.home, ".claude")
	}
	var probe Probe
	if c.probe != nil {
		probe = *c.probe
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		p, err := n.keptProbe(ctx, launcher)
		cancel()
		if err == nil {
			probe = p
		}
	}
	layers, shell := claudeEnvLayers(probe, c.ownSettings, profileDir, cwd, n.home)
	if cwd == "" {
		// claudeEnvLayers joins relative .claude/settings*.json when cwd is empty;
		// rebuild layers without project settings in that case.
		layers = nil
		for _, f := range claudeManagedEnvLayers() {
			layers = append(layers, readSettingsEnvMap(f, "", n.home))
		}
		layers = append(layers,
			readSettingsEnvMap(c.ownSettings, "", n.home),
			readSettingsEnvMap(filepath.Join(profileDir, "settings.json"), "", n.home),
			probe.Env,
		)
	}
	if settings != "" {
		adminCount := len(claudeManagedEnvLayers())
		ours := readSettingsEnvMap(settings, cwd, n.home)
		layers = append(append(append([]map[string]string{}, layers[:adminCount]...), ours), layers[adminCount:]...)
	}
	return resolveProxyEnvFromLayers(layers, shell)
}

func (n *Node) managedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	env := managedSettingsEnv(l)
	if ours := env["NO_PROXY"]; mergesNoProxy(l) && ours != "" {
		user := n.userNoProxy(l, profileDir)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if theirs := user[k]; theirs != "" {
				env[k] = mergeNoProxy(ours, theirs)
			} else {
				delete(env, k)
			}
		}
	}
	anyEnv := make(map[string]any, len(env))
	for k, v := range env {
		anyEnv[k] = v
	}
	for _, k := range n.deadSettingsProxies(anyEnv, cmp.Or(endpoint, l.BaseURL), profileDir) {
		env[k] = ""
	}
	return env
}

func readSettingsEnvMap(arg, cwd, home string) map[string]string {
	if arg == "" {
		return nil
	}
	s, err := readLauncherSettings(arg, cwd, home)
	if err != nil {
		return nil
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if str, ok := settingsEnvString(v); ok {
			out[k] = str
		}
	}
	return out
}

func envListToMap(list []string) map[string]string {
	out := make(map[string]string, len(list))
	for _, kv := range list {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

func resolveProxyEnvFromLayers(layers []map[string]string, base map[string]string) map[string]string {
	out := make(map[string]string, len(proxyEnvKeys))
	for _, k := range proxyEnvKeys {
		set := false
		for _, layer := range layers {
			if layer == nil {
				continue
			}
			if v, ok := layer[k]; ok {
				out[k] = v
				set = true
				break
			}
		}
		if !set {
			if v, ok := base[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// cacheWarmProxyFunc builds an http.Transport Proxy function from the resolved
// launcher proxy environment, reading lower-case spellings first (as Claude Code's
// runtime does) and honoring ALL_PROXY as fallback when scheme-specific proxies do
// not apply.
func cacheWarmProxyFunc(env map[string]string) func(*http.Request) (*url.URL, error) {
	httpProxy := strings.TrimSpace(cmp.Or(env["http_proxy"], env["HTTP_PROXY"]))
	httpsProxy := strings.TrimSpace(cmp.Or(env["https_proxy"], env["HTTPS_PROXY"]))
	allProxy := strings.TrimSpace(cmp.Or(env["all_proxy"], env["ALL_PROXY"]))
	noProxy := strings.TrimSpace(cmp.Or(env["no_proxy"], env["NO_PROXY"]))
	cfg := &httpproxy.Config{
		HTTPProxy:  httpProxy,
		HTTPSProxy: httpsProxy,
		NoProxy:    noProxy,
	}
	base := cfg.ProxyFunc()
	var allBase func(*url.URL) (*url.URL, error)
	if allProxy != "" {
		allCfg := &httpproxy.Config{
			HTTPProxy:  allProxy,
			HTTPSProxy: allProxy,
			NoProxy:    noProxy,
		}
		allBase = allCfg.ProxyFunc()
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		p, err := base(req.URL)
		if err != nil || p != nil {
			return p, err
		}
		if allBase != nil {
			return allBase(req.URL)
		}
		return nil, nil
	}
}

func isLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// applyCacheProxyNoProxy keeps loopback addresses out of HTTP_PROXY/ALL_PROXY
// when `personad launch` starts a managed Claude assistant whose generated
// settings point ANTHROPIC_BASE_URL at the local cache-warm proxy. It also
// preserves shell-only NO_PROXY entries for launchers that follow the shell's
// proxy instead of pinning their own bypass list.
func applyCacheProxyNoProxy(argv, env, clear []string, noProxyMerge map[string]string, nodeDir string, lookup func(string) string) ([]string, []string, error) {
	path, index := settingsArgIndex(argv)
	if path == "" || filepath.Dir(path) != filepath.Join(nodeDir, "launcher-settings") {
		return argv, env, nil
	}
	settings, err := readLauncherSettings(path, "", "")
	if err != nil {
		return argv, env, nil
	}
	settingsEnv, _ := settings["env"].(map[string]any)
	base, _ := settingsEnv["ANTHROPIC_BASE_URL"].(string)
	if !isLoopbackBaseURL(base) {
		return argv, env, nil
	}
	upper, lower := addNoProxy(cacheProxyLoopbackNoProxy, func(k string) string { return envValue(env, k) })
	env = identity.Environment(env, "NO_PROXY="+upper, "no_proxy="+lower)

	inheritsShellNoProxy := noProxyMerge != nil || !slices.Contains(clear, "NO_PROXY")
	if !inheritsShellNoProxy || lookup == nil {
		return argv, env, nil
	}
	changed := false
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if noProxyMerge != nil && noProxyMerge[key] != "" {
			continue
		}
		shellVal := lookup(key)
		if shellVal == "" {
			other := "no_proxy"
			if key == "no_proxy" {
				other = "NO_PROXY"
			}
			if noProxyMerge == nil || noProxyMerge[other] == "" {
				shellVal = lookup(other)
			}
		}
		if shellVal == "" {
			continue
		}
		cur, _ := settingsEnv[key].(string)
		// When the launcher sets no bypass list of its own (noProxyMerge == nil),
		// only add shell entries if no higher settings layer already provided one.
		if noProxyMerge == nil && cur != "" && cur != cacheProxyLoopbackNoProxy {
			continue
		}
		if next := mergeNoProxy(cur, shellVal); next != cur {
			settingsEnv[key] = next
			changed = true
		}
	}
	if !changed {
		return argv, env, nil
	}
	settings["env"] = settingsEnv
	out, err := json.Marshal(settings)
	if err != nil {
		return nil, nil, errors.New("cannot encode Claude settings for cache proxy no_proxy")
	}
	path, err = writeModelSettings(nodeDir, "cache-noproxy", out)
	if err != nil {
		return nil, nil, err
	}
	argv = slices.Clone(argv)
	if strings.HasPrefix(argv[index], "--settings=") {
		path = "--settings=" + path
	}
	argv[index] = path
	return argv, env, nil
}

// Refresh checks are bounded, once per entry at a time. The reaper itself never
// waits on a model service. A missing role/policy or changed execution discards it.
func (n *Node) sweepCacheWarm(ctx context.Context, now time.Time) {
	b := n.cacheWarmPool()
	b.mu.Lock()
	for id, e := range b.entries {
		if e.checking {
			continue
		}
		e.checking = true
		go func(id string, e *assistantCacheEntry) {
			defer func() {
				b.mu.Lock()
				e.checking = false
				if b.entries[id] == e && e.proxy.Discarded() {
					delete(b.entries, id)
					e.proxy.Close()
				}
				b.mu.Unlock()
			}()
			check, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			launcher, current, known := n.assistantModelDecision(check, id)
			if n.executionFingerprint(e.launcher, modelExecution{}) != e.stamp || !known || launcher != e.launcher || current.Model != e.execution.Model || current.Effort != e.execution.Effort || current.Fingerprint != e.execution.Fingerprint || current.IsMain != e.execution.IsMain || current.Interactive != e.execution.Interactive || current.SupervisionInstructions != e.execution.SupervisionInstructions || assistantOriginToolPolicy(current.Origin) != assistantOriginToolPolicy(e.execution.Origin) {
				e.proxy.Forget()
				return
			}
			n.mu.Lock()
			p := n.procs[id]
			n.mu.Unlock()
			idle := true
			if p != nil {
				p.mu.Lock()
				idle = !p.busy && !p.compacting
				p.mu.Unlock()
			}
			e.proxy.Tick(ctx, now, current.CacheKeepalive, idle)
		}(id, e)
	}
	b.mu.Unlock()
}
