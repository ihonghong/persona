package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	maxAcceptVerificationItems = 50
	maxAcceptVerificationBody  = 64 << 10
)

// acceptVerificationItem is one task the owner's Accept all press covers (#21863): the to-do and the acceptance round
// the tray showed for it ("" for a verification that has no round yet, which the tray passes with a plain close).
type acceptVerificationItem struct {
	TodoID  string `json:"todo_id"`
	AskedAt string `json:"asked_at,omitempty"`
}

// acceptVerificationsRequest is the body of POST /api/v1/todos/accept-verifications (#21863). Conversation names the
// conversation whose tray was pressed; only the main conversation may send it.
type acceptVerificationsRequest struct {
	Conversation string                   `json:"conversation"`
	Items        []acceptVerificationItem `json:"items"`
}

// acceptVerificationResult is one item's outcome. Result is accepted (this press verified it), handled (its round
// was already over: someone verified it first), skipped (not a plain verification any more, or one the owner must
// accept on its own: Code says why) or failed (nothing taken; the tray keeps it).
type acceptVerificationResult struct {
	TodoID string `json:"todo_id"`
	Result string `json:"result"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// acceptVerificationsResponse is the answer of POST /api/v1/todos/accept-verifications: every item's result in the
// order sent, and their counts.
type acceptVerificationsResponse struct {
	Results  []acceptVerificationResult `json:"results"`
	Accepted int                        `json:"accepted"`
	Handled  int                        `json:"handled"`
	Skipped  int                        `json:"skipped"`
	Failed   int                        `json:"failed"`
}

const (
	acceptVerificationAccepted = "accepted"
	acceptVerificationHandled  = "handled"
	acceptVerificationSkipped  = "skipped"
	acceptVerificationFailed   = "failed"
)

// Why an item is skipped. Each is a reason the batch leaves the task for the owner to look at on its own; nothing
// about it was changed.
const (
	skipNotVerification = "not_verification" // no longer a task waiting only on the owner's optional verification
	skipRoundChanged    = "round_changed"    // its round is not the one the tray showed
	skipActiveWork      = "active_work"      // an Agent of it still works: the single Accept asks a confirmation first
	skipOwnerApproval   = "owner_approval"   // its delivery waits on the owner's approval (a send, a merge, a spend)
	skipDismissed       = "dismissed"        // the owner said Don't handle for this round
)

// errVerificationSkipped carries a skip code out of acceptOneVerification.
type errVerificationSkipped struct{ code string }

func (e *errVerificationSkipped) Error() string { return "skipped: " + e.code }

func skipVerification(code string) error { return &errVerificationSkipped{code: code} }

// todoAcceptVerificationsRoute registers POST /api/v1/todos/accept-verifications (#21863): Accept all in the main
// conversation's To verify tray. The hub, not the app, decides what one press may accept: every item is checked again
// here, and only a task whose latest review waits on the owner's optional check (user_check) with a plain verification
// round, the round the tray showed, is accepted. Decisions, questions, "cannot be done" conclusions, deliveries that wait
// on the owner's approval, tasks an Agent still works on and rounds the owner dismissed are skipped, never answered.
// 403 for a read-only role or a conversation other than the main one; 400 for a malformed body. Each item goes through
// the same acceptance as its own Accept button, so pressing again takes nothing twice (handled).
func (s *Service) todoAcceptVerificationsRoute() {
	taskRoutesOf(s).HandleWave0S1("POST /api/v1/todos/accept-verifications", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change todos"))
			return
		}
		ctx := r.Context()
		if err := s.ensureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		var in acceptVerificationsRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAcceptVerificationBody)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		main := strings.TrimSpace(s.settings(ctx).Main)
		if main == "" || strings.TrimSpace(in.Conversation) != main {
			apierr.WriteCode(w, http.StatusForbidden, "not_main_conversation", errors.New("accept all is only for the main conversation"))
			return
		}
		items, err := validateAcceptVerificationItems(in.Items)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, s.acceptVerifications(ctx, items))
	})
}

func validateAcceptVerificationItems(raw []acceptVerificationItem) ([]acceptVerificationItem, error) {
	if len(raw) == 0 || len(raw) > maxAcceptVerificationItems {
		return nil, fmt.Errorf("items must contain between 1 and %d tasks", maxAcceptVerificationItems)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]acceptVerificationItem, 0, len(raw))
	for i, it := range raw {
		it.TodoID, it.AskedAt = strings.TrimSpace(it.TodoID), strings.TrimSpace(it.AskedAt)
		if it.TodoID == "" {
			return nil, fmt.Errorf("items[%d]: todo_id cannot be empty", i)
		}
		if seen[it.TodoID] {
			return nil, fmt.Errorf("items[%d]: duplicate todo_id %q", i, it.TodoID)
		}
		if it.AskedAt != "" {
			if _, err := time.Parse(timeKeyLayout, it.AskedAt); err != nil {
				return nil, fmt.Errorf("items[%d]: asked_at is not a time", i)
			}
		}
		seen[it.TodoID] = true
		out = append(out, it)
	}
	return out, nil
}

// acceptVerifications accepts items one after another, each on its own: one that fails or is skipped leaves the
// others as they are.
func (s *Service) acceptVerifications(ctx context.Context, items []acceptVerificationItem) acceptVerificationsResponse {
	out := acceptVerificationsResponse{Results: make([]acceptVerificationResult, 0, len(items))}
	l := s.models().RequestCtxLang(ctx)
	for _, it := range items {
		res := acceptVerificationResult{TodoID: it.TodoID}
		taken, err := s.acceptOneVerification(ctx, it)
		var skip *errVerificationSkipped
		switch {
		case errors.As(err, &skip):
			res.Result, res.Code = acceptVerificationSkipped, skip.code
			out.Skipped++
		case err != nil:
			res.Result, res.Code = acceptVerificationFailed, acceptVerificationErrCode(err)
			res.Error = clip(oneLine(i18n.Localize(err, l)), 200)
			out.Failed++
		case !taken:
			res.Result = acceptVerificationHandled
			out.Handled++
		default:
			res.Result = acceptVerificationAccepted
			out.Accepted++
		}
		out.Results = append(out.Results, res)
	}
	return out
}

func acceptVerificationErrCode(err error) string {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		return "not_found"
	case errors.Is(err, errAcceptStore):
		return "todo_accept_store_unavailable"
	case errors.Is(err, db.ErrTodoStateConflict):
		return "todo_accept_round_changed"
	case errors.Is(err, db.ErrTodoDeliveryChanged), errors.Is(err, db.ErrTodoRepositoryRevision):
		return "todo_accept_delivery_changed"
	case isInvestigationGuardError(err), errors.Is(err, errOutsideDecisionPending):
		return "investigation_findings_pending"
	case errors.Is(err, errCloseNotConfirmed):
		return "todo_close_not_confirmed"
	}
	return "accept_not_taken"
}

// acceptOneVerification accepts one task when it still is a plain verification in the round the tray showed. taken
// is false when that round was already over (someone accepted it first).
func (s *Service) acceptOneVerification(ctx context.Context, it acceptVerificationItem) (bool, error) {
	t, ok := s.todoNow(it.TodoID)
	if !ok {
		return false, db.ErrTodoNotFound
	}
	if t.DoneAt != nil {
		return false, nil
	}
	if reason := verificationIneligible(t); reason != "" {
		return false, skipVerification(reason)
	}
	if dismissed, err := s.decisionDismissed(ctx, t); err != nil {
		return false, errAcceptStore
	} else if dismissed {
		return false, skipVerification(skipDismissed)
	}
	// The single Accept asks a one-time confirmation for a task an Agent still works on; one press for many never
	// answers that for the owner.
	if s.taskCloseWorkSnapshot(t, time.Now()) != nil {
		return false, skipVerification(skipActiveWork)
	}
	a, readable, found := s.askCopyReadable(t.ID)
	if !readable {
		return false, errAcceptStore
	}
	if !found {
		// A verification no round was raised for (#16002): the tray's Pass closes it as the to-do's own Done does.
		if it.AskedAt != "" {
			return false, skipVerification(skipRoundChanged)
		}
		done := true
		if _, err := s.editTodo(withoutCompositeOneShot(ctx), t.ID, db.TodoEdit{Done: &done}); err != nil {
			return false, err
		}
		return true, nil
	}
	if decideAsk(&a) || a.Conclusion && a.Outcome != "" && a.Outcome != outcomeDone {
		return false, skipVerification(skipNotVerification)
	}
	if !a.AcceptedAt.IsZero() {
		return false, nil
	}
	at, err := time.Parse(timeKeyLayout, it.AskedAt)
	if it.AskedAt == "" || err != nil || !a.AskedAt.Equal(at) || acceptAskStale(&a, t) {
		return false, skipVerification(skipRoundChanged)
	}
	res, err := s.acceptReviewRound(ctx, t.ID, it.AskedAt)
	if err != nil {
		return false, err
	}
	return res.taken, nil
}

// verificationIneligible says why t is no plain verification Accept all may take, or "" when it is one: its latest
// review accepted the work and leaves only the owner's optional check (user_check), and nothing about it waits on the
// owner's approval.
func verificationIneligible(t Todo) string {
	if t.Supervision == nil || t.Supervision.state(t) != reviewUserCheck || !userCheckAsked(t) {
		return skipNotVerification
	}
	if d := t.Delivery; d.held() && d.Unblock == unblockUser {
		return skipOwnerApproval
	}
	return ""
}
