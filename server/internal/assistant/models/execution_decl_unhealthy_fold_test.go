package models

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNotLoggedInWithoutSignedOutStillBlocks(t *testing.T) {
	now := time.Now().UTC()
	for _, source := range []string{HealthSourceStart, HealthSourceCheck} {
		for _, tc := range []struct {
			name            string
			checked, signed time.Time
			block           bool
		}{
			{"recent", now.Add(-HealthSignedOutTrust + time.Second), time.Time{}, true},
			{"expired", now.Add(-HealthSignedOutTrust), time.Time{}, false},
			{"missing", time.Time{}, time.Time{}, false},
			{"confirmed", time.Time{}, now, true},
			{"old confirmation", time.Time{}, now.Add(-HealthSignedOutTrust), false},
			{"future", now.Add(time.Hour), time.Time{}, false},
		} {
			rec := LauncherHealth{Machine: "alpha", Agent: "agy", Launcher: "agy", ChannelKind: proto.ChannelNative, Channel: proto.NativeChannel("agy"), State: HealthNotLoggedIn, Source: source, CheckedAt: tc.checked, SignedOutAt: tc.signed}
			var d ExecDecl
			d.foldDispatchHealth(rec, now)
			if d.channelNotLoggedIn["alpha"][rec.Channel] != tc.block || len(d.unhealthyPairs) != 0 {
				t.Fatalf("%s %s: %+v", source, tc.name, d)
			}
		}
	}
}
func TestNonNativeAuthFailureExpires(t *testing.T) {
	now := time.Now()
	for _, kind := range []proto.ChannelKind{proto.ChannelExternalShell, proto.ChannelManaged, ""} {
		for _, age := range []time.Duration{0, HealthStale - time.Second, HealthStale, HealthStale * 2} {
			var d ExecDecl
			d.foldDispatchHealth(LauncherHealth{Machine: "alpha", Agent: "agy", ChannelKind: kind, Channel: "shell:work", State: HealthNotLoggedIn, CheckedAt: now.Add(-age)}, now)
			if len(d.channelNotLoggedIn) != 0 || (len(d.unhealthyPairs["alpha"]) == 1) != (age < HealthStale) {
				t.Fatalf("kind %s age %s: %+v", kind, age, d)
			}
		}
	}
}

func TestWithDeferUnhealthyWhen(t *testing.T) {
	base := context.Background()
	if deferUnhealthy(base) || deferUnhealthy(WithDeferUnhealthyWhen(base, false)) {
		t.Fatal("deferUnhealthy should be false by default and when disabled")
	}
	if !deferUnhealthy(WithDeferUnhealthyWhen(base, true)) {
		t.Fatal("deferUnhealthy should be true when enabled")
	}
}
