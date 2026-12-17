package node

import "context"

// Edit and Delete both withdraw one entry. Edit uses the returned pre-edit queue
// to restore that entry to the composer's original index.
func (n *Node) editCodexQueue(ctx context.Context, id string, keep []int, expected []string) ([]string, error) {
	if keep == nil || len(expected) == 0 || len(keep) != len(expected)-1 {
		return nil, refusal("queue_edit_unsupported", "Codex queue edits require a current queue and one selected message.", nil)
	}
	target := len(keep)
	for i, index := range keep {
		if index == i+1 && target == len(keep) {
			target = i
		}
		if (i < target && index != i) || (i >= target && index != i+1) {
			return nil, refusal("queue_edit_unsupported", "Codex queue edits cannot reorder messages.", nil)
		}
	}

	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, thread, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.wire == nil || thread.id == "" || thread.parent != "" {
		return nil, refusal("queue_edit_unsupported", "This Codex conversation has no writable app-server queue.", nil)
	}
	entries, err := codexQueueListAll(ctx, c, thread.id)
	if err != nil {
		return nil, err
	}
	changed := func() error {
		return refusal("queue_changed", "The Codex queue changed. Refresh it and try again.", nil)
	}
	if len(entries) != len(expected) {
		return nil, changed()
	}
	entry := entries[target]
	for i, queued := range entries {
		if queued.Text() != expected[i] || (i != target && queued.Text() == entry.Text()) {
			return nil, changed()
		}
	}
	if entry.ID() == "" || entry.Text() == "" || !entry.TextOnly() {
		return nil, refusal("queue_edit_unsupported", "This Codex queue entry cannot be safely withdrawn as text.", nil)
	}

	var result struct {
		Deleted bool `json:"deleted"`
	}
	err = c.wire.call(ctx, "thread/queue/delete", map[string]any{
		"threadId": thread.id, "queuedSubmissionId": entry.ID(),
	}, &result)
	if err != nil {
		n.refreshCodexQueueFromWire(c, thread.id)
		return nil, err
	}
	if !result.Deleted {
		n.refreshCodexQueueFromWire(c, thread.id)
		return nil, changed()
	}
	remaining := make([]string, 0, len(keep))
	for _, idx := range keep {
		remaining = append(remaining, expected[idx])
	}
	n.rememberCodexQueueTexts(thread.id, remaining)
	if cid := entry.ClientMsgID(); cid != "" {
		n.markCodexQueuedWithdrawn(id, cid)
	}
	n.refreshCodexQueueFromWire(c, thread.id)
	n.notifyCodex()
	n.notifySessionsSoon()
	return expected, nil
}
