// Package projectreview scans transcript pages for project-review delivery echoes and receipts.
//
//persona:layer library
package projectreview

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Delivery identifies the project-review send range and receipt rules being scanned.
type Delivery struct {
	id           string
	sends        int
	historyAfter int
	reviewOnly   bool
	downgraded   bool
}

// NewDelivery constructs a Delivery cursor for ScanReceipt.
func NewDelivery(id string, sends, historyAfter int, reviewOnly, downgraded bool) Delivery {
	return Delivery{
		id:           id,
		sends:        sends,
		historyAfter: historyAfter,
		reviewOnly:   reviewOnly,
		downgraded:   downgraded,
	}
}

// Scan is what the transcript after a delivery's saved position shows.
type Scan struct {
	seen, closed bool
	closedAt     int
	outcome      string
}

// Seen reports whether the echo of one of the delivery's sends was found.
func (s Scan) Seen() bool { return s.seen }

// Closed reports whether the turn started by that echo has ended.
func (s Scan) Closed() bool { return s.closed }

// ClosedAt returns the sequence number of the item that closed the turn.
func (s Scan) ClosedAt() int { return s.closedAt }

// Outcome returns the valid receipt outcome the turn ended with, if any.
func (s Scan) Outcome() string { return s.outcome }

// SendID names send n of delivery id. The hub sends a client message ID at most once and refuses one
// whose outcome it never learned, so every send needs its own. The first keeps the delivery's ID.
func SendID(id string, n int) string {
	if n <= 1 {
		return id
	}
	return id + ":" + strconv.Itoa(n)
}

// Ours reports whether a transcript item's client message ID is one of delivery's sends.
func Ours(id string, sends int, clientID string) bool {
	for n := 1; n <= max(sends, 1); n++ {
		if clientID == SendID(id, n) {
			return true
		}
	}
	return false
}

// ScanReceipt walks transcript pages starting after d's saved position until the turn started by one of
// d's sends closes or the transcript ends. Pages can split the turn; parser state is kept across pages.
func ScanReceipt(
	ctx context.Context,
	d Delivery,
	model string,
	stopNotice string,
	fetchPage func(ctx context.Context, afterSeq int) (items []proto.Item, moreAfter bool, err error),
	fetchItem func(ctx context.Context, itemID string) (proto.Item, error),
) (Scan, error) {
	after := d.historyAfter
	var r Scan
	var reply proto.Item
	for {
		items, moreAfter, err := fetchPage(ctx, after)
		if err != nil {
			return r, err
		}
		start := after
		for _, item := range items {
			if item.Seq <= start {
				continue
			}
			after = max(after, item.Seq)
			userInput := item.Role == "user" && !item.Queued && item.ToolUseID == "" && item.Task == nil && (item.Kind == proto.KindText || item.Kind == proto.KindImage)
			ours := userInput && Ours(d.id, d.sends, item.ClientMsgID)
			if !r.seen {
				r.seen = ours
				continue
			}
			closed := func() (Scan, error) {
				r.closed, r.closedAt = true, item.Seq
				return r, nil
			}
			switch {
			case ours: // a later send of this delivery landed in the same turn: its reply is the one that counts
				reply = proto.Item{}
			case userInput, item.Wake, item.Kind == proto.KindNotice && item.Text == stopNotice:
				return closed()
			case item.Kind == "turn_duration":
				if reply.Model != model {
					return closed()
				}
				if reply.FullSize > 0 {
					full, err := fetchItem(ctx, reply.ID)
					if err != nil {
						return r, err
					}
					reply = full
				}
				r.outcome = Outcome(reply.Text, d.id, d.reviewOnly, !d.reviewOnly || d.downgraded)
				return closed()
			case item.Role == "assistant" && item.Kind == proto.KindText && !item.Narration:
				reply = item
			}
		}
		if !moreAfter {
			return r, nil
		}
		if after == start {
			return r, errors.New("project review transcript page did not advance")
		}
	}
}

// Outcome reads the receipt line. triage: a triage prompt was sent; scoped: a scoped one may have been
// (a downgraded delivery's first, unconfirmed attempt may have landed before its triage resend).
func Outcome(reply, id string, triage, scoped bool) string {
	lines := strings.Split(strings.TrimSpace(reply), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) != 3 || fields[0] != "PROJECT_REVIEW_RECEIPT" || fields[1] != id {
		return ""
	}
	switch fields[2] {
	case "triage_only":
		// Only a review-only event may be settled without reconciling a project.
		if triage {
			return fields[2]
		}
	case "facts_recorded", "no_change", "needs_evidence":
		if scoped {
			return fields[2]
		}
	}
	return ""
}
