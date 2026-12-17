package httpauth_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func hubRoutePatterns(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, dir := range []string{"..", filepath.Join("..", "..", "extmgr"), filepath.Join("..", "..", "modules", "lark", "larksync")} {
		fset := token.NewFileSet()
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
					return true
				}
				switch call.Args[0].(type) {
				case *ast.BasicLit, *ast.BinaryExpr:
					if p, ok := routePatternOf(call.Args[0]); ok {
						seen[p] = true
					}
				}
				return true
			})
		}
	}
	for _, p := range slices.Concat(assistantwire.Routes, assistantwire.InboxRoutes, assistantwire.SocketRoutes, devicewire.Routes, devicewire.ShareRoutes, devicewire.MetricsRoutes, devicewire.UsageRoutes, devicewire.AdminUsageRoutes, devicewire.ContentSearchRoutes, extwire.Routes) {
		seen[p] = true
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func routePatternOf(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			a, ok := routePatternOf(e.X)
			b, ok2 := routePatternOf(e.Y)
			return a + b, ok && ok2
		}
	}
	return "", false
}

func TestConversationPinsRequireFullCredentials(t *testing.T) {
	patterns := hubRoutePatterns(t)
	for _, pattern := range []string{assistantwire.RoutePinConversation, assistantwire.RouteUnpinConversation, assistantwire.RouteEndAndPinDirection} {
		if !slices.Contains(patterns, pattern) || extwire.RouteScopes[pattern] != "" {
			t.Errorf("expected a full-user route only: %s", pattern)
		}
	}
}

func TestReconcileDecisionsRequireFullCredentials(t *testing.T) {
	for _, pattern := range []string{assistantwire.RouteTodoReconcileConfirm, assistantwire.RouteTodoReconcileDismiss} {
		if !slices.Contains(hubRoutePatterns(t), pattern) {
			t.Errorf("missing reconcile decision route %s", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("reconcile decision %s grants extension scope %q", pattern, scope)
		}
	}
}

func TestTakeoverRequiresFullCredentials(t *testing.T) {
	patterns := hubRoutePatterns(t)
	for _, agent := range []string{"codex", "claude"} {
		for _, method := range []string{"GET", "POST"} {
			pattern := method + " /api/v1/machines/{mid}/" + agent + "/{sid}/takeover"
			if !slices.Contains(patterns, pattern) {
				t.Fatalf("missing takeover route: %s", pattern)
			}
			if scope := extwire.RouteScopes[pattern]; scope != "" {
				t.Fatalf("an extension token must not authorize takeover: %s has scope %s", pattern, scope)
			}
		}
	}
}

func TestBackendWorkspacesRequireFullCredentials(t *testing.T) {
	patterns := hubRoutePatterns(t)
	for _, pattern := range []string{
		"GET /api/v1/todos/{id}/backend-workspace",
		"GET /api/v1/todos/{id}/backend-workspace/operations/{operation_id}",
		"POST /api/v1/todos/{id}/backend-workspace/prepare",
		"POST /api/v1/todos/{id}/backend-workspace/cancel",
		"POST /api/v1/todos/{id}/backend-workspace/cleanup",
	} {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("missing backend workspace route %s", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("backend workspace route %s grants extension scope %s", pattern, scope)
		}
	}
}

func TestRepoMirrorsRequireFullCredentials(t *testing.T) {
	patterns := hubRoutePatterns(t)
	for _, pattern := range []string{
		"GET /api/v1/assistant/repositories/mirrors",
		"GET /api/v1/assistant/repositories/mirrors/defaults",
		"PUT /api/v1/assistant/repositories/mirrors/defaults",
		"GET /api/v1/assistant/repositories/{id}/mirrors/{machine_id}",
		"PUT /api/v1/assistant/repositories/{id}/mirrors/{machine_id}",
		"POST /api/v1/assistant/repositories/{id}/mirrors/{machine_id}/sync",
		"DELETE /api/v1/assistant/repositories/{id}/mirrors/{machine_id}",
	} {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("missing repo mirror route %s", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("repo mirror route %s grants extension scope %s", pattern, scope)
		}
	}
}

func TestTodoHandoffRequiresFullCredentials(t *testing.T) {
	patterns := hubRoutePatterns(t)
	for _, pattern := range []string{
		"GET /api/v1/todos/{id}/handoffs",
		"POST /api/v1/todos/{id}/handoff",
	} {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("missing todo handoff route %s", pattern)
		}
		if scope := extwire.RouteScopes[pattern]; scope != "" {
			t.Errorf("todo handoff route %s grants extension scope %s", pattern, scope)
		}
	}
}

func TestModelRefreshRequiresFullCredentials(t *testing.T) {
	const pattern = "POST /api/v1/execution/channels/{name}/refresh-models"
	if !slices.Contains(hubRoutePatterns(t), pattern) {
		t.Fatalf("missing refresh relay: %s", pattern)
	}
	if scope := extwire.RouteScopes[pattern]; scope != "" {
		t.Fatalf("refresh must not grant extension tokens: %s", scope)
	}
}

func TestOutboundToneAdaptRequiresFullCredentials(t *testing.T) {
	if !slices.Contains(hubRoutePatterns(t), assistantwire.RouteOutboundAdaptTone) {
		t.Fatalf("missing outbound tone adapt route: %s", assistantwire.RouteOutboundAdaptTone)
	}
	if scope := extwire.RouteScopes[assistantwire.RouteOutboundAdaptTone]; scope != "" {
		t.Fatalf("outbound tone adapt must not grant extension tokens: %s", scope)
	}
}
