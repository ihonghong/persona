package inboxreconcile_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestHoldsLast(t *testing.T) {
	for _, tc := range []struct {
		last, alias, incoming string
		want                  bool
	}{
		{last: "legacy", alias: "built-in", incoming: "legacy", want: true},
		{last: "legacy", alias: "built-in", incoming: "built-in", want: true},
		{last: "legacy", alias: "built-in", incoming: "unrelated"},
		{last: "legacy"},
		{want: true}, // Keep the existing equality semantics of an empty stored Last.
	} {
		if got := inboxreconcile.HoldsLast(tc.last, tc.alias, tc.incoming); got != tc.want {
			t.Errorf("HoldsLast(%q, %q, %q) = %v, want %v", tc.last, tc.alias, tc.incoming, got, tc.want)
		}
	}
}

func TestCanAliasLast(t *testing.T) {
	at := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	thing := connectorwire.InboxThing{At: at, Last: "built-in", LegacyLast: "legacy"}
	for _, tc := range []struct {
		name   string
		adjust func(*connectorwire.InboxThing)
		alias  string
		scoped bool
		merged bool
		want   bool
	}{
		{name: "same time", want: true},
		{name: "older timestamp", adjust: func(v *connectorwire.InboxThing) { v.At = at.Add(-time.Second) }, want: true},
		{name: "newer activity", adjust: func(v *connectorwire.InboxThing) { v.At = at.Add(time.Second) }},
		{name: "missing timestamp", adjust: func(v *connectorwire.InboxThing) { v.At = time.Time{} }},
		{name: "missing legacy cursor", adjust: func(v *connectorwire.InboxThing) { v.LegacyLast = "" }},
		{name: "other legacy cursor", adjust: func(v *connectorwire.InboxThing) { v.LegacyLast = "another move" }},
		{name: "missing cursor", adjust: func(v *connectorwire.InboxThing) { v.Last = "" }},
		{name: "same cursor", adjust: func(v *connectorwire.InboxThing) { v.Last = v.LegacyLast }},
		{name: "existing alias", alias: "built-in"},
		{name: "filed by the source", adjust: func(v *connectorwire.InboxThing) { v.Done = "over" }},
		{name: "scoped read", scoped: true},
		{name: "merged history", merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incoming := thing
			if tc.adjust != nil {
				tc.adjust(&incoming)
			}
			if got := inboxreconcile.CanAliasLast(incoming, "legacy", tc.alias, at, tc.scoped, tc.merged); got != tc.want {
				t.Errorf("CanAliasLast = %v, want %v", got, tc.want)
			}
		})
	}
}
