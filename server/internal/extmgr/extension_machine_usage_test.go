package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

func init() {
	if os.Getenv("PERSONA_TEST_EXTENSION_USAGE") != "1" {
		return
	}
	var hub *ext.Hub
	ext.Main(ext.Program{ID: os.Getenv("PERSONA_EXTENSION_ID"), Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, client *ext.Hub) (map[string]any, error) {
			hub = client
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"probe": func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method == "snapshot" {
				return hub.MachineUsageSnapshot(ctx, wire.MachineUsageParams{MachineID: "here"})
			}
			var result json.RawMessage
			err := hub.Call(ctx, "machines.usage_snapshot", raw, &result)
			return result, err
		}},
	})
	os.Exit(0)
}

const usageGrant = `{"hub":["machines.usage.read"]}`

func usageManager(t *testing.T, prepare prepareLocalUsage) *Manager {
	t.Helper()
	manager := newTestManager(t)
	manager.store = &spacesMigrationTestStore{extensionStore: newExtensionStore()}
	manager.localUsage.prepare = prepare
	for _, config := range []MachineConfig{{ID: "here", Name: "alias", Kind: "local"}, {ID: "away", Kind: "link"}} {
		machine := &Machine{cfg: config}
		manager.machines = append(manager.machines, machine)
		manager.byID[config.ID] = machine
	}
	startTestExtensions(t, manager)
	return manager
}

func startUsageProcess(t *testing.T, manager *Manager, id, permissions, selected string) *hubExtension {
	t.Helper()
	startRPCFixture(t, manager, id, "PERSONA_TEST_EXTENSION_USAGE", `"permissions":`+permissions+`,
		"configuration":{"type":"object","properties":{"usage_machine":{"type":"string","format":"machine"}}}`)
	programs := manager.extensions
	if selected != "" {
		before := programs.get(id)
		config, _ := json.Marshal(map[string]string{usageMachineField: selected})
		if err := programs.reg.SetConfig(t.Context(), id, config, "app"); err != nil {
			t.Fatal(err)
		}
		waitLong(t, "configured usage process", func() bool {
			after := programs.get(id)
			return after != nil && after != before && after.proc != nil && after.proc.Ready()
		})
	}
	return programs.get(id)
}

func localUsageSessionFixture(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home, "PERSONA_HOME": filepath.Join(home, ".persona"),
		"PERSONA_NODE_SESSION_DIR": "", "CLAUDE_CONFIG_DIR": "", "XDG_DATA_HOME": "",
		"PI_CODING_AGENT_DIR": "", "ANTIGRAVITY_CLI_CONFIG_DIR": "", "PERSONA_OPENCODE_DB": "",
	} {
		t.Setenv(name, value)
	}
	cwd := filepath.Join(home, "project")
	path := filepath.Join(home, ".pi", "agent", "sessions", "project", "time_session.jsonl")
	for _, dir := range []string{cwd, filepath.Dir(path)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := json.Marshal(map[string]string{"type": "session", "cwd": cwd})
	next := `{"type":"message","id":"step","timestamp":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) +
		`","message":{"role":"assistant","model":"gpt-5.4","usage":{"input":10,"cacheRead":90}}}`
	if err := os.WriteFile(path, []byte(string(first)+"\n"+next+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMachineUsageProcess(t *testing.T) {
	localUsageSessionFixture(t)
	manager := usageManager(t, usagemeterlocal.PrepareLocalUsage)
	program := startUsageProcess(t, manager, "usage-reader", usageGrant, "here")
	var result wire.MachineUsageSnapshot
	if err := program.proc.Call(t.Context(), "probe.snapshot", nil, &result); err != nil {
		t.Fatal(err)
	}
	if result.Truncated || result.AsOf.IsZero() || len(result.Entries) != 1 {
		t.Fatalf("unexpected snapshot: %+v", result)
	}
	entry := result.Entries[0]
	if entry.Engine != "pi" || entry.Model != "gpt-5.4" || entry.GapMs != nil || entry.Input != 10 || entry.CacheRead != 90 {
		t.Fatalf("unexpected usage: %+v", entry)
	}
	if out, err := program.proc.Spec().Handle(t.Context(), "machines.usage_snapshot", json.RawMessage(`{"machine_id":"here"}`)); out != nil || err == nil {
		t.Fatal("call without a process generation read the cached snapshot")
	}
}

func TestMachineUsageAccess(t *testing.T) {
	var probes atomic.Int32
	manager := usageManager(t, func([]string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
		probes.Add(1)
		return [32]byte{}, nil, errors.New("private/path")
	})
	check := func(program *hubExtension, body, code string) {
		t.Helper()
		var raw json.RawMessage
		err := program.proc.Call(t.Context(), "probe.raw", json.RawMessage(body), &raw)
		var failure *rpc.Error
		if !errors.As(err, &failure) || failure.Code != code || len(raw) != 0 || len(failure.Data) != 0 || strings.Contains(err.Error(), "private") {
			t.Fatalf("%s: expected %s, got %s %v", body, code, raw, err)
		}
	}
	for _, test := range []struct{ id, grant, selected, target string }{
		{"no-scope", `{}`, "here", "here"},
		{"legacy-scope", `{"hub_api":true}`, "here", "here"},
		{"inventory", `{"hub":["machines.read"]}`, "here", "here"},
		{"unselected", usageGrant, "", "here"},
		{"remote", usageGrant, "away", "away"},
		{"unknown", usageGrant, "missing", "missing"},
		{"wrong-computer", usageGrant, "away", "here"},
		{"alias", usageGrant, "alias", "here"},
	} {
		program := startUsageProcess(t, manager, test.id, test.grant, test.selected)
		if test.id == "alias" {
			manager.fixMachineSettings(t.Context(), manager.extensions.reg)
		}
		check(program, `{"machine_id":"`+test.target+`"}`, extension.CodePermissionDenied)
	}
	startRPCFixture(t, manager, "default-machine", "PERSONA_TEST_EXTENSION_USAGE", `"permissions":`+usageGrant+`,
		"configuration":{"type":"object","properties":{"usage_machine":{"type":"string","format":"machine","default":"here"}}}`)
	check(manager.extensions.get("default-machine"), `{"machine_id":"here"}`, extension.CodePermissionDenied)
	program := startUsageProcess(t, manager, "reader", usageGrant, "here")
	for _, body := range []string{`{}`, `{"machine_id":""}`, `{"machine_id":"../here"}`, `{"machine_id":"here","path":"/"}`,
		`{"machine_id":"here","command":"anything"}`, `{"machine_id":"here","from":0}`, `{"machine_id":"` + strings.Repeat("a", 257) + `"}`} {
		check(program, body, "invalid_params")
	}
	if probes.Load() != 0 {
		t.Fatal("unauthorized request reached the collector")
	}
	check(program, `{"machine_id":"here"}`, "usage_unavailable")
}

func TestMachineUsageRetiredDuringScan(t *testing.T) {
	for _, change := range []string{"disable", "deselect", "restart", "machine"} {
		t.Run(change, func(t *testing.T) {
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			scan := func(ctx context.Context, start, end time.Time) ([]tokenuse.Record, error) {
				if end.Sub(start) != usageWindow {
					t.Errorf("unbounded scan: %v", end.Sub(start))
				}
				entered <- context.WithoutCancel(ctx)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil, nil
			}
			manager := usageManager(t, func([]string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
				return [32]byte{}, scan, nil
			})
			const id = "reader"
			program := startUsageProcess(t, manager, id, usageGrant, "here")
			generation := program.proc.Generation()
			done := make(chan error, 1)
			go func() {
				var result json.RawMessage
				done <- program.proc.Call(t.Context(), "probe.snapshot", nil, &result)
			}()
			var captured context.Context
			select {
			case captured = <-entered:
			case err := <-done:
				t.Fatalf("scan not reached: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("scan not reached")
			}
			registry := manager.extensions.reg
			var err error
			switch change {
			case "disable":
				err = registry.SetEnabled(t.Context(), id, false, "app")
			case "deselect":
				err = registry.SetConfig(t.Context(), id, json.RawMessage(`{}`), "app")
			case "restart":
				program.proc.Restart()
				waitLong(t, "new process generation", func() bool { return program.proc.Generation() > generation })
			case "machine":
				machine := manager.machineByID("here")
				config := machine.config()
				config.Kind = "link"
				machine.listed.Store(&config)
			}
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil {
				t.Fatal("retired process received a result")
			}
			out, err := program.proc.Spec().Handle(captured, "machines.usage_snapshot", json.RawMessage(`{"machine_id":"here"}`))
			var denied *rpc.Error
			if out != nil || !errors.As(err, &denied) || denied.Code != extension.CodePermissionDenied {
				t.Fatalf("retired process replay: %v %v", out, err)
			}
		})
	}
}

func TestMachineUsageProjection(t *testing.T) {
	end := time.Now().UTC()
	makeRecord := func(age time.Duration, session, key string) tokenuse.Record {
		var record tokenuse.Record
		record.TimeNanos, record.Agent, record.Session, record.Key = end.Add(-age).UnixNano(), "codex", session, key
		record.Model, record.Input = "/private/model", 1
		return record
	}
	prior := makeRecord(usageWindow+time.Hour, "private", "before")
	first := makeRecord(usageWindow, "private", "one")
	fork := makeRecord(usageWindow, "/private/fork", "one")
	last := makeRecord(time.Hour, "/private/fork", "two")
	last.Input, last.CacheRead, last.CacheWrite, last.Output = 11, 22, 33, 44
	unknown := makeRecord(time.Minute, "private", "unknown")
	unknown.Agent = "/private/engine"
	raw := projectMachineUsage([]tokenuse.Record{last, prior, first, fork, unknown, makeRecord(0, "private", "late")}, end)
	var snapshot wire.MachineUsageSnapshot
	if strings.Contains(string(raw), "private") || wire.ValidateResult("machines.usage_snapshot", raw) != nil || json.Unmarshal(raw, &snapshot) != nil || len(snapshot.Entries) != 2 {
		t.Fatalf("unsafe or incomplete result: %s", raw)
	}
	before, after := snapshot.Entries[0], snapshot.Entries[1]
	if before.Model != "other" || before.GapMs == nil || *before.GapMs != time.Hour.Milliseconds() || after.GapMs == nil ||
		*after.GapMs != (usageWindow-time.Hour).Milliseconds() || after.Input != 11 || after.CacheRead != 22 || after.CacheWrite != 33 || after.Output != 44 {
		t.Fatalf("incorrect projection: %s", raw)
	}
	for _, large := range []bool{false, true} {
		records := make([]tokenuse.Record, usageMaxEntries+1)
		for index := range records {
			records[index] = makeRecord(time.Duration(len(records)-index)*time.Second, "private", "")
			if large {
				records[index].Input, records[index].Output = 1<<53-1, 1<<53-1
				records[index].CacheRead, records[index].CacheWrite = 1<<53-1, 1<<53-1
			}
		}
		raw = projectMachineUsage(records, end)
		if len(raw) > usageMaxBytes || json.Unmarshal(raw, &snapshot) != nil || !snapshot.Truncated || len(snapshot.Entries) > usageMaxEntries || len(snapshot.Entries) == 0 ||
			snapshot.Entries[len(snapshot.Entries)-1].AgeMs != 1000 {
			t.Fatalf("bounded suffix: %d bytes, %d entries", len(raw), len(snapshot.Entries))
		}
		if !large && len(snapshot.Entries) != usageMaxEntries || large && len(snapshot.Entries) == usageMaxEntries {
			t.Fatalf("wrong bound applied: large=%t, %d entries", large, len(snapshot.Entries))
		}
	}
}

func TestMachineUsageSourceBounds(t *testing.T) {
	localUsageSessionFixture(t)
	manager := newTestManager(t)
	store := &spacesMigrationTestStore{extensionStore: newExtensionStore()}
	manager.store = store
	manager.localUsage.prepare = func([]string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
		return [32]byte{}, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error) {
			return make([]tokenuse.Record, usageMaxRecords+1), nil
		}, nil
	}
	if manager.readMachineUsage(t.Context(), "here") != nil {
		t.Fatal("oversized scan treated as a valid snapshot")
	}
	manager.localUsage.prepare = usagemeterlocal.PrepareLocalUsage
	if manager.readMachineUsage(t.Context(), "here") == nil {
		t.Fatal("expected a cacheable snapshot")
	}
	store.tracks = []db.Track{{DirName: "../private"}}
	if manager.readMachineUsage(t.Context(), "here") != nil {
		t.Fatal("out-of-scope track allowed a cache hit")
	}
}

func TestMachineUsagePrivacyScope(t *testing.T) {
	manager := newTestManager(t)
	store := &spacesMigrationTestStore{extensionStore: newExtensionStore(), tracks: []db.Track{{DirName: "private"}}}
	manager.store = store
	var scope [32]byte
	scans := 0
	manager.localUsage.prepare = func(tracks []string) ([32]byte, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error), error) {
		if !slices.Equal(tracks, []string{"private"}) {
			t.Fatalf("missing exclusions: %q", tracks)
		}
		return scope, func(context.Context, time.Time, time.Time) ([]tokenuse.Record, error) {
			scans++
			if scans == 2 {
				scope[0]++
			}
			return nil, nil
		}, nil
	}
	for index, want := range []bool{true, true, false, true} {
		if index == 2 {
			scope[0]++
		}
		if got := manager.readMachineUsage(t.Context(), "here"); (got != nil) != want {
			t.Fatalf("unexpected snapshot: %s after %d scans", got, scans)
		}
	}
	if scans != 3 {
		t.Fatalf("expected one cache hit, got %d scans", scans)
	}
}
