package codexdesktop

import "github.com/nwverse/persona/server/internal/proto"

// SlotSessions numbers each desktop project's threads newest first (thread ids
// are time-ordered), as the App lists them. The list is sorted by session id,
// oldest first; only codex_app rows are numbered.
func SlotSessions(list []proto.Session) {
	next := map[string]int{}
	for i := len(list) - 1; i >= 0; i-- {
		s := &list[i]
		if s.SpaceKind != "codex_app" {
			continue
		}
		s.SlotIndex = int32(next[s.SpaceID])
		next[s.SpaceID]++
	}
}
