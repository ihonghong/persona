package db

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// keyFill is a PageKeyFill that keys a page's one text component as key n (the next of a counter) unless it has a key,
// and rewrites an empty grant to name it.
func keyFill(n *atomic.Int64) PageKeyFill {
	return func(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error) {
		if bytes.Contains(view, []byte(`"key"`)) {
			return nil, nil, nil
		}
		var page map[string]any
		if err := json.Unmarshal(view, &page); err != nil {
			return nil, nil, err
		}
		key := fmt.Sprintf("persona.field.%d", n.Add(1))
		page["sections"].([]any)[0].(map[string]any)["items"].([]any)[0].(map[string]any)["key"] = key
		keyed, err := json.Marshal(page)
		if err != nil {
			return nil, nil, err
		}
		var rewritten json.RawMessage
		if bytes.Equal(bytes.TrimSpace(grant), []byte(`{"items": {}, "reading": false}`)) {
			rewritten = json.RawMessage(`{"items":{"` + key + `":"text"},"reading":false}`)
		}
		return keyed, rewritten, nil
	}
}

func TestFillAssistantPageKeys(t *testing.T) {
	database, ctx := pagesDB(t)
	var n atomic.Int64
	if rewrote, err := database.FillAssistantPageKeys(ctx, "pg_0000000000000099", keyFill(&n)); rewrote || err != nil || n.Load() != 0 {
		t.Fatalf("a missing page: %v %v", rewrote, err)
	}
	page := mustKeep(t, database, mustCreate(t, database, draft(1, "session", "Tracker", pagesBase)), pagesBase)
	if _, _, err := database.BindAssistantPageRoutine(ctx, page.ID, "routine", pagesBase); err != nil {
		t.Fatal(err)
	}
	empty := json.RawMessage(`{"items":{},"reading":false}`)
	if _, err := database.GrantAssistantPageData(ctx, AssistantPageGrantRow{PageID: page.ID, GranteeKind: AssistantPageGrantRoutine,
		GranteeRef: "routine", GrantedBy: "owner", CreatedAt: pagesBase, Slots: empty}); err != nil {
		t.Fatal(err)
	}
	before, err := database.AssistantPage(ctx, page.ID)
	if err != nil {
		t.Fatal(err)
	}

	// A fill that rewrites the grant without keys changes nothing.
	if rewrote, err := database.FillAssistantPageKeys(ctx, page.ID, func(json.RawMessage, json.RawMessage) (json.RawMessage, json.RawMessage, error) {
		return nil, json.RawMessage(`{"items":{"x":"text"}}`), nil
	}); rewrote || err != nil {
		t.Fatalf("a rewrite without keys: %v %v", rewrote, err)
	}
	// A view past the store's size is not stored, nor is its grant.
	if rewrote, err := database.FillAssistantPageKeys(ctx, page.ID, func(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error) {
		return json.RawMessage(`{"fallback":"` + strings.Repeat("x", assistantPageViewBytes) + `"}`), json.RawMessage(`{"items":{"x":"text"}}`), nil
	}); rewrote || err != nil {
		t.Fatalf("an oversized view: %v %v", rewrote, err)
	}
	if grants, _ := database.AssistantPageGrants(ctx, page.ID); len(grants) != 1 || !strings.Contains(string(grants[0].Slots), `"items": {}`) {
		t.Fatalf("grant after refused fills: %+v", grants)
	}

	// Two fills at once: one keys the page and rewrites the grant, the other finds the key and changes nothing.
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for range 2 {
		wg.Go(func() {
			rewrote, err := database.FillAssistantPageKeys(ctx, page.ID, keyFill(&n))
			if err != nil {
				t.Error(err)
			}
			results <- rewrote
		})
	}
	wg.Wait()
	close(results)
	rewrites := 0
	for rewrote := range results {
		if rewrote {
			rewrites++
		}
	}
	after, err := database.AssistantPage(ctx, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := database.AssistantPageGrants(ctx, page.ID)
	if err != nil || len(grants) != 1 {
		t.Fatal(grants, err)
	}
	var keyed struct {
		Sections []struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(after.View, &keyed); err != nil {
		t.Fatal(err)
	}
	key := keyed.Sections[0].Items[0].Key
	if rewrites != 1 || key == "" || !strings.Contains(string(grants[0].Slots), key) {
		t.Fatalf("%d rewrites, key %q, grant %s", rewrites, key, grants[0].Slots)
	}
	// The key is no content: same version, and the current version's history row has it.
	if after.Version != before.Version || !after.ContentAt.Equal(before.ContentAt) {
		t.Fatalf("version %d → %d, content at %v → %v", before.Version, after.Version, before.ContentAt, after.ContentAt)
	}
	saved, err := database.AssistantPageVersion(ctx, page.ID, after.Version)
	if err != nil || !bytes.Contains(saved.View, []byte(key)) {
		t.Fatalf("history row %v: %s", err, saved.View)
	}
	// Filling again changes nothing.
	if rewrote, err := database.FillAssistantPageKeys(ctx, page.ID, keyFill(&n)); rewrote || err != nil {
		t.Fatalf("a second fill: %v %v", rewrote, err)
	}

	// Without a grant row (revoked before the fill), the page is keyed and no grant appears.
	second := mustKeep(t, database, mustCreate(t, database, draft(2, "session", "Other", pagesBase)), pagesBase)
	if _, _, err := database.BindAssistantPageRoutine(ctx, second.ID, "routine-2", pagesBase); err != nil {
		t.Fatal(err)
	}
	if rewrote, err := database.FillAssistantPageKeys(ctx, second.ID, keyFill(&n)); rewrote || err != nil {
		t.Fatalf("no grant: %v %v", rewrote, err)
	}
	if grants, _ := database.AssistantPageGrants(ctx, second.ID); len(grants) != 0 {
		t.Fatalf("a grant appeared: %+v", grants)
	}
	if keyedSecond, _ := database.AssistantPage(ctx, second.ID); !bytes.Contains(keyedSecond.View, []byte(`"key"`)) {
		t.Fatalf("not keyed: %s", keyedSecond.View)
	}

	// A removed page is left alone.
	third := mustKeep(t, database, mustCreate(t, database, draft(3, "session", "Third", pagesBase)), pagesBase)
	if _, _, err := database.RemoveAssistantPage(ctx, third.ID, "owner", pagesBase); err != nil {
		t.Fatal(err)
	}
	if rewrote, err := database.FillAssistantPageKeys(ctx, third.ID, keyFill(&n)); rewrote || err != nil {
		t.Fatalf("a removed page: %v %v", rewrote, err)
	}
	if removed, _ := database.AssistantPage(ctx, third.ID); removed != nil && bytes.Contains(removed.View, []byte(`"key"`)) {
		t.Fatalf("a removed page was keyed: %s", removed.View)
	}
}

// TestFillAssistantPageKeysAfterKeptViewChanged: the fill reads the routine's grant only while the page is the view it
// was granted on. After a version written past Keep and the grant, the fill gets no grant, keys the page, and the
// empty grant stays.
func TestFillAssistantPageKeysAfterKeptViewChanged(t *testing.T) {
	database, ctx := pagesDB(t)
	page := mustKeep(t, database, mustCreate(t, database, draft(1, "session", "Tracker", pagesBase)), pagesBase)
	if _, _, err := database.BindAssistantPageRoutine(ctx, page.ID, "routine", pagesBase); err != nil {
		t.Fatal(err)
	}
	empty := json.RawMessage(`{"items":{},"reading":false}`)
	if _, err := database.GrantAssistantPageData(ctx, AssistantPageGrantRow{PageID: page.ID, GranteeKind: AssistantPageGrantRoutine,
		GranteeRef: "routine", GrantedBy: "owner", CreatedAt: pagesBase, Slots: empty}); err != nil {
		t.Fatal(err)
	}
	seen := func(got *json.RawMessage, n *atomic.Int64) PageKeyFill {
		return func(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error) {
			*got = grant
			return keyFill(n)(view, grant)
		}
	}
	var n atomic.Int64
	var got json.RawMessage
	// The kept view: the fill reads the empty grant.
	if _, err := database.FillAssistantPageKeys(ctx, page.ID, seen(&got, &n)); err != nil || got == nil {
		t.Fatalf("the kept view: grant %s, %v", got, err)
	}

	second := mustKeep(t, database, mustCreate(t, database, draft(2, "session", "Other", pagesBase)), pagesBase)
	if _, _, err := database.BindAssistantPageRoutine(ctx, second.ID, "routine-2", pagesBase); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, AssistantPageGrantRow{PageID: second.ID, GranteeKind: AssistantPageGrantRoutine,
		GranteeRef: "routine-2", GrantedBy: "owner", CreatedAt: pagesBase, Slots: empty}); err != nil {
		t.Fatal(err)
	}
	stored, err := database.AssistantPage(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateAssistantPage(ctx, AssistantPageUpdate{ID: second.ID, Expected: stored.Version, View: pageView("v2"),
		By: AssistantPageWriter{Kind: AssistantPageByAgent, Machine: "m1", Session: "session"}, At: pagesBase.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	got = json.RawMessage(`"unset"`)
	if rewrote, err := database.FillAssistantPageKeys(ctx, second.ID, seen(&got, &n)); rewrote || err != nil || got != nil {
		t.Fatalf("a view written after Keep: rewrote %v, grant %s, %v", rewrote, got, err)
	}
	if keyed, _ := database.AssistantPage(ctx, second.ID); !bytes.Contains(keyed.View, []byte(`"key"`)) {
		t.Fatalf("not keyed: %s", keyed.View)
	}
	if grants, _ := database.AssistantPageGrants(ctx, second.ID); len(grants) != 1 || !strings.Contains(string(grants[0].Slots), `"items": {}`) {
		t.Fatalf("the empty grant changed: %+v", grants)
	}

	// Without the current version's history row nothing dates the view: the fill gets no grant, and it stays empty.
	third := mustKeep(t, database, mustCreate(t, database, draft(3, "session", "Third", pagesBase)), pagesBase)
	if _, _, err := database.BindAssistantPageRoutine(ctx, third.ID, "routine-3", pagesBase); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GrantAssistantPageData(ctx, AssistantPageGrantRow{PageID: third.ID, GranteeKind: AssistantPageGrantRoutine,
		GranteeRef: "routine-3", GrantedBy: "owner", CreatedAt: pagesBase, Slots: empty}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.pool.Exec(ctx, `DELETE FROM assistant_page_versions WHERE page_id = $1`, third.ID); err != nil {
		t.Fatal(err)
	}
	got = json.RawMessage(`"unset"`)
	if rewrote, err := database.FillAssistantPageKeys(ctx, third.ID, seen(&got, &n)); rewrote || err != nil || got != nil {
		t.Fatalf("no history row: rewrote %v, grant %s, %v", rewrote, got, err)
	}
	if keyed, _ := database.AssistantPage(ctx, third.ID); !bytes.Contains(keyed.View, []byte(`"key"`)) {
		t.Fatalf("not keyed: %s", keyed.View)
	}
	if grants, _ := database.AssistantPageGrants(ctx, third.ID); len(grants) != 1 || !strings.Contains(string(grants[0].Slots), `"items": {}`) {
		t.Fatalf("the empty grant changed: %+v", grants)
	}
}
