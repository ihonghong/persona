package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The manager supplies the same cap for the main conversation, direction
// leads and registered public spaces. Other conversations keep their launcher window.
const (
	defaultMainCompactWindow = 400_000
	// minMainCompactWindow: the main conversation's fixed part (instructions, tools, the snapshot) is tens of thousands of
	// tokens and Claude Code compacts about 33K short of the window, so a smaller window would compact every few turns.
	minMainCompactWindow = 100_000
	// maxMainCompactWindow only catches a mistyped number: a window at or above the model's changes nothing.
	maxMainCompactWindow = 10_000_000
)

func validMainCompactWindow(w int) bool {
	return w == 0 || w >= minMainCompactWindow && w <= maxMainCompactWindow
}

// mainCompactWindowOf is the window in effect: the saved one, else defaultMainCompactWindow; 0 follows the launcher.
func mainCompactWindowOf(v Settings) int {
	if w := v.MainCompactWindow; w != nil && validMainCompactWindow(*w) {
		return *w
	}
	return defaultMainCompactWindow
}

func putMainCompactWindow(cfg Settings, p map[string]any, tracked bool) {
	if main, _ := p["is_main"].(bool); main || tracked {
		p["main_compact_window"] = mainCompactWindowOf(cfg)
	} else {
		delete(p, "main_compact_window")
	}
}

func (s *Service) setMainCompactWindow(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var n *int // null is refused, not read as 0: that would turn the cap off
	if err := json.Unmarshal(v, &n); err != nil || n == nil || !validMainCompactWindow(*n) {
		return nil, errors.New("value must be 0 (follow the launcher) or a whole number of tokens, 100000–10000000")
	}
	w := *n
	before := mainCompactWindowOf(s.settings(ctx))
	if w == before {
		return &ownChange{summary: "assistant.main_compact_window is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	label := func(l i18n.Lang, w int) string {
		if w == 0 {
			return i18n.T(l, "assistant-settings_tool.main_compact_window_launcher")
		}
		return i18n.T(l, "assistant-settings_tool.main_compact_window_tokens", i18n.Args{"tokens": i18n.TokenCount(int64(w))})
	}
	savedMsg := fmt.Sprintf("assistant.main_compact_window is %d from the next message of the main conversation, and of each leader conversation, while it is idle.", w)
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_main_compact_window", i18n.Args{"before": label(l, before), "after": label(l, w)})
	},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MainCompactWindow = &w; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return savedMsg, nil
		},
		reversible: s.settingsReversible(ctx, before, w, func(v Settings) any { return v.MainCompactWindow },
			func(v *Settings) error { v.MainCompactWindow = &w; return nil }, savedMsg, nil),
	}, nil
}
