package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/screen"
)

// codexFirstPromptShown reports whether the draft already holds the complete
// first prompt; the matching core lives in codexstart (paste chips included).
func codexFirstPromptShown(draft, prompt string) bool {
	return codexstart.FirstPromptShown(draft, prompt)
}

// typeCodexFirst handles only startup, including a waiting row's first message.
// No update is installed. Skip at most one recognized offer, and replay a paste
// at most once, only into an empty unqueued composer after that skip. There has
// been no Enter at that point. Never clear or append to a different draft.
func (n *Node) typeCodexFirst(ctx context.Context, pane, prompt string) error {
	confirm, cancel := context.WithTimeout(ctx, 4*time.Second+codexDialogPause)
	defer cancel()
	skipped, replayed := false, false
	skipUpdate := func() (bool, error) {
		if skipped {
			return false, nil
		}
		text, err := n.readPane(confirm, pane, "visible", screen.DialogLines)
		if err != nil {
			return false, err
		}
		keys := codexSkipUpdateKeys(text)
		if keys == nil {
			return false, nil
		}
		if err := n.sendKeys(confirm, pane, keys...); err != nil {
			return false, err
		}
		skipped = true
		if !sleepCtx(confirm, codexDialogPause) {
			return true, confirm.Err()
		}
		return true, nil
	}
	for {
		if err := n.codexReady(confirm, pane, true); err != nil {
			ok, skipErr := skipUpdate()
			if skipErr != nil {
				return skipErr
			}
			if ok {
				continue
			}
			return err
		}
		break
	}
	paste := func() error { return n.sendText(confirm, pane, pasteStart+inertControls(prompt)+pasteEnd) }
	if err := paste(); err != nil {
		return err
	}
	var s screen.CodexScreen
	postPasteSkipped := false
	for {
		if !sleepCtx(confirm, codexStep) {
			return uncertain(errors.New(i18n.T(i18n.Default, "node-codex-start.paste_unconfirmed", i18n.Args{"view": s.View})))
		}
		var err error
		if s, err = n.codexScreen(confirm, pane); err != nil {
			return uncertain(err)
		}
		if s.View == screen.CodexComposer {
			if len(s.Queued) == 0 && codexFirstPromptShown(s.Draft, prompt) {
				return uncertain(n.sendKeys(confirm, pane, "enter"))
			}
			if postPasteSkipped && !replayed && s.Draft == "" && len(s.Queued) == 0 {
				replayed = true
				if err := paste(); err != nil {
					return uncertain(err)
				}
			}
			continue
		}
		if ok, err := skipUpdate(); err != nil {
			return uncertain(err)
		} else if ok {
			postPasteSkipped = true
		}
	}
}
