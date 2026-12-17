package modruntime

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/compat"
)

// snapshotCtxKey carries the request's captured snapshot under a runtime-independent key so components below the
// root package can read the admitted module kernel for the request (e.g. to gate Wave 0 module-prefix aliases).
type snapshotCtxKey struct{}

// KernelFromContext returns the admitted module kernel captured for the request, or nil when none is present.
func KernelFromContext(ctx context.Context) *kernel.Kernel {
	snapshot, _ := ctx.Value(snapshotCtxKey{}).(*Snapshot)
	if snapshot == nil {
		return nil
	}
	return snapshot.Kernel()
}

type routeBinding struct {
	pattern    string
	handler    http.HandlerFunc
	relay      bool
	moduleRead bool
}

// Bind keeps the already wrapped core handler for every generation of the manager router.
func (r *Runtime) Bind(pattern string, handler http.HandlerFunc, relay bool) {
	r.core = append(r.core, routeBinding{pattern: pattern, handler: handler, relay: relay})
}

// BindModuleRead serves stored data through Core. The module may contribute its live projection for exactly this
// pattern; both presentations use the same ServeMux entry and request snapshot.
func (r *Runtime) BindModuleRead(pattern string, stored http.HandlerFunc) {
	r.core = append(r.core, routeBinding{pattern: pattern, relay: true, moduleRead: true,
		handler: func(w http.ResponseWriter, req *http.Request) {
			if live, ok := r.For(req.Context()).Kernel().HubRoute(pattern); ok {
				r.wrap(pattern, live)(w, req)
				return
			}
			stored(w, req)
		},
	})
}

// ServeHTTP selects one mux for dispatch and gives its handlers the same snapshot.
func (r *Runtime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	snapshot := r.Current()
	ctx := context.WithValue(req.Context(), snapshotKey{r}, snapshot)
	ctx = context.WithValue(ctx, snapshotCtxKey{}, snapshot)
	snapshot.mux.ServeHTTP(w, req.WithContext(ctx))
}

// routeBuilder checks module patterns against the actual mux to be published. If a module is refused halfway
// through registration, discard that mux and rebuild from the bindings accepted before it.
type routeBuilder struct {
	bindings  []routeBinding
	mux       *http.ServeMux
	wrap      func(string, http.HandlerFunc) http.HandlerFunc
	coreTools map[string]bool
}

func (b *routeBuilder) router() *http.ServeMux {
	if b.mux == nil {
		b.mux = http.NewServeMux()
		for _, route := range b.bindings {
			b.mux.HandleFunc(route.pattern, route.handler)
		}
	}
	return b.mux
}

func (b *routeBuilder) admit(routes iter.Seq2[string, http.HandlerFunc], tools []string) error {
	for _, name := range tools {
		if b.coreTools[name] || compat.Tool(name) != name {
			return fmt.Errorf("tool %q is a core tool's", name)
		}
	}
	mux := b.router()
	var accepted []routeBinding
	for pattern, handler := range routes {
		if slices.ContainsFunc(b.bindings, func(bound routeBinding) bool { return bound.moduleRead && bound.pattern == pattern }) {
			continue
		}
		handler = b.wrap(pattern, handler)
		if err := register(mux, pattern, handler); err != nil {
			b.mux = nil
			return fmt.Errorf("route %q conflicts with a core or loaded module route: %w", pattern, err)
		}
		accepted = append(accepted, routeBinding{pattern: pattern, handler: handler, relay: true})
	}
	b.bindings = append(b.bindings, accepted...)
	return nil
}

// register converts ServeMux's conflict and malformed pattern panics to module admission errors.
func register(mux *http.ServeMux, pattern string, handler http.HandlerFunc) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%v", v)
		}
	}()
	mux.HandleFunc(pattern, handler)
	return nil
}
