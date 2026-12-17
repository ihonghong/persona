package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type preparationSpentKey struct{}

// StartContext returns ctx when non-nil, else context.Background().
func StartContext(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// PreparationSpent marks ctx with the time spent preparing a send once its caller deadline has passed,
// so a settings request that then fails reports preparation_timeout instead of an unreached stage.
func PreparationSpent(ctx context.Context, began time.Time) context.Context {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ctx
	}
	return context.WithValue(ctx, preparationSpentKey{}, time.Since(began))
}

// PreparationSpentOf returns the preparation duration recorded by PreparationSpent.
func PreparationSpentOf(ctx context.Context) (time.Duration, bool) {
	spent, ok := ctx.Value(preparationSpentKey{}).(time.Duration)
	return spent, ok
}

type preStartContextError struct {
	rpc   *rpc.Error
	cause error
}

func (e *preStartContextError) Error() string { return e.rpc.Message }

func (e *preStartContextError) Unwrap() []error { return []error{e.rpc, e.cause} }

// PreStartContextError returns a coded devicewire.CodeDeadline refusal when ctx has already ended
// before the assistant process starts or receives input, preserving delivered:"none" so callers can
// distinguish definite non-delivery from an uncertain in-flight deadline.
func PreStartContextError(ctx context.Context, began time.Time) error {
	if ctx == nil {
		return nil
	}
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		wait := max(0, time.Since(began)).Round(100 * time.Millisecond).String()
		msg := i18n.T(i18n.From(ctx), "node-assistant-start.preparation_timeout", i18n.Args{"wait": wait})
		return &preStartContextError{
			rpc: &rpc.Error{
				Code:    devicewire.CodeDeadline,
				Message: msg,
				Data:    json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`),
			},
			cause: context.DeadlineExceeded,
		}
	}
	return &preStartContextError{
		rpc: &rpc.Error{
			Code:    devicewire.CodeDeadline,
			Message: err.Error(),
			Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
		},
		cause: err,
	}
}
