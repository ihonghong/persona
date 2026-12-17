package assistant

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

const navigationKey = navprefshttp.Key

type navigationChangedEvent struct {
	Type string `json:"type"`
	navprefs.Record
}

func (s *Service) navigationRoutes() {
	navprefshttp.Routes(s.handle, func() navprefshttp.Store { return s.store() }, &s.navMu, func(ctx context.Context, changed navprefs.Record) {
		s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: changed})
	})
}

// Older clients automatically add unrecognized cards and sidebar pages. A declaration marked default-hidden belongs
// only to the placement contract, regardless of which client reads these original feeds.
func legacyUIPlacementFeed(places []extmgr.UIPlace) []extmgr.UIPlace {
	return slices.DeleteFunc(places, func(place extmgr.UIPlace) bool {
		return place.DefaultHidden && (place.Placement == "overview_card" || place.Placement == "nav_page")
	})
}

// showInSidebar puts keys in the navigation record's shown (and takes them out of hidden), and tells the apps
// (views/pages_events.go's showPagesInSidebar). Keys there already change nothing; the owner's later arrangement is
// theirs.
func (s *Service) showInSidebar(ctx context.Context, keys []string) error {
	st := s.store()
	if st == nil {
		return errors.New("the sidebar's arrangement needs a database")
	}
	s.navMu.Lock()
	defer s.navMu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(ctx, navigationKey, &n); err != nil {
		return err
	}
	pages := navprefs.Pages{Order: []string{}, Shown: []string{}, Hidden: []string{}}
	if n.Pages != nil {
		pages = *n.Pages
	}
	shown := slices.Clone(pages.Shown)
	for _, k := range keys {
		if !slices.Contains(shown, k) {
			shown = append(shown, k)
		}
	}
	hidden := slices.DeleteFunc(slices.Clone(pages.Hidden), func(k string) bool { return slices.Contains(keys, k) })
	if len(shown) == len(pages.Shown) && len(hidden) == len(pages.Hidden) {
		return nil
	}
	pages.Shown, pages.Hidden = shown, hidden
	if pages.Order == nil {
		pages.Order = []string{}
	}
	if pages.Hidden == nil {
		pages.Hidden = []string{}
	}
	if err := pages.Check(); err != nil {
		return err
	}
	n.Pages = &pages
	if err := st.PutSetting(ctx, navigationKey, n); err != nil {
		return err
	}
	s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: navprefs.Record{Pages: n.Pages}})
	return nil
}
