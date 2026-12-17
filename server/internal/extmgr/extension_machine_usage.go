package extmgr

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

const (
	usageMachineField = "usage_machine"
	usageWindow       = 7 * 24 * time.Hour
	usageMaxRecords   = 65536
	usageMaxEntries   = 8192
	usageMaxBytes     = 1 << 20
)

type prepareLocalUsage func([]string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error)

var usageProvider atomic.Pointer[prepareLocalUsage]

func ProvideLocalUsage(prepare prepareLocalUsage) {
	usageProvider.Store(&prepare)
}

func (ps *extensions) machineUsageSnapshot(ctx context.Context, run *extension.Extension, runtime *hubExtension, epoch *uint64, params json.RawMessage) (any, error) {
	var query wire.MachineUsageParams
	if len(params) > 256 || wire.ValidateJSON("MachineUsageParams", params) != nil || json.Unmarshal(params, &query) != nil {
		return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "invalid machine usage request"}
	}
	allowed := func() bool {
		if ps.reg == nil || ps.h == nil || epoch == nil {
			return false
		}
		id := run.Record.ID
		current, liveEpoch := ps.reg.SnapshotExactWithSettingsEpoch(id)
		if liveEpoch != *epoch || liveEpoch%2 != 0 || !sameExtensionRevision(current, run) ||
			current.Record.StorageKey() != run.Record.StorageKey() || !current.Record.UsesPublicRuntime() || current.Record.Remote != nil ||
			current.Record.InstalledAt.IsZero() || !current.Record.Enabled || current.Problem != "" ||
			!slices.Contains(run.Record.Granted.Hub, extension.ScopeMachineUsageRead) ||
			!slices.Contains(current.Record.Granted.Hub, extension.ScopeMachineUsageRead) ||
			!slices.Contains(current.Manifest.Permissions.Hub, extension.ScopeMachineUsageRead) ||
			ps.runtimeAt(id) != runtime || runtime.proc == nil || !runtime.proc.OwnsInvocation(ctx) {
			return false
		}
		if current.Schema == nil || !slices.ContainsFunc(current.Schema.Fields, func(field extension.Field) bool {
			return field.Name == usageMachineField && field.Type == "string" && field.Format == "machine" && len(field.Default) == 0
		}) {
			return false
		}
		var saved map[string]json.RawMessage
		var chosen wire.UsageMachineID
		if json.Unmarshal(current.Record.Config, &saved) != nil || json.Unmarshal(saved[usageMachineField], &chosen) != nil || chosen != query.MachineID {
			return false
		}
		machine := ps.h.machineByID(string(chosen))
		return machine != nil && machine.config().Kind == "local"
	}
	denied := &rpc.Error{Code: extension.CodePermissionDenied, Message: "machine usage requires explicit access to the selected local computer"}
	if !allowed() {
		return nil, denied
	}
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := ps.h.readMachineUsage(read, query.MachineID)
	if !allowed() {
		return nil, denied
	}
	if out == nil || read.Err() != nil {
		return nil, &rpc.Error{Code: "usage_unavailable", Message: "machine usage is unavailable"}
	}
	return out, nil
}

func (manager *Manager) usageTrackDirs(ctx context.Context) ([]string, bool) {
	store, ok := manager.store.(interface {
		Tracks(context.Context) ([]db.Track, error)
	})
	if !ok {
		return nil, false
	}
	tracks, err := store.Tracks(ctx)
	if err != nil {
		return nil, false
	}
	var dirs []string
	for _, track := range tracks {
		if track.DirName == "" && !track.Builtin {
			if !identity.ValidTrackSlug(track.Slug) {
				return nil, false
			}
			dirs = append(dirs, filepath.Join(identity.TracksDirName(manager.opts.ManagerID), track.Slug))
		} else if track.DirName != "" {
			dirs = append(dirs, track.DirName)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), true
}

type machineUsageCache struct {
	mu      sync.Mutex
	prepare prepareLocalUsage
	machine wire.UsageMachineID
	scope   [32]byte
	until   time.Time
	data    json.RawMessage
}

func (manager *Manager) readMachineUsage(ctx context.Context, machine wire.UsageMachineID) json.RawMessage {
	cache := &manager.localUsage
	if !cache.mu.TryLock() {
		return nil
	}
	defer cache.mu.Unlock()
	tracks, ok := manager.usageTrackDirs(ctx)
	if !ok || cache.prepare == nil || ctx.Err() != nil {
		return nil
	}
	scope, scan, err := cache.prepare(tracks)
	if err != nil {
		return nil
	}
	now := time.Now().UTC()
	if cache.machine == machine && cache.scope == scope && now.Before(cache.until) {
		return cache.data
	}
	records, err := scan(ctx, now.Add(-usageWindow), now)
	if err != nil || ctx.Err() != nil || len(records) > usageMaxRecords {
		return nil
	}
	data := projectMachineUsage(records, now)
	tracks, ok = manager.usageTrackDirs(ctx)
	if !ok || ctx.Err() != nil {
		return nil
	}
	current, _, err := cache.prepare(tracks)
	if err != nil || current != scope {
		return nil
	}
	cache.machine, cache.scope, cache.until, cache.data = machine, scope, now.Add(time.Minute), data
	return data
}

func projectMachineUsage(records []tokenuse.Record, end time.Time) json.RawMessage {
	slices.SortStableFunc(records, func(left, right tokenuse.Record) int {
		if left.TimeNanos < right.TimeNanos {
			return -1
		}
		if left.TimeNanos > right.TimeNanos {
			return 1
		}
		return 0
	})
	prior := make(map[[2]string]time.Time)
	seen := make(map[string]bool)
	snapshot := wire.MachineUsageSnapshot{AsOf: end, Entries: make([]wire.MachineUsageEntry, 0, min(len(records), usageMaxEntries))}
	for _, record := range records {
		engine := wire.MachineUsageEngine(record.Agent)
		if !engine.Valid() || record.More || record.Zero() || record.Session == "" || record.TimeNanos == 0 {
			continue
		}
		recordTime := time.Unix(0, record.TimeNanos).UTC()
		if !recordTime.Before(end) ||
			min(record.Input, record.Output, record.CacheRead, record.CacheWrite) < 0 || max(record.Input, record.Output, record.CacheRead, record.CacheWrite) > 1<<53-1 {
			continue
		}
		session := [2]string{record.Agent, record.Session}
		previous := prior[session]
		prior[session] = recordTime
		if record.Key != "" {
			if seen[record.Key] {
				continue
			}
			seen[record.Key] = true
		}
		age := end.Sub(recordTime)
		if age > usageWindow {
			continue
		}
		model := wire.MachineUsageModel(record.Model)
		if !model.Valid() {
			model = wire.MachineUsageModelOther
		}
		entry := wire.MachineUsageEntry{Engine: engine, Model: model, AgeMs: ceilMillis(age),
			Input: record.Input, Output: record.Output, CacheRead: record.CacheRead, CacheWrite: record.CacheWrite}
		if !previous.IsZero() {
			gap := ceilMillis(min(usageWindow, recordTime.Sub(previous)))
			entry.GapMs = &gap
		}
		snapshot.Entries = append(snapshot.Entries, entry)
	}
	if count := len(snapshot.Entries); count > usageMaxEntries {
		snapshot.Entries, snapshot.Truncated = snapshot.Entries[count-usageMaxEntries:], true
	}
	for {
		data, _ := json.Marshal(snapshot)
		if len(data) <= usageMaxBytes {
			return data
		}
		snapshot.Entries, snapshot.Truncated = snapshot.Entries[len(snapshot.Entries)/2:], true
	}
}

func ceilMillis(duration time.Duration) int64 {
	return (duration + time.Millisecond - 1).Milliseconds()
}
