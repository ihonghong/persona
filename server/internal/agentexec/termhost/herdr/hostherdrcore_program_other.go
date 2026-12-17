//go:build !windows

package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdrcore"
)

// coreSendKeys passes the key names straight through on non-Windows.
func coreSendKeys(ctx context.Context, c *herdrcore.Client, pane string, keys ...string) error {
	return c.Keys(ctx, pane, keys...)
}
