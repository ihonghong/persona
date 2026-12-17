package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What the hub's plugins ask of the model configuration (assistantwire.MethodModels*): whether "Sorting" can be called
// (a plugin whose inbox needs it is switched on only then), which launchers have a gateway, and requests to a launcher's gateway sent with its key
// (the quota plugins, the plugins' launcher sections). The hub never gets a key or a model call.

// ModelsRequest answers the hub's models.* calls (bus.go's request); false for any other method.
func (c *Component) ModelsRequest(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	decode := func(out any) error {
		if len(params) > 0 {
			if err := json.Unmarshal(params, out); err != nil {
				return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + err.Error()}
			}
		}
		return nil
	}
	switch method {
	case assistantwire.MethodExtensionIdentity:
		return HandleAssistantRequest(ctx, assistantwire.ExtensionIdentityMethod, nil, func(context.Context, buswire.None) (assistantwire.ExtensionIdentityResult, error) {
			return assistantwire.ExtensionIdentityResult{Supported: true}, nil
		})
	case assistantwire.MethodModelsUsable:
		return HandleAssistantRequest(ctx, assistantwire.ModelsUsableMethod, decode, c.purposeModelUsability)
	case assistantwire.MethodModelsLaunchers:
		return HandleAssistantRequest(ctx, assistantwire.ModelsLaunchersMethod, nil, c.gatewayLaunchers)
	case assistantwire.MethodModelsExtensionChannelsChanged:
		return HandleAssistantRequest(ctx, assistantwire.ModelsExtensionChannelsChangedMethod, decode, c.SyncExtensionChannels)
	case assistantwire.MethodModelsExtensionComplete: // an extension's model.complete (model_rpc.go)
		return HandleAssistantRequest(ctx, assistantwire.ModelsExtensionCompleteMethod, func(out any) error {
			if err := json.Unmarshal(params, out); err != nil {
				return invalidModelParams("no extension")
			}
			return nil
		}, c.extensionComplete)
	case assistantwire.MethodModelsPurposeComplete: // the manager's own call on a built-in purpose (model_rpc.go)
		return HandleAssistantRequest(ctx, assistantwire.ModelsPurposeCompleteMethod, func(out any) error {
			return strictModelParams(params, out)
		}, c.purposeComplete)
	case assistantwire.MethodModelsLauncherHTTP:
	default:
		return nil, false, nil
	}
	var p struct {
		Purpose string         `json:"purpose"`
		Name    string         `json:"name"`
		Machine string         `json:"machine"`
		HTTP    *quota.Request `json:"http"`
	}
	if err := decode(&p); err != nil {
		return nil, true, err
	}
	out, err := c.LauncherHTTP(ctx, p.Name, p.Machine, p.HTTP)
	return out, true, err
}

// HandleAssistantRequest binds a handler to its wire descriptor while leaving parameter validation to the caller.
// A nil decoder lets a parameterless method ignore its input.
func HandleAssistantRequest[P, R any](ctx context.Context, _ buswire.Method[P, R], decode func(any) error, run func(context.Context, P) (R, error)) (any, bool, error) {
	var p P
	if decode != nil {
		if err := decode(&p); err != nil {
			return nil, true, err
		}
	}
	out, err := run(ctx, p)
	if err != nil {
		return nil, true, err
	}
	return out, true, nil
}

func (c *Component) purposeModelUsability(ctx context.Context, p assistantwire.ModelsUsableParams) (assistantwire.ModelsUsableResult, error) {
	if c.PurposeDisabled(ctx, p.Purpose) { // switched off by the owner: it can't be asked (triage_operations.go)
		return assistantwire.ModelsUsableResult{}, nil
	}
	b, err := c.ResolveModel(ctx, p.Purpose)
	if err != nil {
		return assistantwire.ModelsUsableResult{}, nil
	}
	config, err := c.ApiConfig(ctx, b)
	if err != nil || !config.Configured() {
		return assistantwire.ModelsUsableResult{}, nil
	}
	name := b.Provider
	for _, v := range c.ModelProviders(ctx) {
		if v.ID == b.Provider {
			name = cmpOr(v.Name, v.ID)
			break
		}
	}
	return assistantwire.ModelsUsableResult{Usable: true, Provider: name, Model: config.Model}, nil
}

// gatewayLaunchers is models.launchers: every launcher with a gateway address, names and addresses only (no key).
func (c *Component) gatewayLaunchers(ctx context.Context, _ buswire.None) (assistantwire.ModelsLaunchersResult, error) {
	out := []assistantwire.GatewayLauncher{}
	for _, v := range c.LauncherViews(ctx) {
		if v.BaseURL != "" {
			out = append(out, assistantwire.GatewayLauncher{Name: v.Name, BaseURL: v.BaseURL})
		}
	}
	return assistantwire.ModelsLaunchersResult{Launchers: out}, nil
}

// LauncherHTTP is models.launcher_http: without r, where launcher name's gateway is ({base_url, machine}); with r,
// r sent there with the launcher's key — here for a provider added in Persona, by the node of a machine that has a
// ~/.zshrc one (machine when it has it, else pickMachine's), so that key stays on that machine.
func (c *Component) LauncherHTTP(ctx context.Context, name, machine string, r *quota.Request) (any, error) {
	var view *LauncherView
	for _, v := range c.LauncherViews(ctx) {
		if v.Name == name {
			view = &v
			break
		}
	}
	if view == nil {
		// The quota views omit launchers the Settings list hides from them (the plain built-in `claude`, whose name the
		// zshrc merge skips, and runtime bridge launchers such as Orca's orca-* with source "orca"). The machines still
		// advertise them with no gateway address: they are known launchers the panel polls, so answer the structured
		// no-gateway result (HTTP 200 {unsupported:true}) instead of CodeNoLauncher → 502. A name no machine lists is
		// still no_launcher.
		if c.knownGatewaylessLauncher(ctx, name, machine) {
			return nil, &rpc.Error{Code: assistantwire.CodeNoGateway, Message: i18n.T(c.host.Lang(ctx), "assistant-models_launchers.no_gateway")}
		}
		return nil, &rpc.Error{Code: assistantwire.CodeNoLauncher, Message: "no such launcher"}
	}
	if compat.Source(view.Source) == "persona" {
		for _, l := range c.StoredLaunchers(ctx) {
			if l.Name != name {
				continue
			}
			if l.BaseURL == "" {
				return nil, &rpc.Error{Code: assistantwire.CodeNoGateway, Message: i18n.T(c.host.Lang(ctx), "assistant-models_launchers.no_gateway")}
			}
			if r == nil {
				local := ""
				for _, d := range c.host.DeviceList(ctx) {
					if d.Kind == "local" {
						local = d.ID
						break
					}
				}
				return map[string]any{"base_url": l.BaseURL, "machine": local}, nil
			}
			key, err := c.OpenManagedKey(ctx, l, l.KeySealed, "")
			if err != nil {
				return nil, errors.New(i18n.Localize(err, c.host.Lang(ctx)))
			}
			return quota.Do(ctx, &http.Client{Timeout: 25 * time.Second}, l.BaseURL, key, *r)
		}
		return nil, &rpc.Error{Code: assistantwire.CodeNoLauncher, Message: "no such launcher"}
	}
	id, ok := c.pickMachine(ctx, view.Machines, machine)
	if !ok {
		return nil, &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: apierr.ErrOffline.Error()}
	}
	params := c.launcherParams(ctx, id, name, map[string]any{})
	if r == nil {
		var gw struct {
			BaseURL string `json:"base_url"`
		}
		if err := c.host.Call(ctx, id, assistantwire.DeviceLaunchersHTTP, params, &gw); err != nil {
			if strings.Contains(err.Error(), "unknown method") {
				d, _ := c.host.Device(ctx, id)
				return nil, errors.New(i18n.T(c.host.Lang(ctx), "assistant-models_launchers.quota_node_outdated", i18n.Args{"name": d.Name}))
			}
			return nil, err
		}
		if gw.BaseURL == "" {
			// The node probed the launcher and could not infer a gateway (default official API, a wrapper script, an
			// Orca/runtime bridge): the node answers the empty metadata shape rather than an error. Present it as the
			// same CodeNoGateway the Persona-managed empty-base path uses, so the quota route caches and renders the
			// unsupported state and the hub's quota extensions map it to their no_gateway cause.
			return nil, &rpc.Error{Code: assistantwire.CodeNoGateway, Message: i18n.T(c.host.Lang(ctx), "assistant-models_launchers.no_gateway")}
		}
		return map[string]any{"base_url": gw.BaseURL, "machine": id}, nil
	}
	params["http"] = r
	var resp quota.Response
	err := c.host.Call(ctx, id, assistantwire.DeviceLaunchersHTTP, params, &resp)
	return resp, err
}
