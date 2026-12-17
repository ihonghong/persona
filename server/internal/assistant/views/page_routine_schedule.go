package views

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PageWatchScheduleText formats a bound routine's rule in the owner's language, or "Not scheduled yet" when none is bound.
func PageWatchScheduleText(t *schedule.Task, l i18n.Lang) string {
	if t == nil {
		return PageRoutineWord(l, "preview_not_scheduled")
	}
	switch t.Repeat {
	case schedule.RepeatCron:
		if text := schedule.CronText(t.Cron, l); text != "" {
			return text
		}
		return t.Cron
	case schedule.RepeatInterval:
		if t.EveryMinutes%60 == 0 {
			return PageRoutineWord(l, "freq_every_hours", i18n.Args{"count": t.EveryMinutes / 60})
		}
		return PageRoutineWord(l, "freq_every_minutes", i18n.Args{"count": t.EveryMinutes})
	case schedule.RepeatDaily:
		switch {
		case len(t.Weekdays) == 0 || len(t.Weekdays) == 7:
			return PageRoutineWord(l, "freq_daily", i18n.Args{"time": t.Time})
		case len(t.Weekdays) == 5 && !slices.Contains(t.Weekdays, 6) && !slices.Contains(t.Weekdays, 7):
			return PageRoutineWord(l, "freq_weekdays", i18n.Args{"time": t.Time})
		default:
			names := make([]string, 0, len(t.Weekdays))
			for _, d := range t.Weekdays {
				if d >= 1 && d <= 7 {
					names = append(names, i18n.T(l, fmt.Sprintf("assistant-page-routine.freq_day_%d", d)))
				}
			}
			days := strings.Join(names, PageRoutineWord(l, "freq_day_sep"))
			return PageRoutineWord(l, "freq_days_at", i18n.Args{"days": days, "time": t.Time})
		}
	}
	return PageRoutineWord(l, "preview_not_scheduled")
}
