package agyprofiletest_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyProfilesRPCConflictAndNotFoundCodes(t *testing.T) {
	home := t.TempDir()
	hub, cleanup := startNodePeer(t, home)
	defer cleanup()

	var view assistantwire.AgyProfiles
	var rpcErr *rpc.Error

	// Before any profile registry exists, PATCH and DELETE must return not_found (not 502).
	for _, tc := range []struct {
		method string
		change assistantwire.AgyProfileChange
	}{
		{assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfileChange{ID: "missing", Enabled: proto.BoolFalse}},
		{assistantwire.AgyProfilesDeleteRPC, assistantwire.AgyProfileChange{ID: "missing"}},
	} {
		err := hub.Call(t.Context(), tc.method, tc.change, &view)
		if !errors.As(err, &rpcErr) || rpcErr.Code != "not_found" {
			t.Fatalf("%s before registry exists = %v, want rpc.Error code=not_found", tc.method, err)
		}
	}

	if err := hub.Call(t.Context(), assistantwire.AgyProfilesAddRPC, assistantwire.AgyProfileChange{ID: "work"}, &view); err != nil {
		t.Fatal(err)
	}

	// Adding a duplicate profile ID must return already_exists (409), not agy_profile_change_failed (502).
	err := hub.Call(t.Context(), assistantwire.AgyProfilesAddRPC, assistantwire.AgyProfileChange{ID: "work"}, &view)
	if !errors.As(err, &rpcErr) || rpcErr.Code != "already_exists" {
		t.Fatalf("duplicate add = %v, want rpc.Error code=already_exists", err)
	}

	// Deleting an unknown profile must return not_found without creating a login lock file on disk.
	err = hub.Call(t.Context(), assistantwire.AgyProfilesDeleteRPC, assistantwire.AgyProfileChange{ID: "never"}, &view)
	if !errors.As(err, &rpcErr) || rpcErr.Code != "not_found" {
		t.Fatalf("delete unknown profile = %v, want rpc.Error code=not_found", err)
	}
	neverLock := filepath.Join(home, ".persona", "agy-profiles", "never.login.lock")
	if _, err := os.Stat(neverLock); !os.IsNotExist(err) {
		t.Fatalf("not_found delete created login lock file: %v", err)
	}

	// CLI non-purge removal keeps the directory on disk; a subsequent RPC delete must still return not_found.
	if err := node.RemoveAgyProfile(home, "work", false); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(home, ".persona", "agy-profiles", "work")
	if _, err := os.Stat(workDir); err != nil {
		t.Fatalf("non-purge remove unexpectedly deleted profile dir: %v", err)
	}
	workLock := filepath.Join(home, ".persona", "agy-profiles", "work.login.lock")
	_ = os.Remove(workLock)
	err = hub.Call(t.Context(), assistantwire.AgyProfilesDeleteRPC, assistantwire.AgyProfileChange{ID: "work"}, &view)
	if !errors.As(err, &rpcErr) || rpcErr.Code != "not_found" {
		t.Fatalf("RPC delete on unregistered leftover dir = %v, want rpc.Error code=not_found", err)
	}
	if _, err := os.Stat(workLock); !os.IsNotExist(err) {
		t.Fatalf("not_found RPC delete recreated login lock file: %v", err)
	}

	// CLI purge must still clean up the leftover directory for an unregistered profile.
	if err := node.RemoveAgyProfile(home, "work", true); err != nil {
		t.Fatalf("CLI purge of leftover unregistered directory failed: %v", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("CLI purge left directory behind: %v", err)
	}

	// CLI purge on a completely absent profile returns ErrNotFound without creating a lock file.
	if err := node.RemoveAgyProfile(home, "never", true); !errors.Is(err, profile.ErrNotFound) {
		t.Fatalf("CLI purge of absent profile = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(neverLock); !os.IsNotExist(err) {
		t.Fatalf("not_found CLI purge created login lock file: %v", err)
	}

	// Missing home during pool_mode PATCH must not be misclassified as profile not_found.
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	err = hub.Call(t.Context(), assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfileChange{PoolMode: assistantwire.AgyPoolExplicit}, &view)
	if !errors.As(err, &rpcErr) || rpcErr.Code != "agy_profile_change_failed" {
		t.Fatalf("pool_mode patch with missing home = %v, want agy_profile_change_failed", err)
	}
}
