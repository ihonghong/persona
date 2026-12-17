package clientop

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// StartReport attaches the node's refusal to a definite start reply. A lost
// reply cannot establish a launcher failure. Legacy peers also expect the Hub
// to exclude work-picker and unknown-resume refusals.
func StartReport(r *assistantwire.StartEnded, err error) bool {
	if r.Launcher == "" && r.SessionID != "" {
		return false
	}
	if err == nil {
		return true
	}
	switch apierr.NodeCode(err) {
	case "timeout", "node_unreachable", "node_reconnecting":
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	r.Error = err.Error()
	var re *rpc.Error
	if errors.As(err, &re) {
		if r.Result == nil && (strings.HasPrefix(re.Code, "work_") || re.Code == proto.CodeResumeUnknown) {
			return false
		}
		r.Code, r.Data = re.Code, re.Data
	}
	return true
}
