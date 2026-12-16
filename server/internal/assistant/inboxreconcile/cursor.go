package inboxreconcile

import (
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// HoldsLast reports whether the connector's cursor names the stored move.
func HoldsLast(last, alias, cursor string) bool {
	return last == cursor || cursor != "" && alias == cursor
}

// CanAliasLast reports whether a connector renamed the current move of an open row.
// A scoped recovery names exact moves, so it cannot rename a cursor outside its selection.
// A survivor can keep a member's timestamp after Undo or another merge.
func CanAliasLast(t connectorwire.InboxThing, last, alias string, updatedAt time.Time, scoped, merged bool) bool {
	return !scoped && !merged && t.Done == "" && t.LegacyLast != "" && last == t.LegacyLast &&
		t.Last != "" && !HoldsLast(last, alias, t.Last) && !t.At.IsZero() && !t.At.After(updatedAt)
}
