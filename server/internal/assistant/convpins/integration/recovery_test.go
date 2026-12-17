package integration_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestHandoffConcurrentEditPostgres(t *testing.T) {
	for _, key := range []string{settings.ProfileKey, settings.DirectionsKey} {
		t.Run(key, func(t *testing.T) {
			st, conn, _ := postgres(t)
			ids := []string{"dir-a", "dir-b"}
			seedProfileRaw(t, st, "main", ids)
			g.Put(t, st, settings.DirectionsKey, map[string]map[string]string{"dir-a": {"machine_id": "mac", "name": "First"}, "dir-b": {"machine_id": "mac"}})
			svc, node := newHandoffService(t, st, idleAssistant("main"), idleAssistant("dir-a"), idleAssistant("dir-b"))
			node.beforeStart = func() {
				if !slices.Equal(readLeaderIDs(t, st), ids) {
					t.Fatal("source moved before confirmation")
				}
				if key == settings.ProfileKey {
					ids = []string{"dir-b", "dir-a"}
					seedProfileRaw(t, st, "main", ids)
				} else {
					g.Put(t, st, key, map[string]map[string]string{"dir-a": {"machine_id": "mac", "name": "Edited"}, "dir-b": {"machine_id": "mac"}})
				}
			}
			postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{}, http.StatusConflict)
			if got := readLeaderIDs(t, st); !slices.Equal(got, ids) {
				t.Fatalf("leaders = %v want %v", got, ids)
			}
			var dirs map[string]struct {
				Name    string `json:"name"`
				EndedAt string `json:"ended_at"`
			}
			if _, err := st.Setting(t.Context(), settings.DirectionsKey, &dirs); err != nil || len(dirs) != 2 || dirs["dir-a"].EndedAt != "" || key == settings.DirectionsKey && dirs["dir-a"].Name != "Edited" {
				t.Fatalf("direction edit lost: %+v %v", dirs, err)
			}
			var count int
			if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM settings WHERE key IN ($1,$2) AND value <> '{}'::jsonb`, convpins.ArchiveKey, convpins.DirectionHandoffsKey).Scan(&count); err != nil || count != 0 {
				t.Fatalf("archive or pending handoff changed: %d %v", count, err)
			}
		})
	}
}
