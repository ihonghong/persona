// Package spacework contains the small, state-independent decisions shared by Space task placement and conversation
// attribution. The Assistant service supplies device, trust and registry facts; this package does not read them.
//
//persona:layer library
package spacework

// RemoteHostAllowed reports whether an ordinary Space may use another computer for a managed task workspace.
// Sensitive Spaces and Health stay on their existing host. The target must be online, confirmed and outside the
// retired work-machine designation.
func RemoteHostAllowed(space string, sensitive, health, online, pending, legacyWork bool) bool {
	return space != "" && !sensitive && !health && online && !pending && !legacyWork
}

// Collect loads each origin computer's ID group once and merges the returned values by conversation ID. load is
// responsible for one computer and its group; a missing result simply contributes no entry.
func Collect[T any](primary string, ids []string, origins map[string]string, load func(machine string, ids []string) map[string]T) map[string]T {
	order, groups := GroupsByOrigin(primary, ids, origins)
	out := map[string]T{}
	for _, machine := range order {
		for id, value := range load(machine, groups[machine]) {
			out[id] = value
		}
	}
	return out
}

// GroupsByOrigin joins ids with their origin computer and keeps the primary group first in the returned order. IDs
// without an origin stay in the primary group. The map values are deduplicated by ID.
func GroupsByOrigin(primary string, ids []string, origins map[string]string) (order []string, groups map[string][]string) {
	groups = map[string][]string{}
	seen := map[string]bool{}
	add := func(machine, id string) {
		if machine == "" {
			machine = primary
		}
		key := machine + "\x00" + id
		if id == "" || seen[key] {
			return
		}
		seen[key] = true
		if _, ok := groups[machine]; !ok {
			order = append(order, machine)
		}
		groups[machine] = append(groups[machine], id)
	}
	for _, id := range ids {
		add(origins[id], id)
	}
	if _, ok := groups[primary]; !ok && len(ids) > 0 {
		order = append([]string{primary}, order...)
		groups[primary] = nil
	}
	return order, groups
}
