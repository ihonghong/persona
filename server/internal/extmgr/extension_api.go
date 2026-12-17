package extmgr

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The api extension point (docs/extensions/extensions.md "App endpoints"): a plugin serves a part of the app's API under
// /api/v1/<prefix>/ on its HTTP side. The hub authenticates the request, then hands it over: before its own routes for
// a prefix being moved out of the hub (migratablePrefixes: the plugin's wins), after them otherwise (a plugin cannot
// take the hub's own API). It adds the plugin's features to the hub's and passes its events (api.broadcast) to the
// apps.

// migratablePrefixes are the hub's own prefixes a plugin may take over while they move out of the hub.
var migratablePrefixes = []string{"lark"}

// apiRoute is the running plugin serving path (nil when none does) and the contribution the path is under.
func (ps *extensions) apiRoute(path string) (*hubExtension, extension.APIItem) {
	if ps == nil || !strings.HasPrefix(path, "/api/v1/") {
		return nil, extension.APIItem{}
	}
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/"), "/")
	for _, p := range ps.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" {
			continue
		}
		for _, a := range p.Manifest.APIs() {
			if a.Prefix != seg {
				continue
			}
			if hp := ps.get(p.Record.ID); hp != nil && hp.proc != nil && hp.proxy != nil {
				return hp, a
			}
		}
	}
	return nil, extension.APIItem{}
}

// extensionAPIs serves the requests for a plugin's part of the API; the rest goes to next (the hub's own routes, mux).
func (h *Manager) extensionAPIs(next http.Handler, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hp, item := h.extensions.apiRoute(r.URL.Path)
		if hp == nil {
			next.ServeHTTP(w, r)
			return
		}
		seg, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
		if !slices.Contains(migratablePrefixes, seg) && (hubOwns(mux, seg) || ownsRoute(mux, r)) {
			next.ServeHTTP(w, r) // the hub's (and the manager's) own API is not a plugin's to take, any of it
			return
		}
		if item.Prefix == "lark" && refuseMessagingWrite(w, r) { // the old Lark API's sends: the user's own device only
			return
		}
		end, err := hp.proc.BeginHTTP(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		defer end()
		// Who is asking, for the plugin (it never gets the credential); never what the caller says it is.
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-persona-") {
				r.Header.Del(k)
			}
		}
		p := principalOf(r.Context())
		r.Header.Set("X-Persona-Device", p.ID)
		r.Header.Set("X-Persona-Role", p.Role)
		if item.Prefix == "lark" && p.Role == roleFull && p.Extension == "" {
			r = withLarkAvatars(r, hp)
		}
		hp.serveExtensionHTTP(w, r)
	})
}

// features includes manager-owned transports and the running extensions' API features.
func (h *Manager) features() []string {
	var out []string
	if h.larkDocsOn() {
		out = append(out, larkDocsFeature) // the native document reader through lark-cli (lark_docs.go)
	}
	if h.collabOnNow() {
		out = append(out, messagingFeature) // the first-party collab source (collab_host.go)
	}
	if h.larkMeetingJoinOn() {
		out = append(out, larkMeetingJoinFeature) // the meeting bot joins the meeting the owner picks (bots_meeting_join.go)
	}
	if h.meetingsOn() {
		out = append(out, meetingsJoinFeature) // the assistant joins and books meetings at a provider (meetings_api.go)
	}
	if h.extensions == nil {
		return out
	}
	// Transport support is independent of installed pages or source activation.
	// Client opt-in, native context and authorization remain separate gates.
	out = append(out, extwire.FeatureUIStream)
	if h.opts.WorkspaceTurns != nil {
		out = append(out, extwire.FeatureUIConversation)
	}
	if h.subscriptionsShown() {
		out = append(out, subscriptionsFeature)     // /api/v1/subscriptions, once they deliver (subscriptions.go)
		out = append(out, subscriptionPushFeature)  // and a device's own push source (#3848)
		out = append(out, inboxSourcesFeature)      // and the pages as Inbox Sources (#5278)
		out = append(out, inboxSourcesGraphFeature) // and their relationship view (#5741)
	}
	if len(h.extensions.messagingSources()) > 0 && !slices.Contains(out, messagingFeature) {
		out = append(out, messagingFeature)
	}
	on := h.ErrorReportsOn()
	h.errReports.on.Store(on)
	if on {
		out = append(out, errorReportsFeature) // the apps and the hub send their errors (error_reports.go)
	}
	for _, p := range h.extensions.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" {
			continue
		}
		hp := h.extensions.get(p.Record.ID)
		if hp == nil || hp.proc == nil {
			continue
		}
		for _, a := range p.Manifest.APIs() {
			for _, f := range a.Features {
				if f == extwire.FeatureUIConversation {
					continue
				}
				if reservedModuleFeature(f) {
					h.reservedFeatureDropped(p.Record.ID, f)
					continue
				}
				if !slices.Contains(out, f) {
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// reservedModuleFeature: f is the modules marker or a module's flag, which only the host announces (the built-in
// modules in the hello, the approved installed ones through Report.Modules: module_providers.go). An extension's
// api.features never carry them.
func reservedModuleFeature(f string) bool {
	return f == moduleswitch.Marker || strings.HasPrefix(f, moduleswitch.FlagPrefix)
}

// reservedFeatureDropped logs, once per extension and feature, that an extension's reserved feature was left out.
func (h *Manager) reservedFeatureDropped(id, f string) {
	if _, seen := h.reservedLogged.LoadOrStore(id+" "+f, true); seen {
		return
	}
	h.logf("extensions: %s publishes the reserved feature %q in api.features; only the host announces module flags, so it is left out", id, f)
}

// apiBroadcast passes a plugin's event to the apps: only of a type its api contributions declare.
func (ps *extensions) apiBroadcast(id string, params json.RawMessage) {
	if ps == nil || ps.h == nil {
		return
	}
	p := ps.reg.Snapshot(id)
	if p == nil {
		return
	}
	var ev map[string]any
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	typ, _ := ev["type"].(string)
	delete(ev, "contribution")
	for _, a := range p.Manifest.APIs() {
		if slices.Contains(a.Events, typ) {
			ps.h.broadcast(ev)
			return
		}
	}
	ps.logDrop(dropLogKey{extension: id, kind: dropLogAPIBroadcast, target: typ},
		"plugin %s: api.broadcast of a type it did not declare (%q): dropped", id, typ)
}

// hubOwns says whether the hub has any route under /api/v1/<prefix>: probed once per prefix.
func hubOwns(mux *http.ServeMux, prefix string) bool {
	if v, ok := ownedPrefixes.Load(prefix); ok {
		return v.(bool)
	}
	owned := false
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range []string{"/api/v1/" + prefix, "/api/v1/" + prefix + "/", "/api/v1/" + prefix + "/x", "/api/v1/" + prefix + "/x/y"} {
			req, _ := http.NewRequest(method, p, nil)
			if _, pattern := mux.Handler(req); pattern != "" {
				owned = true
			}
		}
	}
	ownedPrefixes.Store(prefix, owned)
	return owned
}

var ownedPrefixes sync.Map

// ownsRoute says whether mux has a route for r itself: one the hub relays here under a prefix it owns (a computer's
// Cua, /api/v1/machines/{mid}/computer) is the manager's, whatever extension serves that prefix.
func ownsRoute(mux *http.ServeMux, r *http.Request) bool {
	_, pattern := mux.Handler(r)
	return pattern != ""
}
