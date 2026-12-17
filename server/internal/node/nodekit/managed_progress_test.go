package nodekit

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedProgress(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("east", 3600))
	at := func(s int) time.Time {
		if s == 0 {
			return time.Time{}
		}
		return base.Add(time.Duration(s) * time.Second)
	}
	for _, tc := range []struct {
		name                                  string
		active, text, exchange, tool, updated int
		show                                  bool
	}{
		{"tool between messages", 1, 1, 7, 7, 7, true},
		{"child event after call and result", 10, 1, 8, 7, 10, true},
		{"no parent text before stop reason", 10, 0, 8, 7, 10, true},
		{"parent text ahead of process clock", 1, 12, 8, 7, 12, false},
		{"result after fresh parent text", 10, 9, 11, 7, 11, false},
		{"tool after parent text", 15, 9, 12, 11, 15, true},
		{"equal timestamps", 9, 9, 9, 9, 9, true},
		{"no tool timestamp", 9, 0, 10, 0, 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := proto.Session{UpdatedAt: at(tc.active).UTC(), Status: proto.StatusWorking}
			show := ApplyManagedProgress(&s, at(tc.text), at(tc.exchange), at(tc.tool))
			got := s.UpdatedAt
			if got != at(tc.updated).UTC() || show != tc.show || s.Status != proto.StatusWorking {
				t.Fatalf("got %v, show %t; want %v, show %t", got, show, at(tc.updated).UTC(), tc.show)
			}
		})
	}
}
