package startops

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhandoff"
)

// PrepareHandoff checks the local inventory on both sides of the node read.
// A move, archival or scope change while reading must prevent the new start.
func PrepareHandoff(w http.ResponseWriter, r *http.Request, source *assistantwire.SessionHandoff, manager string,
	current func() (proto.Session, bool), read func(context.Context, assistantwire.HandoffRead, *assistantwire.HandoffContext) error) (assistantwire.ConversationInput, bool) {
	if r.Header.Get(assistantwire.RoleHeader) != "full" {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-context_handoff.full_device"))
		return assistantwire.ConversationInput{}, false
	}
	machine := string(source.MachineID)
	available := func() bool {
		row, ok := current()
		return ok && row.Assistant && row.SessionID == string(source.SessionID) && sessionhandoff.Available(&row, machine, manager) &&
			sessionhandoff.Space(&row) == source.Space
	}
	unavailable := func() (assistantwire.ConversationInput, bool) {
		apierr.Write(w, http.StatusConflict, i18n.Err("hub-context_handoff.unavailable"))
		return assistantwire.ConversationInput{}, false
	}
	if string(source.ManagerID) != manager || !available() {
		return unavailable()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var old assistantwire.HandoffContext
	if err := read(ctx, assistantwire.HandoffRead{SessionID: source.SessionID}, &old); err != nil {
		apierr.Call(w, err)
		return assistantwire.ConversationInput{}, false
	}
	if !available() {
		return unavailable()
	}
	prompt := sessionhandoff.Prompt(old)
	if prompt == "" {
		apierr.Write(w, http.StatusConflict, i18n.Err("hub-context_handoff.empty"))
		return assistantwire.ConversationInput{}, false
	}
	return assistantwire.ConversationInput{MachineID: source.MachineID, Space: source.Space, Prompt: prompt, Via: "handoff"}, true
}
