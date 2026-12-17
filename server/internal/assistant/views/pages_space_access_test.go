package views

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type pageSpaceHost struct{ *pagesHost }

func (pageSpaceHost) SameMachine(a, b string) bool { return a == b }
func (pageSpaceHost) DenyMainRead(_ context.Context, space string) bool {
	return space == "health"
}
func (pageSpaceHost) ConversationSpace(_ context.Context, id string) (string, bool) {
	switch id {
	case "conv-1":
		return "health", true
	case "conv-2":
		return "travel", true
	default:
		return "unrecognized", false
	}
}

func TestDashboardSpaceReadAccess(t *testing.T) {
	_, host, database := pagesTestService(t)
	s := New(pageSpaceHost{host})
	store, _ := s.PageStore()
	ctx := t.Context()
	at := time.Now().Add(-time.Hour)
	health := keptPage(t, database, "Morning run", "conv-1", at, false)
	travel := keptPage(t, database, "Trip notes", "conv-2", at, false)
	unknown := keptPage(t, database, "Other notes", "conv-3", at, false)
	main := PageCaller{machine: "server", session: "main-1", main: true}

	raw, err := s.pageList(ctx, store, main)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Pages    []pageEntry
		ReadOnly []pageEntry `json:"read_only"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Pages) != 0 || len(list.ReadOnly) != 1 || list.ReadOnly[0].ID != travel.ID {
		t.Fatalf("main list: %s", raw)
	}
	for _, id := range []string{health.ID, unknown.ID} {
		if got, err := s.pageGet(ctx, store, main, pageToolInput{ID: id}); got != "" || err == nil || !strings.Contains(err.Error(), "forbidden") {
			t.Fatalf("main read a hidden page: %s, %v", got, err)
		}
	}
	writer := PageCaller{machine: "server", session: "conv-1", space: "health"}
	if got, err := s.pageGet(ctx, store, writer, pageToolInput{ID: health.ID}); err != nil || !strings.Contains(got, health.ID) || strings.Contains(got, "read_only") {
		t.Fatalf("writer read: %s, %v", got, err)
	}
}
