package actionbatchhost

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Deliveries records successful RPC acknowledgements only. It cannot
// authorize requests or recover an approval lost on a node restart.
type Deliveries struct {
	mu   sync.Mutex
	acks map[wireids.InteractionID]delivery
}

type delivery struct {
	machine wireids.MachineID
	until   time.Time
}

func (d *Deliveries) received(b proto.ActionBatch) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.acks == nil {
		d.acks = make(map[wireids.InteractionID]delivery)
	}
	now := time.Now()
	for id, v := range d.acks {
		if !now.Before(v.until) {
			delete(d.acks, id)
		}
	}
	d.acks[b.InteractionID] = delivery{b.MachineID, b.ExpiresAt}
}

// Confirmed uses the authenticated connection's machine, never a claimed origin.
func (d *Deliveries) Confirmed(machine string, raw json.RawMessage) bool {
	var id wireids.InteractionID
	if json.Unmarshal(raw, &id) != nil || id == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.acks[id]
	return ok && machine == string(v.machine) && time.Now().Before(v.until)
}
