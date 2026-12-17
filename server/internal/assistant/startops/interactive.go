package startops

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type InteractiveStore interface {
	EnqueueAssistantTurn(context.Context, db.AssistantTurn) (*db.AssistantTurn, error)
	AssistantTurn(context.Context, string) (*db.AssistantTurn, error)
	ClaimAssistantTurn(context.Context) (*db.AssistantTurn, error)
	SettleAssistantTurn(context.Context, db.AssistantTurn, string, json.RawMessage, time.Duration) error
	RecoverAssistantTurns(context.Context, time.Time, time.Time) error
}

const (
	interactiveTurnStale     = 4 * time.Minute
	interactiveTurnRetention = 7 * 24 * time.Hour
)

func WakeInteractiveTurns(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func RunInteractiveTurns(ctx context.Context, store func() InteractiveStore, wake <-chan struct{}, run func(context.Context, InteractiveStore, db.AssistantTurn), logf func(string, ...any)) {
	// Keep the number of simultaneous cold starts bounded without making one
	// slow launcher stop unrelated turns from reaching their computers.
	for range 2 {
		go interactiveTurnWorker(ctx, store, wake, run, logf)
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		if st := store(); st != nil {
			bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
			now := time.Now()
			if err := st.RecoverAssistantTurns(bounded, now.Add(-interactiveTurnStale), now.Add(-interactiveTurnRetention)); err != nil {
				logf("assistant turns: recover queue: %v", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func interactiveTurnWorker(ctx context.Context, store func() InteractiveStore, wake <-chan struct{}, run func(context.Context, InteractiveStore, db.AssistantTurn), logf func(string, ...any)) {
	// The timer also covers rows enqueued just before a manager restart and
	// wakes the second worker when both admission signals merged into one.
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if st := store(); st != nil {
			claim, cancel := context.WithTimeout(ctx, 5*time.Second)
			row, err := st.ClaimAssistantTurn(claim)
			cancel()
			if err != nil {
				logf("assistant turns: claim: %v", err)
			} else if row != nil {
				run(ctx, st, *row)
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-tick.C:
		}
	}
}

// AdmitTurn acknowledges durable admission only. A replay returns the queue's
// existing state even if the worker has already finished.
func AdmitTurn(w http.ResponseWriter, r *http.Request, st InteractiveStore, turn db.AssistantTurn, wake chan<- struct{}, timing func(string, string, time.Time, error), reply func(http.ResponseWriter, *db.AssistantTurn, int)) {
	turn.ID = strings.ToLower(turn.ID)
	if !validTurnID(turn.ID) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
		return
	}
	turn.DeviceID = sanitizeDeviceID(r.Header.Get(assistantwire.DeviceIDHeader))
	started := time.Now()
	row, err := st.EnqueueAssistantTurn(r.Context(), turn)
	timing("admit", "", started, err)
	if err != nil || row == nil {
		// A lost database reply cannot prove the insertion never committed.
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, "assistant_in_doubt", i18n.Err("http-status.unavailable"))
		body["delivered"] = "unknown"
		apierr.WriteBody(w, http.StatusServiceUnavailable, body)
		return
	}
	if row.DeviceID != turn.DeviceID || row.Digest != turn.Digest {
		apierr.WriteCode(w, http.StatusConflict, "op_id_reused", i18n.Err("http-status.conflict"))
		return
	}
	reply(w, row, http.StatusAccepted)
	WakeInteractiveTurns(wake)
}

func validTurnID(id string) bool {
	return uuidPattern.MatchString(id) && '1' <= id[14] && id[14] <= '8' && strings.ContainsRune("89ab", rune(id[19]))
}

func ReadTurn(w http.ResponseWriter, r *http.Request, st InteractiveStore, reply func(http.ResponseWriter, *db.AssistantTurn, int)) {
	id := strings.ToLower(r.PathValue("id"))
	if st == nil || !requestrole.Full(r) || !validTurnID(id) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	row, err := st.AssistantTurn(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if row == nil || row.DeviceID != sanitizeDeviceID(r.Header.Get(assistantwire.DeviceIDHeader)) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	reply(w, row, http.StatusOK)
}

// TurnReceiptTarget reads only the existing destination. Polling a receipt should
// not decode the prompt or images, or invent an ID for a new conversation.
func TurnReceiptTarget(row *db.AssistantTurn) *assistantwire.SessionRef {
	var input struct {
		Workspace *struct {
			Root assistantwire.SessionRef `json:"root"`
		} `json:"workspace"`
		Handoff *struct {
			Session *assistantwire.SessionRef `json:"session"`
		} `json:"handoff"`
	}
	if len(row.Input) == 0 || json.Unmarshal(row.Input, &input) != nil {
		return nil
	}
	if input.Workspace != nil {
		return &input.Workspace.Root
	}
	if row.State == "queued" && input.Handoff != nil {
		return input.Handoff.Session
	}
	return nil
}

// Only retry the receipt write. A lost acknowledgement never re-enters the launcher.
func SettleTurn(ctx context.Context, st InteractiveStore, row db.AssistantTurn, state string, raw []byte, delay time.Duration) error {
	var err error
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	for range 2 {
		err = st.SettleAssistantTurn(write, row, state, raw, delay)
		if err == nil || write.Err() != nil {
			break
		}
	}
	return err
}

// TurnFailure uses the same delivery evidence as synchronous starts. Unlike
// those starts, a turn has no start operation to probe or release for a retry.
func (a *Attempt) TurnFailure(err error) string {
	switch a.failureDecision(err) {
	case query, observe:
		return "unknown"
	default:
		return "failed"
	}
}
