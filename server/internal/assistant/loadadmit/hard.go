package loadadmit

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/runtimebusy"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Violation is one existing hard-line refusal. The root turns it into the localized *i18n.Message
// and records it on the placement report.
type Violation struct {
	key  string
	args i18n.Args
}

// Key is the localization message key.
func (v Violation) Key() string { return v.key }

// Args are the message's localization arguments.
func (v Violation) Args() i18n.Args { return v.args }

func violation(key string, args i18n.Args) Violation { return Violation{key: key, args: args} }

// CoreViolations evaluates memory, swap, working-session/process and load lines in the same order
// as the original root gate. working/hasWorking are the fleet's session count and whether a fresh
// snapshot exists; when present they replace the node's process count. claims are starts already
// admitted but not yet visible in the sample. maxProcs zero means automatic (no fixed process cap).
func CoreViolations(f ResourceFacts, minMemory int64, maxProcs int, loadPerCore, maxSwap float64,
	claims, working int, hasWorking bool) []Violation {
	var out []Violation
	if f.available < minMemory {
		out = append(out, violation("assistant-tasks.admission_memory", i18n.Args{
			"available": admissionline.HumanBytes(f.available), "limit": admissionline.HumanBytes(minMemory)}))
	}
	if key, args := admissionline.Swap(f.os, f.available, f.memTotal, f.swapUsed, f.swapTotal, maxSwap); key != "" {
		out = append(out, violation(key, args))
	}
	procs := f.claudeProcs
	if hasWorking {
		procs = &working
	}
	if procs != nil && maxProcs > 0 && *procs+claims >= maxProcs {
		out = append(out, violation("assistant-tasks.admission_procs", i18n.Args{
			"count": *procs + claims, "limit": maxProcs}))
	}
	if admissionline.EnforcesLoadGate(f.os) && f.load1 != nil && *f.load1 > float64(f.cores)*loadPerCore {
		out = append(out, violation("assistant-tasks.admission_load", i18n.Args{
			"load": fmt.Sprintf("%.1f", *f.load1), "cores": f.cores, "multiplier": loadPerCore}))
	}
	return out
}

// PoolViolations evaluates the launcher runtime worker-pool line. Without a launcher or a pool
// naming it, the line is skipped.
func PoolViolations(pools []proto.RuntimePool, launcher string) []Violation {
	busy, limit, full := runtimebusy.FullPool(pools, launcher)
	if !full {
		return nil
	}
	return []Violation{violation("assistant-tasks.admission_runtime_pool_full", i18n.Args{
		"launcher": launcher, "busy": busy, "limit": limit})}
}

// DiskViolations evaluates the optional free-disk floor. It runs after the machine-health line,
// matching the original gate's order.
func DiskViolations(f ResourceFacts, minFreeDisk int64) []Violation {
	key, args := admissionline.FreeDisk(f.disks, minFreeDisk)
	if key == "" {
		return nil
	}
	return []Violation{violation(key, args)}
}
