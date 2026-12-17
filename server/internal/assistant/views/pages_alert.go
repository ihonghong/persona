package views

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PageAlertDeepLink is the in-app destination for a watch page's alert notification: /extension/-pages/<page id>.
func PageAlertDeepLink(pageID string) string {
	return deeplink.Extension(extmgr.PagesExtension, pageID, "")
}

// pageAlertBody formats the alert push body: the watch's question and latest reading in words, followed by alert_text
// when the reading supplied one.
func pageAlertBody(question, readingWords, alertText string, l i18n.Lang) string {
	note := strings.TrimSpace(alertText)
	if note != "" {
		return i18n.T(l, "assistant-page-watch.alert_body_note", i18n.Args{
			"question": question,
			"reading":  readingWords,
			"note":     note,
		})
	}
	return i18n.T(l, "assistant-page-watch.alert_body", i18n.Args{
		"question": question,
		"reading":  readingWords,
	})
}

// PageReadingWritten runs after a reading is committed. When pagePatch supplies a verified reading, alert and refresh
// handling uses exactly that independently reloaded row and never substitutes another read. Other existing callers
// retain the latest-row lookup.
func (c *Component) PageReadingWritten(ctx context.Context, p *db.AssistantPageRow, verified ...*db.AssistantPageReadingRow) {
	if pending, ok := ctx.Value(pendingPageReading{}).(**db.AssistantPageRow); ok {
		*pending = p
		return
	}
	c.pageReadingCommitted(ctx, p, verified...)
}

func (c *Component) pageReadingCommitted(ctx context.Context, p *db.AssistantPageRow, verified ...*db.AssistantPageReadingRow) {
	if p == nil || p.Status != db.AssistantPageActive {
		return
	}
	if p.ClearedRefresh == nil && p.RefreshAskedAt == nil {
		c.pages.events.refresh.retireTerminal(p.ID, p.ContentAt)
	}
	if runID := c.pages.events.refresh.runForWrite(p.ClearedRefresh); runID != 0 {
		c.completePageRefresh(ctx, p.ID, p.ContentAt, runID)
	}
	st, ok := c.PageStore()
	if !ok {
		return
	}
	var reading *db.AssistantPageReadingRow
	evalAt := time.Now()
	if len(verified) > 0 {
		reading = verified[0]
		if reading == nil || reading.PageID != p.ID || reading.At.IsZero() {
			return
		}
		evalAt = reading.At
		if _, _, err := st.ClearAssistantPageRefresh(ctx, p.ID, time.Now()); err != nil {
			c.host.Logf("assistant pages: clear refresh page_id=%s outcome=failed", p.ID)
		}
	} else {
		rows, err := st.AssistantPageReadings(ctx, p.ID, 1)
		if err != nil {
			c.host.Logf("assistant pages: alert readings for %s: %v", p.ID, err)
			return
		}
		if len(rows) == 0 {
			return
		}
		reading = &rows[0]
		if !reading.At.IsZero() {
			evalAt = reading.At
		}
	}
	c.pageReadingChanged(p)
	if len(p.Watch) == 0 {
		return
	}
	watch, err := wire.ParsePageWatch(p.Watch)
	if err != nil {
		c.host.Logf("assistant pages: alert page_id=%s outcome=unreadable reason=invalid_watch", p.ID)
		return
	}
	parsed, err := wire.ParsePageReading(watch, reading.Reading)
	if err != nil {
		c.host.Logf("assistant pages: alert page_id=%s outcome=unreadable reason=invalid_reading", p.ID)
		return
	}
	if watch.Alert == nil {
		return
	}
	tripped := wire.Trips(watch.Alert, parsed)
	_, shouldPush, err := st.EvaluateAssistantPageAlert(ctx, p.ID, tripped, db.AssistantPageAlertCooldown, evalAt)
	if err != nil {
		c.host.Logf("assistant pages: alert page_id=%s outcome=failed reason=alert_evaluation", p.ID)
		return
	}
	if !shouldPush {
		return
	}
	l := c.host.Lang(ctx)
	readingWords := watchReadingText(watch, parsed, l)
	// Deep link destination is PageAlertDeepLink(p.ID) (`/extension/-pages/<id>`); Notification currently carries
	// no URL/DeepLink field in assistantwire, so clients route by RelatedKey until the push wire carries deep links.
	_ = PageAlertDeepLink(p.ID)
	title, body := p.Title, pageAlertBody(watch.Question, readingWords, reading.AlertText, l)
	if p.OwnerKind == db.AssistantPageOwnerConversation && p.OwnerRef != "" {
		if sp, known := c.host.ConversationSpace(ctx, p.OwnerRef); sp != "" && (!known || c.host.ExitRedacts(ctx, title+"\n"+body, p.OwnerRef, sp)) {
			title, body = c.host.RedactedNotice(ctx, l, sp)
		}
	}
	c.host.PushPageAlert(ctx, assistantwire.Notification{
		Subtitle:   "Persona",
		Title:      title,
		Body:       body,
		Level:      assistantwire.LevelP1,
		RelatedKey: "page-alert:" + p.ID,
	})
}
