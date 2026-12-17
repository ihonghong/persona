package pageroutine

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Preview watch schedule & display wording in all three languages.
func TestPageWatchPreviewLocalization(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		w := &wire.PageWatch{
			Question: "Open issues",
			Display:  wire.PageWatchTable,
			Columns:  []string{"ID", "Title"},
			Alert:    &wire.PageWatchAlert{When: wire.PageWatchAlertRows, Rows: 3},
		}
		task := &schedule.Task{Repeat: schedule.RepeatDaily, Time: "09:00", Weekdays: []int{1, 3, 5}}
		v := views.PagePreviewWatch(nil, w, views.PageWatchScheduleText(task, lang), "Issues", "Track incoming issues.", lang)
		if _, err := wire.ParseAssistantView(views.PageJSON(v)); err != nil {
			t.Fatalf("%s preview invalid: %v", lang, err)
		}
		// Interval wording
		if got := views.PageWatchScheduleText(&schedule.Task{Repeat: schedule.RepeatInterval, EveryMinutes: 120}, lang); got == "" || strings.Contains(got, "assistant-page-routine.") {
			t.Fatalf("%s interval text: %q", lang, got)
		}
		if got := views.PageWatchScheduleText(&schedule.Task{Repeat: schedule.RepeatInterval, EveryMinutes: 90}, lang); got == "" || strings.Contains(got, "assistant-page-routine.") {
			t.Fatalf("%s 90m text: %q", lang, got)
		}
		// Status & below alerts
		wStatus := &wire.PageWatch{Question: "Up?", Display: wire.PageWatchStatus, Alert: &wire.PageWatchAlert{When: wire.PageWatchAlertStatus, Status: wire.PageWatchStatusProblem}}
		if got := views.PageWatchAlertLabel(wStatus, lang); got == "" || strings.Contains(got, "assistant-page-routine.") {
			t.Fatalf("%s status alert: %q", lang, got)
		}
		wTrend := &wire.PageWatch{Question: "Temp", Display: wire.PageWatchTrend, Unit: "C", Alert: &wire.PageWatchAlert{When: wire.PageWatchAlertBelow, Number: 10}}
		if got := views.PageWatchAlertLabel(wTrend, lang); got == "" || strings.Contains(got, "assistant-page-routine.") {
			t.Fatalf("%s below alert: %q", lang, got)
		}
	}
}
