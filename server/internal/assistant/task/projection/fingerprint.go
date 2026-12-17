package projection

import (
	"crypto/sha256"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Fingerprint is the stable digest of one Core summary together with its contribution to the list counts. The task
// revision and the live push change marker use it so a field or count change invalidates the cached revision.
func Fingerprint(task assistantwire.TaskSummary) [32]byte {
	var counts assistantwire.TaskListCounts
	Count(&counts, task.Phase)
	raw, _ := json.Marshal(struct {
		assistantwire.TaskSummary
		assistantwire.TaskListCounts
	}{task, counts})
	return sha256.Sum256(raw)
}
