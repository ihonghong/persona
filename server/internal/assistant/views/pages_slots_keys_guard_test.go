package views

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// versionRaceStore is the page store with a routine's patch committed between the update's first read of the page and
// its read after the fill.
type versionRaceStore struct {
	*db.DB
	race func()
}

func (s *versionRaceStore) FillAssistantPageKeys(ctx context.Context, id string, fill db.PageKeyFill) (bool, error) {
	if s.race != nil {
		race := s.race
		s.race = nil
		race()
	}
	return s.DB.FillAssistantPageKeys(ctx, id, fill)
}

// TestPageKeysFillAfterKeptViewChanged: the empty Keep grant names only what the owner kept. When a version of the
// page was written after Keep (a component added by an update from before the page had keys), nothing tells which
// components the owner saw, so the fill keys the page and leaves the grant empty.
func TestPageKeysFillAfterKeptViewChanged(t *testing.T) {
	f := newKeylessFixture(t, titledPageView)
	page := f.stored()
	added := withItem(t, page.View, func(items []any) []any {
		return append(items, map[string]any{"type": "chart", "kind": "bar", "title": "Added later",
			"series": []any{map[string]any{"name": "New", "points": []any{map[string]any{"label": "A", "value": 1}}}}})
	})
	// Written to the store directly: an update through the page tool keys the page first.
	if _, err := f.database.UpdateAssistantPage(f.ctx, db.AssistantPageUpdate{ID: f.id, Expected: page.Version, View: added,
		By: db.AssistantPageWriter{Kind: db.AssistantPageByAgent, Machine: "server", Session: "main-1"}, At: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.call(map[string]any{"action": "get"}); err == nil {
		t.Fatal("the routine read a page the owner never allowed it to refresh")
	}
	keys, _ := generated(t, f.stored().View)
	if len(keys) != 4 {
		t.Fatalf("keys after the fill: %v", keys)
	}
	if grant := pageGrant(t, f.database, f.id); grant.Reading || len(grant.Items) != 0 {
		t.Fatalf("the empty Keep grant widened to %+v", grant)
	}
}

// TestPageKeysLostOnlyThisUpdate: keys_lost checks only the granted keys the stored page has. A key whose component an
// earlier update removed stays in the grant, but a later update that adds a keyless component of its type drops
// nothing.
func TestPageKeysLostOnlyThisUpdate(t *testing.T) {
	f := newKeylessFixture(t, keylessPageView)
	if _, err := f.call(map[string]any{"action": "get"}); err != nil {
		t.Fatal(err)
	}
	keys, _ := generated(t, f.stored().View)
	bar := keys[1]
	if pageGrant(t, f.database, f.id).Items[bar] != "chart" {
		t.Fatalf("grant %+v", pageGrant(t, f.database, f.id))
	}
	if err := f.update(string(withItem(t, f.stored().View, func(items []any) []any {
		var kept []any
		for _, item := range items {
			if item.(map[string]any)["key"] != bar {
				kept = append(kept, item)
			}
		}
		return kept
	}))); err != nil {
		t.Fatalf("removing the bar chart: %v", err)
	}
	if pageGrant(t, f.database, f.id).Items[bar] == "" {
		t.Fatal("the grant no longer names the removed chart; the test needs it to")
	}

	// Every component that stays carries its key; a new chart without words comes without one.
	if err := f.update(string(withItem(t, f.stored().View, func(items []any) []any {
		return append(items, map[string]any{"type": "chart", "kind": "bar",
			"series": []any{map[string]any{"name": "New", "points": []any{map[string]any{"label": "A", "value": 1}}}}})
	}))); err != nil {
		t.Fatalf("adding a chart after the earlier removal: %v", err)
	}
}

// TestPageKeysUpdateKeepsReadVersion: an update without a version expects the version the conversation's write
// started from, not the one read again after the fill, so a routine's patch in between is a version_conflict and is
// not overwritten.
func TestPageKeysUpdateKeepsReadVersion(t *testing.T) {
	f := newKeylessFixture(t, titledPageView)
	if _, err := f.call(map[string]any{"action": "get"}); err != nil {
		t.Fatal(err)
	}
	stored := f.stored()
	keys, _ := generated(t, stored.View)
	stats := keys[0]
	st := &versionRaceStore{DB: f.database, race: func() {
		if _, err := f.call(map[string]any{"action": "patch", "items": json.RawMessage(
			`[{"type":"stat_grid","key":"` + stats + `","stats":[{"label":"Spent","value":"$999"}]}]`)}); err != nil {
			t.Errorf("the routine's patch: %v", err)
		}
	}}
	caller := PageCaller{machine: "server", session: "main-1", main: true}
	_, err := f.owner.pageUpdate(f.ctx, st, caller, pageToolInput{ID: f.id, View: stored.View})
	if err == nil || !strings.Contains(err.Error(), "version_conflict") {
		t.Fatalf("an update over the routine's patch: %v", err)
	}
	if after := f.stored(); after.Version != stored.Version+1 || !strings.Contains(string(after.View), "$999") {
		t.Fatalf("the routine's patch was overwritten: version %d → %d, %s", stored.Version, after.Version, after.View)
	}
}
