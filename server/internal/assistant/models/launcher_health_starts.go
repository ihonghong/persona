package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// App starts count for launcher health (#1642). A start accepted before it runs
// settles on the machine's existing session feed, including with an older Hub.

// startFollowFor is how long a start seen starting is followed, and a failed one remembered as counted: longer than a
// start takes (node's startWait) and than the node lists a failed one (startFailedFor).
const startFollowFor = 20 * time.Minute

// startWatch is a start answered at once that the manager saw starting.
type startWatch struct {
	result   *assistantwire.AgentStartResult
	launcher string
	seen     time.Time
}

// countedStart is a failed start already counted, as kept with the records: when, by this manager's clock.
type countedStart struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

// StartEnded handles the old health notification as well as negotiated node
// results. Only the latter transfer model accounting from the Hub.
func (c *Component) StartEnded(ctx context.Context, r assistantwire.StartEnded) {
	if result := r.Result; result != nil {
		r.Launcher = cmp.Or(result.Launcher, r.Launcher)
		if strings.HasPrefix(r.Code, "work_") || r.Code == proto.CodeResumeUnknown || !c.claimStartReport(ctx, r) {
			return
		}
		if r.OK && result.Starting {
			// The terminal row may have arrived before the acknowledgement.
			// Check the local inventory after registering, without querying the node.
			if row, ok := c.host.NodeSession(r.MachineID, string(result.SessionID)); ok && !row.Starting {
				c.FollowStarts(ctx, assistantwire.DeviceSessions{MachineID: r.MachineID, Sessions: []proto.Session{row}})
			}
			return
		}
	}
	launcher := cmp.Or(r.Launcher, "claude")
	if !r.OK {
		c.recordStartFailure(ctx, r.MachineID, launcher, r.Error, startfailure.ObserveAppStart(r))
		return
	}
	if r.Started != nil {
		c.host.NameDesktopStart(r.MachineID, *r.Started)
	}
	c.RecordStartSuccess(ctx, r.MachineID, launcher)
	if r.Result != nil && r.SessionID == "" && r.Result.SessionID != "" {
		c.startModelUsed(ctx, r.MachineID, launcher, r.Result)
	}
}

// claimStartReport claims one dispatch before any effects. A resume or a refused start may have
// no new session ID, so a session alone cannot identify these notifications.
func (c *Component) claimStartReport(ctx context.Context, r assistantwire.StartEnded) bool {
	b, result, now := &c.health, r.Result, time.Now()
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if b.startReports == nil {
		b.startReports = make(map[assistantwire.AgentStartResultID]time.Time)
	}
	for id, at := range b.startReports {
		if now.Sub(at) > startFollowFor {
			delete(b.startReports, id)
		}
	}
	if _, seen := b.startReports[result.ID]; seen || result.ID == "" {
		return false
	}
	b.startReports[result.ID] = now
	if r.OK && result.Starting {
		c.HealthLoadLocked(ctx)
		key := [2]string{r.MachineID, string(result.SessionID)}
		if _, failed := b.Counted[key]; failed || result.SessionID == "" {
			return false
		}
		if b.Starting == nil {
			b.Starting = map[[2]string]startWatch{}
		}
		pending := *result
		b.Starting[key] = startWatch{result: &pending, launcher: r.Launcher, seen: now}
	}
	return true
}

// Keep the accepted ID the app sent. A gateway can rewrite the transcript
// model even when the launcher honored the pick. Only Instead.Model signals
// a rejected pick, in which case the session must identify its replacement.
func (c *Component) startModelUsed(ctx context.Context, machine, launcher string, r *assistantwire.AgentStartResult) {
	model := strings.TrimSpace(r.PickedModel)
	if model == "" {
		return
	}
	if r.Instead != nil && r.Instead.Model != "" {
		model = strings.TrimSpace(r.Model)
		if model == "" || model == strings.TrimSpace(r.Instead.Model) {
			return
		}
	} else if model != r.PlannedModel {
		return
	}
	// Looking up the launcher's own list must not block session publication.
	c.host.StartEventWrite(func() {
		c.ModelUsed(context.WithoutCancel(ctx), assistantwire.ModelUsed{MachineID: machine, Launcher: launcher, Model: model})
	})
}

// FollowStarts follows d's starts answered at once: one that was starting and is listed now without an error worked,
// one listed with start_error failed, counted once while the node lists it. Which ones were counted is kept with the
// records, so a restart does not count them again (a start that worked since would be marked broken anew); the
// failure's updated_at is not compared with anything, being the node's clock.
func (c *Component) FollowStarts(ctx context.Context, d assistantwire.DeviceSessions) {
	var worked []startWatch
	var failed []*proto.Session
	now := time.Now()
	// started: whether each followed start's last row says it started (neither starting nor failed). Only followed
	// ones are looked up below, and the last row of a session id is the one that left it followed or not, so the
	// rest of the list is not copied.
	var started map[string]*proto.Session
	b := &c.health
	b.Mu.Lock()
	if b.Starting == nil {
		b.Starting = map[[2]string]startWatch{}
	}
	for i := range d.Sessions {
		sess := &d.Sessions[i]
		key := [2]string{d.MachineID, sess.SessionID}
		switch {
		case sess.Starting && sess.PendingSwitch != nil:
			// A running Agent moving to another launcher (node/launcher_switch.go), listed as starting meanwhile on the
			// launcher it moves to: not followed. The row listed after it may run on either launcher (back on its own
			// one when the new one did not come up: a start of the own launcher that worked, but not of the one this
			// row names), so it says nothing of the new launcher's starts; the switch's outcome goes to the message
			// that carried it out.
		case sess.Starting:
			if _, ok := b.Starting[key]; !ok {
				b.Starting[key] = startWatch{launcher: cmp.Or(sess.Launcher, "claude"), seen: now}
			}
		case sess.StartError != "" || sess.StartErrorCode != "":
			watch := b.Starting[key]
			delete(b.Starting, key)
			if len(failed) == 0 {
				c.HealthLoadLocked(ctx) // what was counted before a restart
			}
			if b.Counted == nil {
				b.Counted = map[[2]string]time.Time{}
			}
			if _, done := b.Counted[key]; !done {
				b.Counted[key] = now
				if sess.Launcher == "" && watch.result != nil {
					row := *sess
					row.Launcher = watch.launcher
					sess = &row
				}
				failed = append(failed, sess)
			}
		}
		if _, followed := b.Starting[key]; followed {
			if started == nil {
				started = map[string]*proto.Session{}
			}
			started[sess.SessionID] = sess
		}
	}
	for key, w := range b.Starting {
		if key[0] != d.MachineID {
			continue
		}
		row := started[key[1]]
		switch {
		case row != nil && !row.Starting:
			if w.result != nil {
				w.launcher = cmp.Or(row.Launcher, w.launcher)
				w.result.Model = cmp.Or(row.Model, w.result.Model)
			}
			worked = append(worked, w)
			delete(b.Starting, key)
		case now.Sub(w.seen) > startFollowFor:
			delete(b.Starting, key)
		}
	}
	for key, at := range b.Counted {
		if now.Sub(at) > startFollowFor {
			delete(b.Counted, key)
		}
	}
	if len(failed) > 0 {
		c.healthSaveLocked(ctx) // counted, even when the failure says nothing of the launcher (recordStartFailure)
	}
	b.Mu.Unlock()
	for _, w := range worked {
		c.RecordStartSuccess(ctx, d.MachineID, w.launcher)
		if w.result != nil {
			c.startModelUsed(ctx, d.MachineID, w.launcher, w.result)
		}
	}
	for _, sess := range failed {
		c.recordStartFailure(ctx, d.MachineID, cmp.Or(sess.Launcher, "claude"), sess.StartError, startfailure.Observe(nil, sess, ""))
	}
}

// SessionStartErr is a failed start's error as the node answered it: coded when it was a refusal (node/starting.go).
func SessionStartErr(sess proto.Session) error {
	e := &rpc.Error{Code: sess.StartErrorCode, Message: sess.StartError}
	if len(sess.StartErrorArgs) > 0 {
		data := make(map[string]any, len(sess.StartErrorArgs))
		for k, v := range sess.StartErrorArgs {
			data[k] = v
		}
		e.Data, _ = json.Marshal(data)
	}
	return e
}

// CodedStartRefusal is err's code and text details when it is a coded refusal the hub words itself (apierr.Sentence): a
// failed task's error_code and error_args. Stalled starts also keep their code, with the node's existing message.
func CodedStartRefusal(err error) (string, map[string]string) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeAgentStartStalled && re.Code != proto.CodeCheckoutDirty && apierr.Sentence(i18n.Default, re.Code, nil) == "" {
		return "", nil
	}
	var data map[string]any
	_ = json.Unmarshal(re.Data, &data)
	args := map[string]string{}
	for k, v := range data {
		if str, ok := v.(string); ok && k != "delivered" {
			args[k] = str
		}
	}
	if len(args) == 0 {
		args = nil
	}
	return re.Code, args
}
