package connectorwire

import "context"

type groupReadKey struct{}

// WithGroupRead requires a positive group check for this call even when
// the provider's installation-wide direct chat switch is off.
func WithGroupRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, groupReadKey{}, true)
}
func GroupRead(ctx context.Context) bool { v, _ := ctx.Value(groupReadKey{}).(bool); return v }
