//go:build darwin

package node

import "github.com/nwverse/persona/server/internal/agentexec/termhost"

func orcaDarwinProcessEnv(raw []byte) ([]byte, bool) {
	return termhost.OrcaDarwinProcessEnv(raw)
}
