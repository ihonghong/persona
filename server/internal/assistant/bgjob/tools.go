package bgjob

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type options struct {
	Title    *string         `json:"title"`
	TodoID   *wireids.TodoID `json:"todo_id"`
	Poll     *int            `json:"poll_interval_sec"`
	Step     *int            `json:"step_timeout_sec"`
	Rest     *int            `json:"max_rest_sec"`
	Escalate *int            `json:"escalate_after_sec"`
	Require  *bool           `json:"require_cursor_move"`
	Shadow   *bool           `json:"shadow"`
	Enabled  *bool           `json:"enabled"`
}
type registration struct {
	options
	Kind   string      `json:"probe_kind"`
	Target string      `json:"probe_target"`
	Spec   w.ProbeSpec `json:"probe_spec"`
}

var errInvalid = errors.New("invalid_job_parameters")
var errDenied = errors.New("supervisor_required")

func decode(raw json.RawMessage, out any) error {
	if !json.Valid(raw) || len(raw) > 4096 {
		return errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(out) != nil {
		return errInvalid
	}
	return nil
}
func (o options) apply(j *w.Job) error {
	if o.Title != nil {
		j.Title = strings.TrimSpace(*o.Title)
	}
	if o.TodoID != nil {
		j.TodoID = *o.TodoID
	}
	if o.Shadow != nil {
		j.Shadow = *o.Shadow
	}
	if o.Enabled != nil {
		j.Enabled = *o.Enabled
	}
	if o.Require != nil {
		j.RequireCursorMove = *o.Require
	}
	if o.Poll != nil {
		j.PollIntervalSec = *o.Poll
	}
	if o.Step != nil {
		j.StepTimeoutSec = *o.Step
	}
	if o.Rest != nil {
		j.MaxRestSec = *o.Rest
	}
	if o.Escalate != nil {
		j.EscalateAfterSec = *o.Escalate
	}
	if j.Title == "" || len(j.Title) > 256 || len(j.TodoID) > 128 || j.PollIntervalSec < 30 || j.PollIntervalSec > 900 || j.StepTimeoutSec < 60 || j.StepTimeoutSec > 86400 || j.MaxRestSec < 300 || j.MaxRestSec > 604800 || j.EscalateAfterSec < 300 || j.EscalateAfterSec > 86400 {
		return errInvalid
	}
	j.NextPollAt = j.UpdatedAt
	return nil
}

func (m Module) call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	c := m.host.JobCaller(ctx)
	write := name != "bgjob_status"
	if c.Session == "" || c.Guest || (!c.Main && !c.Leader) || write && (!c.Trusted || c.Tainted) {
		return "", errDenied
	}
	st := m.host.JobStore()
	if st == nil || write && (!m.host.JobReady(ctx) || st.SupervisedJobsWritable(ctx) != nil) {
		return "", errUnavailable
	}
	now := time.Now().UTC()
	var j w.Job
	if name == "bgjob_register" {
		var a registration
		if decode(args, &a) != nil {
			return "", errInvalid
		}
		var id [6]byte
		if _, err := rand.Read(id[:]); err != nil {
			return "", err
		}
		j = w.Job{ID: w.JobID("bgj_" + hex.EncodeToString(id[:])), SupervisorID: c.Session, ProbeKind: a.Kind, ProbeTarget: a.Target, ProbeSpec: a.Spec,
			PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800, RequireCursorMove: true, Enabled: true, ObservedState: w.StateUnknown, AlertState: "healthy", CreatedAt: now, UpdatedAt: now}
		if err := a.apply(&j); err != nil {
			return "", err
		}
		if err := m.validateProbe(ctx, c, a); err != nil {
			return "", err
		}
	} else {
		var ref struct {
			ID w.JobID `json:"job_id"`
		}
		if len(args) > 4096 || json.Unmarshal(args, &ref) != nil {
			return "", errInvalid
		}
		if !write {
			if decode(args, &ref) != nil || bytes.Equal(bytes.TrimSpace(args), []byte("null")) {
				return "", errInvalid
			}
			if ref.ID == "" {
				jobs, err := st.SupervisorJobs(ctx, c.Session)
				if err != nil {
					return "", errUnavailable
				}
				data, err := json.Marshal(jobs)
				return string(data), err
			}
		}
		if ref.ID == "" {
			return "", errInvalid
		}
		var err error
		j, err = st.SupervisedJob(ctx, ref.ID)
		if err != nil || j.SupervisorID != c.Session {
			return "", errors.New("job_not_found")
		}
		if write {
			j.UpdatedAt = now
		}
		switch name {
		case "bgjob_status": // Already validated before the inventory lookup.
		case "bgjob_update":
			var a struct {
				options
				ID w.JobID `json:"job_id"`
			}
			if decode(args, &a) != nil || a.apply(&j) != nil {
				return "", errInvalid
			}
		case "bgjob_ack":
			var a struct {
				ID    w.JobID    `json:"job_id"`
				Until *time.Time `json:"until"`
				Note  string     `json:"note"`
				Seq   *int       `json:"incident_seq"`
			}
			if decode(args, &a) != nil || j.IncidentOpenedAt == nil || a.Seq != nil && *a.Seq != j.IncidentSeq {
				return "", errors.New("incident_not_current")
			}
			if a.Until != nil && (!a.Until.After(now) || a.Until.After(now.Add(24*time.Hour))) {
				return "", errInvalid
			}
			j.AckedAt, j.AckUntil, j.AckNote = &now, a.Until, a.Note
			if a.Until != nil && a.Until.Before(j.NextPollAt) {
				j.NextPollAt = *a.Until
			}
		default:
			return "", errInvalid
		}
	}
	if write {
		j = modeladapt.Registration(j)
		if j.Title == "" {
			return "", errInvalid
		}
		if err := st.SaveSupervisedJob(ctx, j); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				return "", errors.New("job_already_registered")
			}
			return "", errors.New("job_write_failed: refresh status and retry")
		}
		j.Revision++
	}
	b, err := json.Marshal(j)
	return string(b), err
}
