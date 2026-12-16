package inboxreconcile_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
)

// The response budget grows with the batch but stays within the model's lower and upper bounds.
func TestInboxGroupOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		fresh, candidates, want int
	}{
		{fresh: 1, candidates: 0, want: 1024},
		{fresh: 8, candidates: 2, want: 1440},
		{fresh: 100, candidates: 100, want: 4096},
		// The floor: a small batch, and a batch whose candidates are many still counts only the messages.
		{fresh: 0, candidates: 0, want: 1024},
		{fresh: 3, candidates: 0, want: 1024},
		{fresh: 2, candidates: 10, want: 1024},
		// Above the floor: 4 messages and 4 candidates → 256 + 192 + 640.
		{fresh: 4, candidates: 4, want: 1088},
		// min(fresh, candidates+3) tops out at the messages themselves.
		{fresh: 8, candidates: 100, want: 1920},
		// The ceiling.
		{fresh: 1000, candidates: 1000, want: 4096},
	} {
		if got := inboxreconcile.GroupOutputBudget(tc.fresh, tc.candidates); got != tc.want {
			t.Errorf("inboxreconcile.GroupOutputBudget(%d, %d) = %d, want %d", tc.fresh, tc.candidates, got, tc.want)
		}
	}
}
