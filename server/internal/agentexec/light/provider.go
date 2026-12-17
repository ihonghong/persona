package light

// Pi and Persona's model providers (#8194, docs/integrations/pi.md "Persona's model providers"): pi's Persona
// extension asks the node for the Persona-managed providers in this computer's scope that speak a protocol pi has.
// This file holds the pure catalog-to-pi mapping; the node owns secret pulls and the manager default lookup.

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProviderPrefix starts the id of every provider pi gets from Persona, so it never takes the id of one the user
// configured in pi themselves.
const ProviderPrefix = "persona-"

// Model is one model pi's registerProvider takes.
type modelRecord struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"context_window"`
	MaxTokens     int      `json:"max_tokens"`
	Reasoning     bool     `json:"reasoning"`
	Input         []string `json:"input"`
}

// Provider is one provider as pi's registerProvider takes it (the extension renames the fields).
type providerRecord struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Launcher   string            `json:"launcher"`
	API        string            `json:"api"`
	BaseURL    string            `json:"base_url"`
	APIKey     string            `json:"api_key"`
	AuthHeader bool              `json:"auth_header,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Models     []Model           `json:"models"`
	// Model is the provider's own default model.
	Model string `json:"model"`
}

// Skipped names a provider the catalog could not hand to pi and why.
type skippedRecord struct {
	Launcher string `json:"launcher"`
	Error    string `json:"error"`
}

// Default is Model Settings › Agents when pi can use it here: the provider's id and the model.
type defaultChoice struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Effort   string `json:"effort,omitempty"`
}

// ProvidersAnswer is the launcher.pi payload.
type providersAnswer struct {
	Providers []Provider `json:"providers"`
	Default   *Default   `json:"default,omitempty"`
	Skipped   []Skipped  `json:"skipped,omitempty"`
}

// DefaultOf is launcher's provider among providers with model (its own default when ""), nil when pi does not have
// that provider or the model is not one registered.
func DefaultOf(providers []Provider, launcher, model, effort string) *Default {
	i := slices.IndexFunc(providers, func(p Provider) bool { return p.Launcher == launcher })
	if i < 0 {
		return nil
	}
	p := providers[i]
	model = cmp.Or(ModelID(model), p.Model)
	if model == "" || !slices.ContainsFunc(p.Models, func(m Model) bool { return m.ID == model }) {
		return nil // registerProvider gets only the models listed: pi could not select another
	}
	return &Default{Provider: p.ID, Model: model, Effort: effort}
}

// ProviderOf maps managed provider l (with its secrets) to pi's shape; false when l has no key or no model: pi has
// nothing to send, and a sign-in of its own is the user's business.
func ProviderOf(l proto.ManagedLauncher) (Provider, bool) {
	api := l.PiAPI()
	if api == "" || l.APIKey == "" {
		return Provider{}, false
	}
	p := Provider{ID: ProviderPrefix + l.Name, Name: "Persona · " + l.Name, Launcher: l.Name, API: api, APIKey: l.APIKey,
		Headers: Headers(l.Headers)}
	if api == "anthropic-messages" {
		p.BaseURL = cmp.Or(l.LaunchBaseURL(), "https://api.anthropic.com")
		p.AuthHeader = l.BearerAuth() // the same key as Authorization: Bearer as well
	} else {
		p.BaseURL = cmp.Or(strings.TrimRight(l.LaunchBaseURL(), "/"), "https://api.openai.com/v1")
	}
	if modelhttp.OpenCodeGo(p.BaseURL) && !modelhttp.HasOpenCodeSessionHeader(l.Headers) {
		if p.Headers == nil {
			p.Headers = map[string]string{}
		}
		p.Headers[modelhttp.OpenCodeSessionHeader] = modelhttp.OpenCodeSessionID("launcher:" + cmp.Or(l.Name, p.BaseURL))
	}
	var ids []string
	add := func(id string) {
		if id = ModelID(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(l.Model)
	for _, m := range l.Models {
		add(m.ID)
	}
	for _, id := range []string{l.OpusModel, l.SonnetModel, l.FableModel, l.HaikuModel, l.SmallModel, l.SubagentModel, l.CustomModel} {
		add(id)
	}
	if len(ids) == 0 {
		return Provider{}, false // no model to name: pi could not select one
	}
	p.Model = ids[0]
	for _, id := range ids {
		p.Models = append(p.Models, ModelOf(api, id, l.Models))
	}
	return p, true
}

// ModelID is a model id as the gateway takes it: Claude Code's "[1m]" and the like are its own, not the model's.
func ModelID(id string) string {
	id = strings.TrimSpace(id)
	if i := strings.IndexByte(id, '['); i > 0 {
		id = id[:i]
	}
	return id
}

// ModelOf describes model id for pi, from what the provider knows of it (its context window, its thinking levels).
func ModelOf(api, id string, known []proto.ProviderModel) Model {
	m := Model{ID: id, Name: id, Input: []string{"text"}}
	lower := strings.ToLower(id)
	if api == "anthropic-messages" {
		m.ContextWindow = 200000
		m.Reasoning = strings.Contains(lower, "claude")
		if strings.Contains(lower, "claude") {
			m.Input = []string{"text", "image"}
		}
	} else {
		m.ContextWindow = 128000
		m.Reasoning = strings.HasPrefix(lower, "gpt-5") || strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4")
	}
	for _, k := range known {
		if ModelID(k.ID) != id {
			continue
		}
		if k.Name != "" {
			m.Name = k.Name
		}
		if k.ContextWindow > 0 {
			m.ContextWindow = k.ContextWindow
		}
		if k.NoEffort {
			m.Reasoning = false
		} else if len(k.Efforts) > 0 || len(k.AllEfforts) > 0 {
			m.Reasoning = true
		}
		if k.ImageInput != nil {
			m.Input = []string{"text"}
			if *k.ImageInput {
				m.Input = append(m.Input, "image")
			}
		}
		if k.MaxOutputTokens > 0 {
			m.MaxTokens = min(k.MaxOutputTokens, m.ContextWindow)
		}
		break
	}
	if m.MaxTokens == 0 {
		m.MaxTokens = min(32000, m.ContextWindow/4)
	}
	return m
}

// Headers parse a provider's extra headers ("Name: value" a line, ANTHROPIC_CUSTOM_HEADERS) as a map.
func Headers(raw string) map[string]string {
	var out map[string]string
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); !ok || k == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}
