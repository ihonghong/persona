package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func connectSavedPromptPlacementManager(t *testing.T, h *Hub, srv *httptest.Server, dsn, id string) *db.DB {
	t.Helper()
	own, err := dbtest.Clone(t.Context(), dsn, "", dbtest.Scratch(dsn))
	requireNoError(t, err)
	store, err := db.Open(t.Context(), own, db.ManagerSet)
	requireNoError(t, err)
	t.Cleanup(store.Close)
	b := assistant.NewBusHub(assistant.BusOptions{ID: id, Hub: srv.URL, Token: busToken(t, h, id, id), Deploy: "test"})
	s := assistant.New(assistant.Options{ID: id, Hub: b, Store: func() assistant.Store { return store }})
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = b.Serve(ctx, s)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	ready, stopWaiting := context.WithTimeout(ctx, 10*time.Second)
	defer stopWaiting()
	requireNoError(t, b.Wait(ready))
	eventually(t, 5*time.Second, "Manager offers placements", func() bool {
		return h.busWithCapability(id, assistantwire.CapabilityUIPlacementsV1) != nil
	})
	return store
}

func TestPrivateSavedPromptPlacementsThroughHub(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	const a, b = "assistant-a", "assistant-b"
	const library = "/api/v1/assistant/saved-prompts"
	const region = "core/composer.saved-prompts"
	const name, renamed = "PrivateTitle", "RenamedTitle"
	const bodyA, bodyB, renamedBody = "Private body for A", "Private body for B", "Renamed private body"
	const otherName, otherBody = "SecondPrompt", "A second private body"
	h := newTestHub(t)
	h.cfg.UIPlacementsOwner = a
	h.bus.idents = newMemManagerStore()
	srv := serveTestBusHub(t, h)
	storeA := connectSavedPromptPlacementManager(t, h, srv, dsn, a)
	storeB := connectSavedPromptPlacementManager(t, h, srv, dsn, b)
	socket, _ := connectFrames(t, h, srv, assistantwire.CapabilityUIPlacementsV1)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	request := func(method, path, manager string, body []byte) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		r.Header.Set(assistantwire.ManagerHeader, manager)
		return srv.Client().Do(r)
	}
	readBody := func(resp *http.Response) []byte {
		t.Helper()
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		requireNoError(t, err)
		return data
	}
	encode := func(body any) []byte {
		t.Helper()
		data, err := json.Marshal(body)
		requireNoError(t, err)
		return data
	}
	requireRedacted := func(data []byte) {
		t.Helper()
		for _, secret := range []string{name, bodyA, bodyB, renamed, renamedBody, otherName, otherBody, `"name"`, `"text"`, `"updated_at"`, `"created_at"`} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatalf("placement data included a saved prompt field or value: %q", secret)
			}
		}
	}
	call := func(method, path, manager string, in any, status int, out any) {
		t.Helper()
		resp, err := request(method, path, manager, encode(in))
		requireNoError(t, err)
		data := readBody(resp)
		if resp.StatusCode != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, resp.StatusCode, status, data)
		}
		if strings.HasSuffix(path, "/navigation/placements") {
			requireEqual(t, resp.Header.Get("Cache-Control"), "private, no-store", "cache policy")
			requireRedacted(data)
		}
		if out != nil {
			requireNoError(t, json.Unmarshal(data, out))
		}
	}
	nextEvent := func(wantType string) map[string]json.RawMessage {
		t.Helper()
		for {
			frame := readFrame(t, ctx, socket)
			switch typ := frameType(frame); typ {
			case assistantwire.UIPlacementChangedType, "assistant_saved_prompts":
				requireEqual(t, typ, wantType, "WebSocket event type")
				data := encode(frame)
				requireRedacted(data)
				if bytes.Contains(data, []byte("saved-prompt/")) {
					t.Fatal("an invalidation included a placement entry ID")
				}
				return frame
			}
		}
	}
	promptChanged := func(manager string) {
		t.Helper()
		frame := nextEvent("assistant_saved_prompts")
		var from string
		requireNoError(t, json.Unmarshal(frame["manager"], &from))
		requireEqual(t, from, manager, "prompt invalidation source")
	}
	layoutChanged := func(layout assistantwire.UIPlacementLayout) map[string]json.RawMessage {
		t.Helper()
		frame := nextEvent(assistantwire.UIPlacementChangedType)
		var owner assistantwire.UIPlacementOwnerRef
		var revision assistantwire.UIPlacementRevision
		var scopes []assistantwire.UIPlacementScope
		requireNoError(t, json.Unmarshal(frame["owner"], &owner))
		requireNoError(t, json.Unmarshal(frame["revision"], &revision))
		requireNoError(t, json.Unmarshal(frame["scopes"], &scopes))
		requireEqual(t, owner, layout.Owner, "layout invalidation owner")
		requireEqual(t, revision, layout.Revision, "layout invalidation revision")
		if !slices.Equal(scopes, []assistantwire.UIPlacementScope{"global"}) {
			t.Fatalf("unexpected invalidation scopes: %v", scopes)
		}
		return frame
	}

	privatePath := func(manager string) string { return "/api/v1/managers/" + manager + "/navigation/placements" }
	read := func(path, header string) assistantwire.UIPlacementState {
		t.Helper()
		var state assistantwire.UIPlacementState
		call(http.MethodGet, path, header, nil, http.StatusOK, &state)
		return state
	}
	add := func(manager, title, text string) saved.Prompt {
		t.Helper()
		var result struct{ Prompt saved.Prompt }
		call(http.MethodPost, library, manager, map[string]string{"name": title, "text": text}, http.StatusOK, &result)
		promptChanged(manager)
		return result.Prompt
	}
	target := func(id string) assistantwire.UIPlacementTarget {
		return assistantwire.UIPlacementTarget{Scope: "global", RegionID: region, ID: assistantwire.UIPlacementID("saved-prompt/fill_draft/" + id)}
	}
	makePatch := func(state assistantwire.UIPlacementState, ops ...assistantwire.UIPlacementOp) assistantwire.UIPlacementPatch {
		return assistantwire.UIPlacementPatch{Owner: state.Layout.Owner, Revision: state.Layout.Revision, Operations: ops}
	}
	adopt := func(state assistantwire.UIPlacementState, targets ...assistantwire.UIPlacementTarget) assistantwire.UIPlacementOp {
		op := assistantwire.UIPlacementOp{
			Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: state.Layout.Revision,
			RecommendationDigest: state.Recommendation.Digest,
		}
		for _, target := range targets {
			op.Confirmed = append(op.Confirmed, assistantwire.UIPlacementConfirmation{Target: target, Leaf: assistantwire.UIPlacementLeafBinding})
		}
		return op
	}
	setVisibility := func(target assistantwire.UIPlacementTarget, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementOp {
		return assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: &target, Visibility: visibility}
	}
	entries := func(buckets []assistantwire.UIPlacementBucket) map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility {
		out := make(map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility)
		for _, bucket := range buckets {
			if bucket.Scope == "global" && bucket.RegionID == region {
				for _, entry := range bucket.Entries {
					out[entry.ID] = entry.Visibility
				}
			}
		}
		return out
	}
	assertEntries := func(buckets []assistantwire.UIPlacementBucket, want map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility) {
		t.Helper()
		if got := entries(buckets); !maps.Equal(got, want) {
			t.Fatalf("private composer entries = %v, want %v", got, want)
		}
	}

	originalA := read(privatePath(a), b)
	public := read(assistantwire.UIPlacementsPath, b)
	promptA := add(a, name, bodyA)
	otherA := add(a, otherName, otherBody)
	promptB := add(b, name, bodyB)
	entryA, survivorA, entryB := target(promptA.ID), target(otherA.ID), target(promptB.ID)
	stateA, stateB := read(privatePath(a), b), read(privatePath(b), a)
	requireEqual(t, stateA.Layout.Owner, assistantwire.UIPlacementOwnerRef{
		Kind: assistantwire.UIPlacementOwnerKindAssistantPrivate, HubScope: h.hubID(), ManagerID: a,
	}, "A's private owner")
	requireEqual(t, stateB.Layout.Owner, assistantwire.UIPlacementOwnerRef{
		Kind: assistantwire.UIPlacementOwnerKindAssistantPrivate, HubScope: h.hubID(), ManagerID: b,
	}, "B's private owner")
	const more = assistantwire.UIPlacementVisibilityMore
	const pinned = assistantwire.UIPlacementVisibilityPinned
	const hidden = assistantwire.UIPlacementVisibilityHidden
	assertEntries(stateA.Recommendation.Baseline, map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{entryA.ID: more, survivorA.ID: more})
	assertEntries(stateA.Effective, nil)
	requireEqual(t, stateA.Layout.Revision, originalA.Layout.Revision, "discovery preserves the old baseline")
	assertEntries(stateB.Effective, map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{entryB.ID: more})
	assertEntries(public.Recommendation.Baseline, nil)

	editA := makePatch(stateA, adopt(stateA, entryA, survivorA), setVisibility(entryA, pinned))
	call(http.MethodPatch, privatePath(b), a, editA, http.StatusForbidden, nil)
	call(http.MethodPatch, assistantwire.UIPlacementsPath, a, editA, http.StatusForbidden, nil)
	call(http.MethodPatch, privatePath(b), a, makePatch(stateB, adopt(stateB, entryA)), http.StatusBadRequest, nil)
	publicTarget := entryA
	publicTarget.RegionID = "core/conversation.header"
	call(http.MethodPatch, assistantwire.UIPlacementsPath, a, makePatch(public, adopt(public, publicTarget)), http.StatusBadRequest, nil)
	sendTarget := entryA
	sendTarget.ID = assistantwire.UIPlacementID("saved-prompt/send/" + promptA.ID)
	call(http.MethodPatch, privatePath(a), a, makePatch(stateA, adopt(stateA, sendTarget)), http.StatusBadRequest, nil)

	// Both clients start with the same preview. Only a committed write reaches the socket.
	payload := encode(editA)
	type result struct {
		response *http.Response
		err      error
	}
	replies, start := make(chan result, 2), make(chan struct{})
	for range 2 {
		go func() {
			<-start
			resp, err := request(http.MethodPatch, privatePath(a), a, payload)
			replies <- result{resp, err}
		}()
	}
	close(start)
	var receipt assistantwire.UIPlacementReceipt
	var conflict assistantwire.UIPlacementRejection
	for range 2 {
		r := <-replies
		requireNoError(t, r.err)
		data := readBody(r.response)
		requireRedacted(data)
		switch r.response.StatusCode {
		case http.StatusOK:
			requireNoError(t, json.Unmarshal(data, &receipt))
		case http.StatusConflict:
			requireNoError(t, json.Unmarshal(data, &conflict))
		default:
			t.Fatalf("concurrent PATCH gave %d: %s", r.response.StatusCode, data)
		}
	}
	requireEqual(t, conflict.Code, assistantwire.UIPlacementRejectCodeRevisionConflict, "second client sees a revision conflict")
	requireEqual(t, conflict.Reread, true, "second client must reread")
	requireEqual(t, receipt.Layout.Owner, stateA.Layout.Owner, "receipt belongs to A")
	eventA := layoutChanged(receipt.Layout)
	if err := h.relayBroadcastFrom(b, encode(eventA)); err == nil {
		t.Fatal("the Hub accepted A's invalidation from B")
	}
	committed := read(privatePath(a), b)
	requireEqual(t, committed.Layout.Revision, receipt.Layout.Revision, "reread sees the notified revision")
	wantA := map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{entryA.ID: pinned, survivorA.ID: more}
	assertEntries(committed.Effective, wantA)
	requireEqual(t, read(privatePath(b), a).Layout.Revision, stateB.Layout.Revision, "B's revision after A commits")
	var receiptB assistantwire.UIPlacementReceipt
	call(http.MethodPatch, privatePath(b), a, makePatch(stateB, setVisibility(entryB, hidden)), http.StatusOK, &receiptB)
	requireEqual(t, receiptB.Layout.Owner, stateB.Layout.Owner, "receipt belongs to B")
	layoutChanged(receiptB.Layout)
	assertEntries(read(privatePath(b), a).Effective, map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{entryB.ID: hidden})
	requireEqual(t, read(privatePath(a), b).Layout.Revision, committed.Layout.Revision, "A's revision after B commits")

	call(http.MethodPut, library+"/"+promptA.ID, a, map[string]string{"name": renamed, "text": renamedBody}, http.StatusOK, nil)
	promptChanged(a)
	updated := read(privatePath(a), b)
	requireEqual(t, updated.Recommendation.Digest, committed.Recommendation.Digest, "renaming preserves the recommendation")
	assertEntries(updated.Effective, wantA)
	var restoredLibrary []saved.Prompt
	ok, err := storeA.Setting(ctx, saved.PromptsKey, &restoredLibrary)
	requireNoError(t, err)
	requireEqual(t, ok, true, "A's prompt library exists")
	call(http.MethodDelete, library+"/"+promptA.ID, a, nil, http.StatusOK, nil)
	promptChanged(a)
	dormant := read(privatePath(a), b)
	requireEqual(t, dormant.Layout.Revision, committed.Layout.Revision, "deletion preserves layout revision")
	assertEntries(dormant.Effective, map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{survivorA.ID: more})
	call(http.MethodPatch, privatePath(a), b, makePatch(updated, adopt(updated, survivorA)), http.StatusConflict, &conflict)
	requireEqual(t, conflict.Code, assistantwire.UIPlacementRejectCodeRecommendationConflict, "deletion invalidates the preview digest")
	call(http.MethodPatch, privatePath(a), b, makePatch(dormant, setVisibility(entryA, hidden)), http.StatusBadRequest, nil)

	// A restored backup brings back the same ID. A new POST would mint a new one.
	requireNoError(t, storeA.PutSetting(ctx, saved.PromptsKey, restoredLibrary))
	restored := read(privatePath(a), b)
	requireEqual(t, restored.Recommendation.Digest, committed.Recommendation.Digest, "restoring the ID restores the recommendation")
	assertEntries(restored.Effective, wantA)
	requireEqual(t, read(assistantwire.UIPlacementsPath, b).Layout.Revision, public.Layout.Revision, "the public revision stays fixed")

	rowsA, err := storeA.SettingsPrefix(ctx, "ui_placements/")
	requireNoError(t, err)
	rowsB, err := storeB.SettingsPrefix(ctx, "ui_placements/")
	requireNoError(t, err)
	requireEqual(t, len(rowsA), 2, "A owns one private and one public row")
	requireEqual(t, len(rowsB), 1, "B owns one private row")
	publicRow := rowsA["ui_placements/hub_public/"+h.hubID()+"/"+a]
	rowA := rowsA["ui_placements/assistant_private/"+h.hubID()+"/"+a]
	rowB := rowsB["ui_placements/assistant_private/"+h.hubID()+"/"+b]
	if len(publicRow) == 0 || bytes.Contains(publicRow, []byte("saved-prompt/")) ||
		!bytes.Contains(rowA, []byte(entryA.ID)) || bytes.Contains(rowA, []byte(entryB.ID)) ||
		!bytes.Contains(rowB, []byte(entryB.ID)) || bytes.Contains(rowB, []byte(entryA.ID)) {
		t.Fatal("placement records were missing or crossed an owner boundary")
	}
	for _, row := range []json.RawMessage{publicRow, rowA, rowB} {
		requireRedacted(row)
	}
}
