package views

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (r *pageRequest) pageSlotAction(ctx context.Context, page *db.AssistantPageRow, action, arg string) (extension.ActionResult, error) {
	if action == "persona.revoke" && (page.RoutineID == "" || arg != slotRevokeID(page)) {
		return extension.ActionResult{}, pagesRefusal(http.StatusConflict, "stale", "bad_action")
	}
	if page.RoutineID == "" || page.Status != db.AssistantPageActive {
		return extension.ActionResult{}, pagesRefusal(http.StatusForbidden, "no_grant", "bad_action")
	}
	if action != "persona.revoke" {
		// A page kept before its components had keys gets them here, so the menu can name them.
		if err := r.s.FillKeys(ctx, r.st, page.ID); err != nil {
			return extension.ActionResult{}, err
		}
		current, err := r.st.AssistantPage(ctx, page.ID)
		if err != nil {
			return extension.ActionResult{}, err
		}
		// Only the keys are taken: the request still answers for the page it was made on, stale or not.
		if current.Version == page.Version && pageBinding(current) == pageBinding(page) {
			keyed := *page
			keyed.View = current.View
			page = &keyed
		}
	}
	switch action {
	case "persona.slots":
		return r.pageSlotMenu(page)
	case "persona.revoke":
		if err := r.revokePageSlots(ctx, page); err != nil {
			if errors.Is(err, db.ErrPageSlotDenied) {
				return extension.ActionResult{}, pagesRefusal(http.StatusConflict, "stale", "bad_action")
			}
			return extension.ActionResult{}, err
		}
		r.s.PageChanged(page.ID, PageContent)
		current, err := r.st.AssistantPage(ctx, page.ID)
		if err != nil {
			return extension.ActionResult{}, err
		}
		return r.pageResult(ctx, current, "", watchWord(r.l, "revoked"))
	}
	if page.Paused || r.state.Form != "slots" || r.state.V != page.Version {
		return extension.ActionResult{}, pagesRefusal(http.StatusConflict, "stale", "bad_action")
	}
	for _, scope := range pageSlotChoices(page) {
		if slotChoiceID(page, scope) != arg {
			continue
		}
		release, err := r.s.pages.events.refresh.lockSlotChange(ctx, page.ID, pageBinding(page), false)
		if err != nil {
			return extension.ActionResult{}, err
		}
		ctx = db.WithPageSlotCheck(ctx, func(locked *db.AssistantPageRow) bool {
			return arg == slotChoiceID(locked, scope)
		})
		_, err = r.st.GrantAssistantPageSlots(ctx, db.AssistantPageGrantRow{
			PageID: page.ID, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: page.RoutineID,
			GrantedBy: r.device, CreatedAt: r.now, Slots: PageJSON(scope),
		}, page.Version)
		release(false)
		if errors.Is(err, db.ErrPageSlotDenied) {
			return extension.ActionResult{}, pagesRefusal(http.StatusConflict, "stale", "bad_action")
		}
		if err != nil {
			return extension.ActionResult{}, err
		}
		r.s.PageChanged(page.ID, PageContent)
		current, err := r.st.AssistantPage(ctx, page.ID)
		if err != nil {
			return extension.ActionResult{}, err
		}
		return r.pageResult(ctx, current, "", watchWord(r.l, "granted"))
	}
	return extension.ActionResult{}, pagesRefusal(http.StatusBadRequest, "bad_request", "bad_action")
}

type pageRoutineBinding struct {
	routineID string
	epoch     int64
}

func pageBinding(page *db.AssistantPageRow) pageRoutineBinding {
	return pageRoutineBinding{routineID: page.RoutineID, epoch: page.RoutineEpoch}
}

type pageSlotChange struct {
	done     chan struct{}
	revoking bool
	binding  pageRoutineBinding
}

func (change *pageSlotChange) blocks(binding pageRoutineBinding) bool {
	return change != nil && change.revoking && (change.binding.routineID == "" || change.binding == binding)
}

func (rs *pageRefreshState) lockSlotChange(ctx context.Context, id string, binding pageRoutineBinding, revoking bool) (func(bool), error) {
	rs.mu.Lock()
	for rs.changes[id] != nil {
		done := rs.changes[id].done
		rs.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
		rs.mu.Lock()
	}
	if rs.changes == nil {
		rs.changes = make(map[string]*pageSlotChange)
	}
	change := &pageSlotChange{done: make(chan struct{}), revoking: revoking, binding: binding}
	prior := rs.active[id]
	rs.changes[id] = change
	rs.mu.Unlock()
	return func(committed bool) {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		if rs.changes[id] != change {
			return
		}
		if committed && prior != nil && rs.active[id] == prior && change.blocks(prior.binding) {
			rs.cancelLocked(id)
		}
		if committed && change.revoking {
			for entry, pageID := range rs.waiting {
				if pageID == id && change.blocks(entry.binding) {
					delete(rs.waiting, entry)
				}
			}
		}
		delete(rs.changes, id)
		close(change.done)
	}, nil
}

func (rs *pageRefreshState) changeSlots(ctx context.Context, id string, binding pageRoutineBinding, stop bool, apply func(context.Context) error) error {
	release, err := rs.lockSlotChange(ctx, id, binding, stop)
	if err != nil {
		return err
	}
	err = apply(db.OnPageSlotCommit(ctx, func() { release(true) }))
	release(err == nil)
	return err
}

func (r *pageRequest) revokePageSlots(ctx context.Context, page *db.AssistantPageRow) error {
	expected := slotRevokeID(page)
	ctx = db.WithPageSlotCheck(ctx, func(locked *db.AssistantPageRow) bool {
		return expected == slotRevokeID(locked)
	})
	return r.s.pages.events.refresh.changeSlots(ctx, page.ID, pageBinding(page), true, func(locked context.Context) error {
		_, err := r.st.RevokeAssistantPageData(locked, page.ID, db.AssistantPageGrantRoutine, page.RoutineID)
		return err
	})
}

func pageSlotChoices(page *db.AssistantPageRow) []pageSlots {
	declared := declaredPageSlots(page)
	var choices []pageSlots
	if declared.Reading {
		choices = append(choices, pageSlots{Reading: true})
	}
	keys, _ := pageFieldNames(page)
	for _, key := range keys {
		choices = append(choices, pageSlots{Items: map[string]string{key: declared.Items[key]}})
	}
	if len(choices) > 1 {
		choices = append(choices, declared)
	}
	return choices
}

func slotChoiceID(page *db.AssistantPageRow, scope pageSlots) string {
	digest := sha256.Sum256(PageJSON([]any{page.ID, page.RoutineID, page.RoutineEpoch, page.Version, scope}))
	return fmt.Sprintf("%x", digest[:12])
}

func slotRevokeID(page *db.AssistantPageRow) string {
	digest := sha256.Sum256(PageJSON([]any{page.ID, page.RoutineID, page.RoutineEpoch}))
	return fmt.Sprintf("%x", digest[:12])
}

func slotRevokeButton(page *db.AssistantPageRow, lang i18n.Lang) wire.Component {
	return wire.Component{Type: wire.ComponentButton, Key: "persona.revoke", Title: watchWord(lang, "revoke"),
		Action: &wire.Action{ID: "persona.revoke:" + slotRevokeID(page)}}
}

func (r *pageRequest) pageSlotMenu(page *db.AssistantPageRow) (extension.ActionResult, error) {
	items := []wire.Component{slotRevokeButton(page, r.l)}
	if !page.Paused {
		_, names := pageFieldNames(page)
		for _, scope := range pageSlotChoices(page) {
			title := watchWord(r.l, "all_slots")
			if scope.Reading && len(scope.Items) == 0 {
				title = watchWord(r.l, "only_reading")
			}
			if !scope.Reading && len(scope.Items) == 1 {
				for key := range scope.Items {
					title = names[key].title(r.l)
				}
			}
			id := slotChoiceID(page, scope)
			items = append(items, wire.Component{Type: wire.ComponentButton, Key: "persona.slot." + id, Title: title, Action: &wire.Action{ID: "persona.slot:" + id}})
		}
	}
	view := wire.View{Title: watchWord(r.l, "slots"), State: PageState{V: page.Version, Form: "slots"}.Encode(),
		Sections: []wire.Section{{Key: "persona.slots", Items: items}}}
	if err := r.fit(&view); err != nil {
		return extension.ActionResult{}, err
	}
	return extension.ActionResult{View: &view}, nil
}
