package notifygate

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// parkWatchHitWindow is how long a real park-watch hit stays the authority for a notify_user call in the wake turn
// it opened. It matches the schedule/external-watch wake lifetime (schedule.RunWatchTimeout): the supervision digest
// can batch, queue behind another turn, or survive a restart, so the window is a round, not the seconds between the
// hit and the tool call.
const parkWatchHitWindow = 30 * time.Minute

// parkWatchHitStore is the narrow durable read the gate needs to recognize an owner-subscribed parked command or
// condition watch (the threshold alerts users configure on a to-do, e.g. "notify me when memory crosses 38 GiB").
// The root's production store (*db.DB through repositorystore.Store) implements it; tests inject a fake through the
// platform store. The gate never trusts the model's claim: the hit must be a persisted, bound watch row.
type parkWatchHitStore interface {
	RecentParkWatchHit(ctx context.Context, machine, session string, now time.Time, maxAge time.Duration) (bool, error)
}

// ownerSubscribedParkWatch reports whether (machine, session) is the origin or a linked agent conversation of an open
// to-do whose parked command/condition watch raised a hit wake within the live window. Internal non-owner callers
// (Inbox twin, dedicated background supervisor) are excluded exactly as internal scheduled tasks are.
func (c *Component) ownerSubscribedParkWatch(ctx context.Context, machine, session string, now time.Time) bool {
	if session == "" || c.IsInternalScheduleCaller(ctx, machine, session) {
		return false
	}
	store := c.host.Store()
	if store == nil {
		return false
	}
	hits, ok := store.(parkWatchHitStore)
	if !ok {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	hit, err := hits.RecentParkWatchHit(ctx, machine, session, now, parkWatchHitWindow)
	if err != nil {
		// Fail closed: a store outage must not promote an unverified notice, but the ordinary silent path still
		// records it in the notification log.
		c.host.Logf("assistant: verify park watch hit (%s/%s): %v", machine, textfmt.Short(session), err)
		return false
	}
	return hit
}
