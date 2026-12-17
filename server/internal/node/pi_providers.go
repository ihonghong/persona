package node

// pi and Persona's model providers (#8194). The pure catalog-to-pi mapping lives in
// server/internal/agentexec/light/provider.go; this file keeps the Node-side secret pulls (ensureManaged) and the
// manager default lookup over the node's peer.

import (
	"context"
	"errors"
	"slices"
	"time"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// piProviderPrefix starts the id of every provider pi gets from Persona.
const piProviderPrefix = light.ProviderPrefix

var (
	piProviderPull      = 20 * time.Second
	piAgentsDefaultWait = 5 * time.Second
)

type piModel = light.Model
type piProvider = light.Provider
type piSkipped = light.Skipped
type piDefault = light.Default
type piProvidersAnswer = light.ProvidersAnswer

// piProvidersFor answers launcher.pi: the providers for a request that carries the launch key, the same refusal as
// launcher.env's for any other.
func (n *Node) piProvidersFor(ctx context.Context, req sockRequest) any {
	if refused := n.launchKeyRefusal(req); refused != nil {
		return refused
	}
	return n.piProviders(ctx)
}

// piProviders are the catalog's providers pi can use, with their secrets, pulled where they were not yet. A provider
// the manager refuses (its own-service rule, a key that did not resolve) or cannot be asked for is skipped with why;
// one out of this computer's scope was never named to this node, so it is not even skipped.
func (n *Node) piProviders(ctx context.Context) piProvidersAnswer {
	n.managed.mu.Lock()
	names := make([]string, 0, len(n.managed.byID))
	for name, l := range n.managed.byID {
		if l.PiAPI() != "" {
			names = append(names, name)
		}
	}
	n.managed.mu.Unlock()
	slices.Sort(names)
	out := piProvidersAnswer{Providers: []piProvider{}}
	for _, name := range names {
		pctx, cancel := context.WithTimeout(ctx, piProviderPull)
		err := n.ensureManaged(pctx, name)
		cancel()
		l, ok := n.managedLauncher(name)
		switch {
		case err != nil:
			var re *rpc.Error
			if errors.As(err, &re) && re.Message != "" {
				err = errors.New(re.Message)
			}
			out.Skipped = append(out.Skipped, piSkipped{Launcher: name, Error: err.Error()})
			continue
		case !ok:
			continue // left the catalog meanwhile
		case l.Withheld:
			out.Skipped = append(out.Skipped, piSkipped{Launcher: name, Error: errManagerAway(name).Error()})
			continue
		}
		p, ok := piProviderOf(l)
		if !ok {
			out.Skipped = append(out.Skipped, piSkipped{Launcher: name, Error: "no API key for pi to send (it takes no sign-in of its own)"})
			continue
		}
		out.Providers = append(out.Providers, p)
	}
	if len(out.Providers) > 0 {
		out.Default = n.piAgentsDefault(ctx, out.Providers)
	}
	return out
}

// piAgentsDefault is Model Settings › Agents for pi: the manager names the provider and model (names only), and it
// counts when that provider is one of providers. nil otherwise (an older manager, Agents on another launcher).
func (n *Node) piAgentsDefault(ctx context.Context, providers []piProvider) *piDefault {
	peer := n.peer
	if peer == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, piAgentsDefaultWait)
	defer cancel()
	var res struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
		Effort   string `json:"effort"`
	}
	if err := peer.Call(ctx, "launchers.agents_default", map[string]any{}, &res); err != nil || res.Launcher == "" {
		return nil
	}
	return piDefaultOf(providers, res.Launcher, res.Model, res.Effort)
}

// piDefaultOf is launcher's provider among providers with model.
func piDefaultOf(providers []piProvider, launcher, model, effort string) *piDefault {
	return light.DefaultOf(providers, launcher, model, effort)
}

// piProviderOf is managed provider l (with its secrets) as pi takes it.
func piProviderOf(l proto.ManagedLauncher) (piProvider, bool) { return light.ProviderOf(l) }

// piModelID is a model id as the gateway takes it.
func piModelID(id string) string { return light.ModelID(id) }

// piModelOf is model id for pi from the provider's known metadata.
func piModelOf(api, id string, known []proto.ProviderModel) piModel {
	return light.ModelOf(api, id, known)
}

// piHeaders are a provider's extra headers as a map.
func piHeaders(raw string) map[string]string { return light.Headers(raw) }
