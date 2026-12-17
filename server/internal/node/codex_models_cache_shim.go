package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex model-cache/config persistence and reconciliation core lives in
// agentexec/codex/codexmodel (node-free). This file keeps the historical
// codexCachedModel shape as an embedding wrapper (launcher_models.go decodes TRAE
// catalogs through it and calls the lowercase helpers), the node refusal payload
// for invalid config, and the Node/process launcher/CLI probes (#33387).

type codexCachedModel struct {
	codexmodel.CachedModel
}

func (m codexCachedModel) modelID() string { return m.CachedModel.ModelID() }

func (m codexCachedModel) visible() bool { return m.CachedModel.Visible() }

func (m codexCachedModel) efforts() (levels []string, def string, tiers []proto.ServiceTier) {
	return m.CachedModel.Efforts()
}

func codexCachedModelsFromLeaf(in []codexmodel.CachedModel) []codexCachedModel {
	out := make([]codexCachedModel, len(in))
	for i, m := range in {
		out[i] = codexCachedModel{CachedModel: m}
	}
	return out
}

func readCodexCacheEntries(home string) ([]codexCachedModel, bool) {
	entries, ok := codexmodel.ReadCacheEntries(home)
	return codexCachedModelsFromLeaf(entries), ok
}

// readCodexConfigDefault reads top-level `model` and `model_reasoning_effort` from <home>/config.toml without touching it.
func readCodexConfigDefault(home string) (model, effort string) {
	return codexmodel.ReadConfigDefault(home)
}

// readCodexConfigTopLevel reads top-level `model`, `model_reasoning_effort`, and `model_catalog_json` from <home>/config.toml without touching it.
func readCodexConfigTopLevel(home string) (model, effort, catalog string) {
	return codexmodel.ReadConfigTopLevel(home)
}

// readCodexConfigRawModel reads the raw top-level `model` from <home>/config.toml, even when it fails ValidModelID.
func readCodexConfigRawModel(home string) string {
	return codexmodel.ReadConfigRawModel(home)
}

func readCodexConfigTopLevelAll(home string) (model, rawModel, effort, catalog string) {
	return codexmodel.ReadConfigTopLevelAll(home)
}

func hyphenateSlugKey(s string) string { return codexmodel.HyphenateSlugKey(s) }

func matchCachedModelSlug(entries []codexCachedModel, query string, visibleOnly bool) string {
	leaf := make([]codexmodel.CachedModel, len(entries))
	for i, m := range entries {
		leaf[i] = m.CachedModel
	}
	return codexmodel.MatchSlug(leaf, query, visibleOnly)
}

// suggestCodexModelSlug suggests a valid model ID when raw appears to be a display name or contains outer spaces.
func suggestCodexModelSlug(home, raw string) string {
	return codexmodel.SuggestSlug(home, raw)
}

func codexInvalidModelDetail(home, raw string) (detail, sug string) {
	return codexmodel.InvalidDetail(home, raw)
}

// applyCodexConfigDefaults overlays top-level model and model_reasoning_effort from <home>/config.toml onto models
// without mutating the input slice.
func applyCodexConfigDefaults(home string, models []proto.AgentModel) []proto.AgentModel {
	return codexmodel.ApplyConfigDefaults(home, models)
}

func codexLocalDefault(home string, models []proto.AgentModel) *proto.LocalCLIDefault {
	return codexmodel.LocalDefault(home, models)
}

// validateCodexConfigModel fails fast when <home>/config.toml sets a non-empty `model` that is not a valid slug.
func validateCodexConfigModel(home string) error {
	raw := readCodexConfigRawModel(home)
	if raw == "" || proto.ValidModelID(raw) {
		return nil
	}
	data := map[string]any{"model": raw}
	sug := suggestCodexModelSlug(home, raw)
	var msg string
	if sug != "" {
		data["suggestion"] = sug
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q (use slug %q instead). Fix it in Settings › Codex Settings or pick an explicit model.", raw, sug)
	} else {
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q. Fix it in Settings › Codex Settings or pick an explicit model.", raw)
	}
	return refusal(proto.CodeCodexInvalidConfigModel, msg, data)
}

// readCodexHomeModels reads visible models from <home>/models_cache.json and <home>/config.toml as a local fallback when
// `codex app-server` model/list is unavailable or empty. Full provider-prefixed slugs (e.g. acme/gpt-5-codex) are kept.
func readCodexHomeModels(home string) []proto.AgentModel {
	return codexmodel.ReadHomeModels(home)
}

// readCodexHomeModelEfforts reads effort metadata (including hidden models) from <home>/models_cache.json.
func readCodexHomeModelEfforts(home string) (map[string]codexModelEfforts, bool) {
	leaf, ok := codexmodel.ReadHomeModelEfforts(home)
	if !ok {
		return nil, false
	}
	out := make(map[string]codexModelEfforts, len(leaf))
	for k, v := range leaf {
		out[k] = codexModelEfforts{levels: v.Levels, def: v.Def, tiers: v.Tiers}
	}
	return out, len(out) > 0
}

// reconcileCodexEffort picks a valid effort on meta when a model switch leaves the previous effort incompatible.
// The decision lives in agentexec/codex; this adapts the connection's unexported model record.
func reconcileCodexEffort(meta codexModelEfforts) string {
	return codex.ReconcileEffort(codex.NewModelEfforts(meta.levels, meta.def, meta.tiers))
}

func (n *Node) codexAppLauncherModels(ctx context.Context, refresh bool) (proto.LauncherModels, error) {
	home := n.codexHome()
	_, model, effort, stamp := codexCatalogConfig(nil, []string{"CODEX_HOME=" + home}, n.home)
	key := n.home + "\x00" + codexAppLauncher + "\x00codex\x00" + home + "\x00" + stamp
	res, err := readLauncherModelsCache(key, refresh, nil, func() (proto.LauncherModels, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), launcherModelsTimeout)
		defer cancel()
		var models []proto.AgentModel
		if cli, err := codexAppCLI(); err == nil && cli != "" {
			models, _ = queryCodexCLIModels(ctx, cli, home)
		}
		if len(models) == 0 {
			models = readCodexHomeModels(home)
		}
		if models == nil {
			models = []proto.AgentModel{}
		}
		return proto.LauncherModels{Agent: "codex", Models: configuredCodexModelDefault(model, effort, models)}, nil
	})
	if err != nil {
		return proto.LauncherModels{}, err
	}
	if home != "" {
		if model != "" {
			res.Models = configuredCodexModelDefault(model, effort, res.Models)
		} else {
			res.Models = applyCodexConfigDefaults(home, res.Models)
		}
		res.LocalDefault = codexLocalDefault(home, res.Models)
	}
	if !codexDesktopBusAvailable(home) {
		res.Locked = codexAppModelLocked
	}
	return res, nil
}

func queryCodexCLIModels(ctx context.Context, cli, home string) ([]proto.AgentModel, error) {
	cmd := exec.CommandContext(ctx, cli, "app-server")
	cmd.Dir = os.TempDir()
	if home != "" {
		cmd.Env = append(desktopSeedEnv(os.Environ()), "CODEX_HOME="+home)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = in.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	return codexModelList(in, out)
}
