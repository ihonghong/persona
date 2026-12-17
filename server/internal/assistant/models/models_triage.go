package models

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ResolveModelEdit resolves a proposed single-record write and checks its effect on screening. The caller holds
// the model lock through validation and any write.
func (c *Component) ResolveModelEdit(ctx context.Context, p ModelPurpose, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	live := c.modelEvaluator(WithSettingsMemo(ctx))
	result, err := live.evaluate(p, &ModelRecord{Binding: b}, nil)
	if err != nil {
		return result.effective, err
	}
	switch {
	case screeningPurpose(p.ID):
		err = c.requireUsableTriage(live.ctx, result.effective)
	case p.ID == "kb":
		next := live
		next.overlay = map[string]assistantwire.ModelBinding{p.ID: b}
		err = next.checkFinalTriage(live, false)
	}
	return result.effective, err
}

// screeningPurpose says whether purpose id's model is the one the plugins that need screening use (requireUsableTriage):
// Sorting's, and that of its operations that can't be switched off, single items and external routing
// (triage_operations.go), which run on it unless the owner gave them a model of their own.
func screeningPurpose(id string) bool {
	return id == "inbox.triage" || TriageOperation(id) && !assistantwire.PurposeCanDisable(id)
}

// requireUsableScreening is requireUsableTriage for screening use id (screeningPurpose) as it would resolve after the
// change next holds.
func (next modelEvaluator) requireUsableScreening(id string) error {
	binding, err := next.resolve(id, nil)
	if err != nil {
		return err
	}
	return next.c.requireUsableTriage(next.ctx, binding)
}

func (next modelEvaluator) checkProfileTriage(live modelEvaluator, launcherEdits bool) error {
	_, editsKB := next.overlay["kb"]
	b, editsTriage := next.overlay["inbox.triage"]
	if !editsKB && !editsTriage && !launcherEdits {
		return nil
	}
	if editsTriage {
		record, err := live.record("inbox.triage")
		if err != nil {
			return err
		}
		b.ConfigDir = record.Binding.ConfigDir
		editsTriage = record.Binding != b
	}
	return next.checkFinalTriage(live, editsTriage)
}

func (next modelEvaluator) checkFinalTriage(live modelEvaluator, editsTriage bool) error {
	binding, err := next.resolve("inbox.triage", nil)
	if err != nil {
		return err
	}
	if !editsTriage {
		before, err := live.resolve("inbox.triage", nil)
		if err != nil {
			return err
		}
		if before == binding {
			// A profile can change the model or effort on the same connection without touching a purpose record.
			a, oldErr := live.c.apiConfig(live.ctx, before, false)
			b, newErr := next.c.apiConfig(next.ctx, binding, false)
			if (oldErr == nil) == (newErr == nil) && reflect.DeepEqual(a, b) {
				return nil
			}
		}
	}
	return next.c.requireUsableTriage(next.ctx, binding)
}

type triageWriteError struct {
	cause   error
	plugins []string
}

func (e *triageWriteError) Error() string { return e.cause.Error() }
func (e *triageWriteError) Unwrap() error { return e.cause }

// requireUsableTriage protects plugins that need screening. If the plugin inventory is unavailable the write waits
// for a later request, when the manager can determine whether it would break those plugins.
func (c *Component) requireUsableTriage(ctx context.Context, binding assistantwire.ModelBinding) error {
	// This is a write check, even when its model evaluation uses the catalog's saved launcher snapshot.
	config, err := c.apiConfig(ctx, binding, true)
	if err == nil && config.Configured() {
		return nil
	}
	var res struct {
		Names []string `json:"names"`
	}
	if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsNeedTriage, map[string]any{}, &res); err != nil {
		return &triageWriteError{cause: err}
	}
	if len(res.Names) == 0 {
		return nil
	}
	l := c.RequestCtxLang(ctx)
	return &triageWriteError{plugins: res.Names, cause: i18n.Err("assistant-models.triage_in_use",
		i18n.Args{"names": strings.Join(res.Names, i18n.T(l, "assistant-models.list_separator"))})}
}

func (c *Component) writeTriageError(ctx context.Context, w http.ResponseWriter, err error) bool {
	var refusal *triageWriteError
	if !errors.As(err, &refusal) {
		return false
	}
	if len(refusal.plugins) == 0 {
		apierr.Write(w, http.StatusServiceUnavailable, refusal.cause)
	} else {
		apierr.WriteBody(w, http.StatusUnprocessableEntity, map[string]any{
			"code": assistantwire.ModelResetReasonTriageModelInUse, "plugins": refusal.plugins,
			"error": i18n.Localize(refusal.cause, c.RequestCtxLang(ctx)),
		})
	}
	return true
}
