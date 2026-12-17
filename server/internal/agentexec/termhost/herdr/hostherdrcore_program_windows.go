package herdr

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
)

// coreSendKeys sends keys. Native Claude can discard Enter received in the
// same input batch as a menu movement; wait for that movement's redraw before
// sending the next key.
func coreSendKeys(ctx context.Context, c *herdrcore.Client, pane string, keys ...string) error {
	if len(keys) < 2 || keys[len(keys)-1] != "enter" {
		return c.Keys(ctx, pane, keys...)
	}
	for i, key := range keys {
		moves := i+1 < len(keys) && (key == "down" || key == "up" || key == "tab" || key == "shift+tab")
		before := ""
		if moves {
			before, _ = c.Read(ctx, pane, 0)
		}
		if err := c.Keys(ctx, pane, key); err != nil {
			return err
		}
		if moves {
			changed, stop := context.WithTimeout(ctx, time.Second)
			tick := time.NewTicker(25 * time.Millisecond)
			for {
				text, err := c.Read(changed, pane, 0)
				if err != nil {
					tick.Stop()
					stop()
					return err
				}
				if text != before {
					break
				}
				select {
				case <-changed.Done():
				case <-tick.C:
					continue
				}
				tick.Stop()
				stop()
				return errors.New("Herdr App menu did not redraw after navigation; Enter was not sent")
			}
			tick.Stop()
			stop()
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
	return nil
}
