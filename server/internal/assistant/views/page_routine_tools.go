package views

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// WithoutPageTool returns a non-nil tool list with dashboard access removed, for a response that must not grant or
// cache page access while the caller's identity is unavailable.
func WithoutPageTool(tools []proto.Tool) []proto.Tool {
	out := slices.DeleteFunc(slices.Clone(tools), func(tool proto.Tool) bool { return tool.Name == PageToolName })
	if out == nil {
		return []proto.Tool{}
	}
	return out
}

// PageRoutineIdentityFailure fails an attested routine explicitly. Other sessions receive a non-cacheable, page-less
// ordinary-agent tool list: no page access and no revision while their identity is unavailable.
func PageRoutineIdentityFailure(ctx context.Context, err error, tools []proto.Tool, language string) map[string]any {
	if attested := sessionauth.PageRoutineAttestationOf(ctx); attested.Known() && attested.Routine() != "" {
		return map[string]any{"error": err.Error()}
	}
	fallback := WithoutPageTool(tools)
	return map[string]any{"tools": fallback, "tool_language": language}
}
