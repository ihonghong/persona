package autocompact

import "github.com/nwverse/persona/server/internal/db"

// Spaces uses the durable registration, never a caller-supplied path or role.
func Spaces(rows []db.SpaceConversation, target string, local, public, denyMainRead func(string) bool) []string {
	var ids []string
	allowed := map[string]bool{}
	for _, r := range rows {
		if r.MachineID == "" || r.SessionID == "" || target != "" && target != r.SessionID || r.Space == "" || r.Deleted || r.Archived || !local(r.MachineID) {
			continue
		}
		ok, known := allowed[r.Space]
		if !known {
			ok = public(r.Space) && !denyMainRead(r.Space)
			allowed[r.Space] = ok
		}
		if ok {
			ids = append(ids, r.SessionID)
		}
	}
	return ids
}
