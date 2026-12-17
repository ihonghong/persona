package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexCachedModel struct {
	Slug              string              `json:"slug"`
	Model             string              `json:"model"`
	ID                string              `json:"id"`
	DisplayName       string              `json:"display_name"`
	DisplayNameCamel  string              `json:"displayName"`
	Description       string              `json:"description"`
	Visibility        string              `json:"visibility"`
	Hidden            bool                `json:"hidden"`
	DefaultLevel      string              `json:"default_reasoning_level"`
	DefaultLevelCamel string              `json:"defaultReasoningEffort"`
	ServiceTiers      []proto.ServiceTier `json:"service_tiers"`
	ServiceTiersCamel []proto.ServiceTier `json:"serviceTiers"`
	Levels            []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
	LevelsCamel []struct {
		Effort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

func (m codexCachedModel) modelID() string {
	return strings.TrimSpace(cmp.Or(m.Slug, m.Model, m.ID))
}

func (m codexCachedModel) visible() bool {
	if m.Hidden {
		return false
	}
	return m.Visibility == "" || m.Visibility == "list"
}

func (m codexCachedModel) efforts() (levels []string, def string, tiers []proto.ServiceTier) {
	levels = []string{}
	for _, x := range m.Levels {
		if e := strings.TrimSpace(x.Effort); e != "" && !slices.Contains(levels, e) {
			levels = append(levels, e)
		}
	}
	for _, x := range m.LevelsCamel {
		if e := strings.TrimSpace(x.Effort); e != "" && !slices.Contains(levels, e) {
			levels = append(levels, e)
		}
	}
	def = strings.TrimSpace(cmp.Or(m.DefaultLevel, m.DefaultLevelCamel))
	if len(levels) == 0 && def == "none" {
		def = ""
	}
	tiers = m.ServiceTiers
	if len(tiers) == 0 {
		tiers = m.ServiceTiersCamel
	}
	return levels, def, tiers
}

func readCodexCacheEntries(home string) ([]codexCachedModel, bool) {
	if home == "" {
		return nil, false
	}
	candidates := make([]string, 0, 2)
	if _, _, catalog := readCodexConfigTopLevel(home); catalog != "" {
		if !filepath.IsAbs(catalog) {
			catalog = filepath.Join(home, catalog)
		}
		candidates = append(candidates, catalog)
	}
	candidates = append(candidates, filepath.Join(home, "models_cache.json"))
	for _, path := range candidates {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc struct {
			Models []codexCachedModel `json:"models"`
		}
		if json.Unmarshal(b, &doc) != nil {
			continue
		}
		return doc.Models, true
	}
	return nil, false
}

// readCodexConfigDefault reads top-level `model` and `model_reasoning_effort` from <home>/config.toml without touching it.
func readCodexConfigDefault(home string) (model, effort string) {
	model, effort, _ = readCodexConfigTopLevel(home)
	return model, effort
}

// readCodexConfigTopLevel reads top-level `model`, `model_reasoning_effort`, and `model_catalog_json` from <home>/config.toml without touching it.
func readCodexConfigTopLevel(home string) (model, effort, catalog string) {
	model, _, effort, catalog = readCodexConfigTopLevelAll(home)
	return model, effort, catalog
}

// readCodexConfigRawModel reads the raw top-level `model` from <home>/config.toml, even when it fails ValidModelID.
func readCodexConfigRawModel(home string) string {
	_, rawModel, _, _ := readCodexConfigTopLevelAll(home)
	return rawModel
}

func readCodexConfigTopLevelAll(home string) (model, rawModel, effort, catalog string) {
	if home == "" {
		return "", "", "", ""
	}
	f, err := os.Open(filepath.Join(home, "config.toml"))
	if err != nil {
		return "", "", "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break // only top-level keys before the first table header
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if idx := strings.IndexByte(v, '#'); idx >= 0 {
			// Strip trailing comment outside quotes when simple.
			if strings.Count(v[:idx], `"`)%2 == 0 && strings.Count(v[:idx], `'`)%2 == 0 {
				v = v[:idx]
			}
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		switch k {
		case "model":
			rawModel = v
			if proto.ValidModelID(v) {
				model = v
			} else {
				model = ""
			}
		case "model_reasoning_effort":
			effort = v
		case "model_catalog_json":
			catalog = v
		}
	}
	return model, rawModel, effort, catalog
}

func hyphenateSlugKey(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), "-")
}

func matchCachedModelSlug(entries []codexCachedModel, query string, visibleOnly bool) string {
	for _, m := range entries {
		if visibleOnly && !m.visible() {
			continue
		}
		id := m.modelID()
		if id == "" || !proto.ValidModelID(id) {
			continue
		}
		if strings.EqualFold(query, id) ||
			strings.EqualFold(query, strings.TrimSpace(m.DisplayName)) ||
			strings.EqualFold(query, strings.TrimSpace(m.DisplayNameCamel)) {
			return id
		}
	}
	key := hyphenateSlugKey(query)
	if key == "" {
		return ""
	}
	for _, m := range entries {
		if visibleOnly && !m.visible() {
			continue
		}
		id := m.modelID()
		if id == "" || !proto.ValidModelID(id) {
			continue
		}
		if key == strings.ToLower(id) ||
			key == hyphenateSlugKey(m.DisplayName) ||
			key == hyphenateSlugKey(m.DisplayNameCamel) {
			return id
		}
	}
	return ""
}

// suggestCodexModelSlug suggests a valid model ID when raw appears to be a display name or contains outer spaces.
func suggestCodexModelSlug(home, raw string) string {
	if raw == "" || proto.ValidModelID(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if home != "" {
		if entries, ok := readCodexCacheEntries(home); ok {
			if hit := matchCachedModelSlug(entries, trimmed, true); hit != "" {
				return hit
			}
			if hit := matchCachedModelSlug(entries, trimmed, false); hit != "" {
				return hit
			}
		}
	}
	if proto.ValidModelID(trimmed) {
		return trimmed
	}
	cand := hyphenateSlugKey(trimmed)
	if cand != "" && cand != trimmed && proto.ValidModelID(cand) {
		return cand
	}
	return ""
}

func codexInvalidModelDetail(home, raw string) (detail, sug string) {
	sug = suggestCodexModelSlug(home, raw)
	if sug != "" {
		return fmt.Sprintf("Saved model %q in config.toml is invalid and cannot be sent by Codex. Use %q instead, or clear it.", raw, sug), sug
	}
	return fmt.Sprintf("Saved model %q in config.toml is invalid and cannot be sent by Codex. Choose a valid model ID or clear it.", raw), ""
}

// applyCodexConfigDefaults overlays top-level model and model_reasoning_effort from <home>/config.toml onto models
// without mutating the input slice.
func applyCodexConfigDefaults(home string, models []proto.AgentModel) []proto.AgentModel {
	if home == "" || len(models) == 0 {
		return models
	}
	cfgModel, cfgEffort := readCodexConfigDefault(home)
	if cfgModel == "" && cfgEffort == "" {
		return models
	}
	out := slices.Clone(models)
	defIdx := -1
	if cfgModel != "" {
		for i := range out {
			if out[i].ID == cfgModel {
				defIdx = i
				break
			}
		}
		if defIdx >= 0 {
			for i := range out {
				out[i].Default = i == defIdx
			}
		}
	}
	if defIdx < 0 {
		for i := range out {
			if out[i].Default {
				defIdx = i
				break
			}
		}
	}
	if defIdx >= 0 && cfgEffort != "" {
		if len(out[defIdx].Efforts) == 0 || slices.Contains(out[defIdx].Efforts, cfgEffort) {
			out[defIdx].DefaultEffort = cfgEffort
		}
	}
	return out
}

func codexLocalDefault(home string, models []proto.AgentModel) *proto.LocalCLIDefault {
	if home == "" {
		return nil
	}
	cfgModel, rawModel, cfgEffort, _ := readCodexConfigTopLevelAll(home)
	rows := models
	if len(rows) == 0 {
		rows = readCodexHomeModels(home)
	} else {
		rows = applyCodexConfigDefaults(home, rows)
	}
	var defRow *proto.AgentModel
	if cfgModel != "" {
		for i := range rows {
			if rows[i].ID == cfgModel {
				defRow = &rows[i]
				break
			}
		}
	}
	if defRow == nil {
		for i := range rows {
			if rows[i].Default {
				defRow = &rows[i]
				break
			}
		}
	}
	modelID := cfgModel
	if modelID == "" && defRow != nil {
		modelID = defRow.ID
	}
	modelName := ""
	if defRow != nil && defRow.Name != "" && defRow.Name != modelID {
		modelName = defRow.Name
	}
	effort := cfgEffort
	if defRow != nil {
		if defRow.DefaultEffort != "" {
			effort = defRow.DefaultEffort
		} else if effort != "" && len(defRow.Efforts) > 0 && !slices.Contains(defRow.Efforts, effort) {
			effort = ""
		}
	}
	out := &proto.LocalCLIDefault{
		Model:          modelID,
		ModelName:      modelName,
		Effort:         effort,
		OriginFile:     "~/.codex/config.toml",
		SettingsTarget: "codex",
	}
	if rawModel != "" && cfgModel == "" {
		out.IgnoredModel = rawModel
		out.Warning, out.SuggestedModel = codexInvalidModelDetail(home, rawModel)
	}
	return out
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
	entries, hasCache := readCodexCacheEntries(home)
	cfgModel, cfgEffort := readCodexConfigDefault(home)
	if !hasCache && cfgModel == "" {
		return []proto.AgentModel{}
	}
	out := make([]proto.AgentModel, 0, len(entries))
	seen := map[string]bool{}
	hasDefault := false
	for _, m := range entries {
		id := m.modelID()
		if !m.visible() || id == "" || !proto.ValidModelID(id) || seen[id] {
			continue
		}
		seen[id] = true
		levels, def, tiers := m.efforts()
		isDef := cfgModel != "" && id == cfgModel
		if isDef {
			hasDefault = true
		}
		name := strings.TrimSpace(cmp.Or(m.DisplayName, m.DisplayNameCamel, id))
		out = append(out, proto.AgentModel{
			ID:            id,
			Name:          name,
			Description:   strings.TrimSpace(m.Description),
			Default:       isDef,
			Efforts:       levels,
			DefaultEffort: def,
			ServiceTiers:  tiers,
		})
	}
	if cfgModel != "" && !seen[cfgModel] {
		def := cfgEffort
		if def == "" {
			def = "medium"
		}
		out = slices.Insert(out, 0, proto.AgentModel{
			ID:            cfgModel,
			Name:          cfgModel,
			Default:       true,
			Efforts:       slices.Clone(codexEffortLevels),
			DefaultEffort: def,
		})
		hasDefault = true
	}
	if !hasDefault && len(out) > 0 {
		out[0].Default = true
	}
	return applyCodexConfigDefaults(home, out)
}

// readCodexHomeModelEfforts reads effort metadata (including hidden models) from <home>/models_cache.json.
func readCodexHomeModelEfforts(home string) (map[string]codexModelEfforts, bool) {
	entries, ok := readCodexCacheEntries(home)
	if !ok || len(entries) == 0 {
		return nil, false
	}
	models := make(map[string]codexModelEfforts, len(entries))
	for _, m := range entries {
		levels, def, tiers := m.efforts()
		for _, k := range []string{strings.TrimSpace(m.Slug), strings.TrimSpace(m.Model), strings.TrimSpace(m.ID)} {
			if k != "" {
				models[k] = codexModelEfforts{levels: levels, def: def, tiers: tiers}
			}
		}
	}
	return models, len(models) > 0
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
