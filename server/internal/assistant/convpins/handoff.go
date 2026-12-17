package convpins

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DirectionHandoffsKey persists pending direction handoffs keyed by replacement conversation ID until
// the replacement conversation receives its first message.
const DirectionHandoffsKey = "assistant.direction_handoffs"

var (
	ErrHandoffInvalid  = errors.New("invalid direction handoff request")
	ErrHandoffBusy     = errors.New("direction conversation is currently working or compacting")
	ErrHandoffNotFound = errors.New("no active conversation-backed direction with this id")
	ErrHandoffConflict = errors.New("target conversation cannot take over this direction")
)

type handoffTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type handoffRecord struct {
	From          string        `json:"from"`
	MachineID     string        `json:"machine_id"`
	DirectionName string        `json:"direction_name,omitempty"`
	Until         time.Time     `json:"until"`
	Summary       string        `json:"summary,omitempty"`
	Recent        []handoffTurn `json:"recent,omitempty"`
}

func (c handoffRecord) hasContent() bool {
	return c.Summary != "" || len(c.Recent) > 0
}

// HandoffHost supplies the assistant-service capabilities needed for atomic direction handoff.
type HandoffHost interface {
	Store() platform.Store
	Logf(format string, args ...any)
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
	ConversationAvailable(ctx context.Context, machine, id string) error
	ValidateSource(ctx context.Context, oldID string) (machine, name, project string, hasHistory bool, err error)
	ReadContext(ctx context.Context, machine, oldID string) (summary string, recent []prompts.HandoffTurn, err error)
	ValidateTarget(ctx context.Context, oldID, targetID string) (convID, machine, agent string, err error)
	StartReplacement(ctx context.Context, machine, text, launcher, model, effort, runtime, channel string) (convID, outMachine, agent string, err error)
	CommitSwap(ctx context.Context, oldID, oldMachine, newID, newMachine string, now time.Time, archiveOld bool, swap Swap) (name, project string, archived bool, err error)
	TransferSupervision(ctx context.Context, oldID, newID, newMachine string, at time.Time) (int, error)
	FinishHandoff(ctx context.Context, oldID, newID string)
}

// DirectionHandoff coordinates first-class direction conversation handoffs and pending context delivery.
type DirectionHandoff struct {
	mu sync.Mutex
}

// Swap holds the revisions observed before reading context or starting a
// replacement. Pending context belongs to the same write as the leader slot.
type Swap struct {
	profile, directions int64
	pending             *handoffRecord
	book                *DirectionHandoff
}

func observeSwap(ctx context.Context, st platform.Store) (Swap, error) {
	var swap Swap
	rs, ok := st.(settings.RevisionStore)
	if !ok {
		return swap, nil
	}
	var err error
	swap.profile, _, err = rs.SettingWithRevision(ctx, settings.ProfileKey, &struct{}{})
	if err != nil {
		return swap, err
	}
	swap.directions, _, err = rs.SettingWithRevision(ctx, settings.DirectionsKey, &struct{}{})
	return swap, err
}

func (s Swap) Guard(w settings.ProfileEdit) error {
	if s.profile != w.Revision() {
		return settings.ErrProfileConflict
	}
	return w.ExpectRevision(settings.DirectionsKey, s.directions)
}

type Pending map[string]handoffRecord

// Save serializes the pending book with consumption only during the guarded write.
func (s Swap) Save(ctx context.Context, w settings.ProfileEdit, id string, commit func(Pending) error) error {
	if s.pending == nil {
		return commit(nil)
	}
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	all := make(Pending)
	if err := w.ReadGuarded(ctx, DirectionHandoffsKey, &all); err != nil {
		return err
	}
	if _, exists := all[id]; exists {
		return ErrHandoffConflict
	}
	all[id] = *s.pending
	return commit(all)
}

// Run executes an atomic direction handoff from oldID to either req.TargetConversationID or a freshly started
// conversation. The old direction stays active until the replacement exists, then assistant.leaders,
// assistant.directions, and optional archive are committed in one profile write, followed by supervision transfer.
func (d *DirectionHandoff) Run(ctx context.Context, host HandoffHost, oldID string, req assistantwire.DirectionHandoffRequest) (assistantwire.DirectionHandoffResponse, error) {
	oldID = strings.TrimSpace(oldID)
	targetID := strings.TrimSpace(string(req.TargetConversationID))
	if !req.Carry.Valid() {
		return assistantwire.DirectionHandoffResponse{}, fmt.Errorf("%w: carry must be summary or none", ErrHandoffInvalid)
	}
	if !req.OldConversation.Valid() {
		return assistantwire.DirectionHandoffResponse{}, fmt.Errorf("%w: old_conversation must be archive or keep", ErrHandoffInvalid)
	}
	if targetID != "" && strings.TrimSpace(req.Prompt) != "" {
		return assistantwire.DirectionHandoffResponse{}, fmt.Errorf("%w: prompt cannot be combined with target_conversation_id", ErrHandoffInvalid)
	}
	swap, err := observeSwap(ctx, host.Store())
	if err != nil {
		return assistantwire.DirectionHandoffResponse{}, err
	}
	srcMachine, srcName, _, hasHistory, err := host.ValidateSource(ctx, oldID)
	if err != nil {
		return assistantwire.DirectionHandoffResponse{}, err
	}
	now := time.Now().UTC()
	carry := req.Carry != assistantwire.DirectionHandoffCarryNone
	handoff := handoffRecord{
		From:          oldID,
		MachineID:     srcMachine,
		DirectionName: srcName,
		Until:         now,
	}
	if carry && hasHistory {
		summary, recent, readErr := host.ReadContext(ctx, srcMachine, oldID)
		if readErr != nil {
			host.Logf("assistant: direction handoff %s context read failed: %v", oldID, readErr)
		} else {
			handoff.Summary = summary
			for _, t := range recent {
				handoff.Recent = append(handoff.Recent, handoffTurn{Role: t.Role, Text: t.Text})
			}
		}
	}
	var newID, newMachine string
	deliverLater := false
	if targetID != "" {
		newID, newMachine, _, err = host.ValidateTarget(ctx, oldID, targetID)
		if err != nil {
			return assistantwire.DirectionHandoffResponse{}, err
		}
		deliverLater = carry
	} else {
		startText := req.Prompt
		if strings.TrimSpace(startText) != "" && carry {
			startText = renderHandoffRecord(host.Lang(ctx), host.Location(ctx), handoff, startText, "")
		} else if carry {
			deliverLater = true
		}
		newID, newMachine, _, err = host.StartReplacement(ctx,
			cmp.Or(strings.TrimSpace(string(req.MachineID)), srcMachine),
			startText,
			strings.TrimSpace(req.Launcher),
			strings.TrimSpace(req.Model),
			strings.TrimSpace(req.Effort),
			strings.TrimSpace(req.Runtime),
			strings.TrimSpace(req.Channel),
		)
		if err != nil {
			return assistantwire.DirectionHandoffResponse{}, err
		}
	}
	if newID == "" || newID == oldID || newMachine == "" || targetID != "" && newID != targetID {
		return assistantwire.DirectionHandoffResponse{}, ErrHandoffConflict
	}
	if deliverLater {
		swap.pending, swap.book = &handoff, d
	}
	archiveOld := req.OldConversation != assistantwire.DirectionHandoffOldKeep
	dirName, project, archived, err := host.CommitSwap(ctx, oldID, srcMachine, newID, newMachine, now, archiveOld, swap)
	if err != nil {
		return assistantwire.DirectionHandoffResponse{}, err
	}
	transferCtx := context.WithoutCancel(ctx)
	transferred, err := host.TransferSupervision(transferCtx, oldID, newID, newMachine, now)
	if err != nil {
		host.Logf("assistant: direction handoff %s -> %s: transfer supervision: %v", oldID, newID, err)
	}
	host.FinishHandoff(transferCtx, oldID, newID)
	return assistantwire.DirectionHandoffResponse{
		OK:                true,
		OldConversationID: wireids.ConversationID(oldID),
		NewConversationID: wireids.ConversationID(newID),
		MachineID:         wireids.MachineID(newMachine),
		Carried:           carry && handoff.hasContent(),
		Archived:          archived,
		TransferredTodos:  transferred,
		DirectionName:     dirName,
		Project:           project,
	}, nil
}

// ConsumeForAgent prepends any pending direction handoff context for sid onto text once, then clears it.
// If the source conversation was deleted in the meantime, its verbatim turns are not replayed.
func (d *DirectionHandoff) ConsumeForAgent(ctx context.Context, host HandoffHost, sid, agent, text string) string {
	if sid == "" {
		return text
	}
	h, err := d.take(ctx, host.Store(), sid)
	if err != nil {
		host.Logf("assistant: clear direction handoff for %s: %v", sid, err)
		return text
	}
	if h.From == "" || host.ConversationAvailable(ctx, h.MachineID, h.From) != nil {
		return text
	}
	return renderHandoffRecord(host.Lang(ctx), host.Location(ctx), h, text, agent)
}

func (d *DirectionHandoff) take(ctx context.Context, st platform.Store, sid string) (handoffRecord, error) {
	if st == nil {
		return handoffRecord{}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var all Pending
	if _, err := st.Setting(ctx, DirectionHandoffsKey, &all); err != nil {
		return handoffRecord{}, err
	}
	h := all[sid]
	if h.From == "" {
		return handoffRecord{}, nil
	}
	delete(all, sid)
	return h, st.PutSetting(ctx, DirectionHandoffsKey, all)
}

func renderHandoffRecord(lang i18n.Lang, loc *time.Location, h handoffRecord, text, agent string) string {
	if loc == nil {
		loc = time.UTC
	}
	local := h.Until.In(loc)
	// assistant-direction_notes.handoff_until stores a Go time.Time.Format layout (reference time 2006-01-02 15:04).
	until := local.Format(i18n.T(lang, "assistant-direction_notes.handoff_until"))
	hp := prompts.DirectionHandoff{
		Language:      string(lang),
		FromID:        h.From,
		DirectionName: h.DirectionName,
		Until:         until,
		Summary:       h.Summary,
		Text:          text,
	}
	for _, t := range h.Recent {
		hp.Recent = append(hp.Recent, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			hp.Text = ""
			contextBlock := strings.TrimSpace(prompts.RenderDirectionHandoff(hp))
			return agentprompt.WithContext(agent, ordered, contextBlock)
		}
	}
	return prompts.RenderDirectionHandoff(hp)
}

// DirectionHandoffRoute registers POST /api/v1/assistant/directions/{id}/handoff.
func DirectionHandoffRoute(handle func(string, http.HandlerFunc), valid func(string) bool, run func(context.Context, string, assistantwire.DirectionHandoffRequest) (assistantwire.DirectionHandoffResponse, error)) {
	handle(assistantwire.RouteDirectionHandoff, func(writer http.ResponseWriter, req *http.Request) {
		if !requestrole.Full(req) || req.Header.Get(assistantwire.ExtensionHeader) != "" {
			apierr.Write(writer, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		id := strings.TrimSpace(req.PathValue("id"))
		if !valid(id) {
			apierr.Write(writer, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
			return
		}
		var in assistantwire.DirectionHandoffRequest
		if err := json.NewDecoder(http.MaxBytesReader(writer, req.Body, 1<<20)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(writer, http.StatusBadRequest, err)
			return
		}
		if target := strings.TrimSpace(string(in.TargetConversationID)); target != "" && !valid(target) {
			apierr.Write(writer, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
			return
		}
		out, err := run(req.Context(), id, in)
		if err != nil {
			writeHandoffError(writer, err)
			return
		}
		apierr.WriteJSON(writer, out)
	})
}

func writeHandoffError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrHandoffInvalid):
		apierr.Write(writer, http.StatusBadRequest, err)
	case errors.Is(err, ErrHandoffNotFound), errors.Is(err, ErrMissing):
		apierr.Write(writer, http.StatusNotFound, err)
	case errors.Is(err, ErrHandoffBusy):
		apierr.WriteCode(writer, http.StatusConflict, assistantwire.CodeConversationBusy, err)
	case errors.Is(err, ErrHandoffConflict):
		apierr.Write(writer, http.StatusConflict, err)
	case errors.Is(err, ErrRole), errors.Is(err, ErrStale), errors.Is(err, ErrArchived), errors.Is(err, ErrDeleted), errors.Is(err, settings.ErrProfileConflict):
		writeError(writer, err)
	default:
		apierr.Call(writer, err)
	}
}
