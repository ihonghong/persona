package fleetinventory

import (
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
)

// HasRoot checks logical root IDs, which can differ from the machines hosting their segments.
func HasRoot(rows []db.LogicalConversation, machine string) bool {
	for i := range rows {
		if rows[i].MachineID == machine {
			return true
		}
	}
	return false
}

// FoldMachinePresence decides which machines to keep using one logical read, deferred
// until the first machine missing from the physical table. A failed read leaves absence unknown.
func FoldMachinePresence(physicalHas func(string) bool, read func() ([]db.LogicalConversation, error)) func(string) bool {
	load := sync.OnceValues(func() (map[string]struct{}, error) {
		rows, err := read()
		if err != nil {
			return nil, err
		}
		roots := make(map[string]struct{}, len(rows))
		for i := range rows {
			roots[rows[i].MachineID] = struct{}{}
		}
		return roots, nil
	})
	return func(machine string) bool {
		if physicalHas(machine) {
			return true
		}
		roots, err := load()
		_, rooted := roots[machine]
		return err != nil || rooted
	}
}

// ProjectMachines enriches the physical list and appends logical roots whose active
// segments have a physical summary. A physical entry keeps its own resource fields.
func ProjectMachines(out []devices.Summary, rows []db.LogicalConversation, summary func(string) (devices.Summary, bool)) []devices.Summary {
	seen := map[string]bool{}
	for i := range out {
		seen[out[i].ID] = true
		if !out[i].Online {
			if source, ok := summary(out[i].ID); ok && source.Online {
				continue
			}
			if target, live := OnlineTarget(rows, out[i].ID, summary); live {
				out[i].Online = true
				if tm, ok := summary(target); ok {
					out[i].Reachable = tm.Reachable
				}
			}
		}
	}
	for i := range rows {
		c := &rows[i]
		if seen[c.MachineID] {
			continue
		}
		if active, ok := c.Active(); ok {
			if m, ok := summary(active.MachineID); ok {
				m.ID = c.MachineID
				out = append(out, m)
				seen[c.MachineID] = true
			}
		}
	}
	return out
}

// ProjectedSummary returns the physical summary of the first active segment for a root,
// using the root ID in the returned copy.
func ProjectedSummary(rows []db.LogicalConversation, machine string, summary func(string) (devices.Summary, bool)) (devices.Summary, bool) {
	for i := range rows {
		c := &rows[i]
		if c.MachineID == machine {
			if active, ok := c.Active(); ok {
				m, found := summary(active.MachineID)
				m.ID = machine
				return m, found
			}
		}
	}
	return devices.Summary{}, false
}

// OnlineTarget finds an online physical host for a logical root on another machine.
func OnlineTarget(rows []db.LogicalConversation, machine string, summary func(string) (devices.Summary, bool)) (string, bool) {
	for i := range rows {
		c := &rows[i]
		if c.MachineID != machine {
			continue
		}
		if active, ok := c.Active(); ok && active.MachineID != machine {
			if target, found := summary(active.MachineID); found && target.Online {
				return active.MachineID, true
			}
		}
	}
	return "", false
}
