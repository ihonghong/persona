//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// Synthetic examples of the CLI's complete error lines; no provider is called.
	agyQuotaFailure   = "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m."
	unknownModelError = "Error: Unknown model ID: synthetic-model"
)

func TestLimitFallbackAgyQuota(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	t.Run("classification and relative reset", func(t *testing.T) {
		got := limitOfTurn(proto.Session{TurnError: agyQuotaFailure, UpdatedAt: at})
		if got.TurnErrorKind != proto.TurnErrorUsageLimit || got.TurnErrorResetsAt == nil || !got.TurnErrorResetsAt.Equal(at.Add(2*time.Hour+30*time.Minute)) {
			t.Fatalf("agy quota was not decorated: %+v", got)
		}
	})

	t.Run("configured order and continuation", func(t *testing.T) {
		r, sends := newLimitFallbackRig(t)
		ctx := context.Background()
		setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = []string{"unusable", "limited", "sub", "backup"} })
		setGatewayHealth(r.s, "server", "unusable")
		setLimitHealth(r.s, "limited", time.Now().Add(3*time.Hour))
		limitRow(r, "main-chat", gatewayFailureTurn(at, agyQuotaFailure))
		limitRow(r, "main-chat", func(row *proto.Session) { row.Agent, row.Launcher = "agy", "agy" })
		before := r.s.settings(ctx)

		r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
		fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
		if len(fallbacks) != 1 {
			t.Fatalf("agy quota did not start a fallback: %+v", fallbacks)
		}
		forward := fallbacks[0]
		item := forward.Items[0]
		if item.Before.Launcher != "agy" || item.Target.Launcher != "sub" || !forward.Fallback.ResetsAt.Equal(at.Add(2*time.Hour+30*time.Minute).UTC()) {
			t.Fatalf("configured order or reset was not preserved: %+v %+v", item, forward.Fallback)
		}
		conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{"main-chat": convswitch.Switched})
		if got := sends.to("prepared-chat-1"); len(got) != 1 || got[0]["client_msg_id"] != forward.Fallback.ContinueID {
			t.Fatalf("backup continuation: %+v", got)
		}
		r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
		if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 1 {
			t.Fatalf("the same failed turn started another fallback: %+v", fallbacks)
		}
		after := r.s.settings(ctx)
		if after.Launcher != before.Launcher || !slices.Equal(after.LimitFallbacks, before.LimitFallbacks) {
			t.Fatalf("fallback changed global settings: before=%+v after=%+v", before, after)
		}
	})
}

func TestLimitFallbackAgyRateLimitStaysTransient(t *testing.T) {
	row := proto.Session{TurnError: "⚠ UNAVAILABLE (code 503): Slow down.", UpdatedAt: time.Now()}
	decorateLimit(&row)
	if row.TurnErrorKind == proto.TurnErrorUsageLimit || !turnErrorTransient(row) {
		t.Fatalf("non-quota throttling became a permanent usage wait: %q", row.TurnErrorKind)
	}
}

func TestLimitFallbackAgyQuotaWithoutLiteralWord(t *testing.T) {
	row := proto.Session{TurnError: "⚠ RESOURCE_EXHAUSTED (code 429): Account budget exhausted. Resets in 30m.", UpdatedAt: time.Now()}
	decorateLimit(&row)
	if row.TurnErrorKind != proto.TurnErrorUsageLimit || row.TurnErrorResetsAt == nil {
		t.Fatalf("agy CLI quota was not decorated consistently with health: %+v", row)
	}
}

func TestLimitFallbackUnknownModelIsNotTransient(t *testing.T) {
	row := proto.Session{TurnError: unknownModelError, TurnErrorKind: proto.TurnErrorTransient}
	if turnErrorTransient(row) {
		t.Fatal("an unknown model must not be retried on the same launcher")
	}
}

func TestLimitFallbackUnknownModelScopes(t *testing.T) {
	for _, tc := range []struct {
		name, id, kind string
		scheduled      bool
		background     bool
	}{
		{name: "main conversation", id: "main-chat", kind: proto.TurnErrorUser},
		{name: "direction supervisor", id: "lead-chat", kind: proto.TurnErrorTransient},
		{name: "scheduled round on main", id: "main-chat", scheduled: true},
		{name: "background supervisor", id: "background-chat", kind: proto.TurnErrorUser, background: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx := context.Background()
			at := time.Now().Add(-time.Minute)
			limitRow(r, tc.id, gatewayFailureTurn(at, unknownModelError))
			// A runtime's generic transient kind must not cause a same-model retry storm.
			limitRow(r, tc.id, func(row *proto.Session) { row.TurnErrorKind = tc.kind })
			if tc.background {
				setSettings(t, r.s, func(cfg *Settings) { cfg.BackgroundSupervisor = tc.id })
			}
			if tc.scheduled {
				r.s.availability().AvailInput("server", tc.id, proto.SourceScheduledTask, at)
				r.s.availability().AvailTurnStarted("server", tc.id, true, at)
				r.s.availability().AvailTurnEnded(ctx, "server", tc.id, at)
			}
			r.s.workTurnSettled(ctx, "server", tc.id)
			if e, ok := r.s.workEntry([2]string{"server", tc.id}); ok && e.WakeAt != nil {
				t.Fatalf("unknown model scheduled a same-model retry: %+v", e)
			}
			r.s.limitFallbackTurnSettled(ctx, "server", tc.id)
			fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s))
			if len(fallbacks) != 1 || fallbacks[0].Items[0].Target.Launcher != "backup" || !fallbacks[0].Fallback.FailedTurnAt.Equal(at.UTC()) {
				t.Fatalf("unknown model did not use the existing fallback chain: %+v", fallbacks)
			}
			forward := fallbacks[0]
			conversationSwitchTestDrive(t, r.s, forward.ID, map[string]string{tc.id: convswitch.Switched})
			if got := sends.to("prepared-chat-1"); len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]["text"]), "<persona-context") {
				t.Fatalf("backup did not continue with the conversation summary: %+v", got)
			}
			if tc.name == "main conversation" {
				_, restores := runDueLimitRestore(t, r.s, forward.ID)
				if len(restores) != 1 || restores[0].Items[0].Target.Launcher != "sub" {
					t.Fatalf("the existing recheck policy did not restore after the model-route interval: %+v", restores)
				}
			}
		})
	}
}

func TestLimitFallbackUnknownModelFailureStaysVisible(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fallbacks []string
	}{
		{name: "no backup configured"},
		{name: "every backup unavailable", fallbacks: []string{"sub", "unusable", "limited"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sends := newLimitFallbackRig(t)
			ctx := context.Background()
			setSettings(t, r.s, func(cfg *Settings) { cfg.LimitFallbacks = tc.fallbacks })
			setGatewayHealth(r.s, "server", "unusable")
			setLimitHealth(r.s, "limited", time.Now().Add(3*time.Hour))
			limitRow(r, "main-chat", gatewayFailureTurn(time.Now().Add(-time.Minute), unknownModelError))
			row, _ := r.s.session(ctx, "server", "main-chat")
			w, _, _ := triageRules(row, time.UTC, "en")
			if w == nil || w.On != proto.WaitUser || len(w.Questions) != 1 || !strings.Contains(w.Questions[0].Question, unknownModelError) {
				t.Fatalf("the original failure was swallowed: %+v", w)
			}
			for range 2 {
				r.s.limitFallbackTurnSettled(ctx, "server", "main-chat")
			}
			if fallbacks, _ := limitFallbackBatches(limitFallbackState(t, r.s)); len(fallbacks) != 0 || len(sends.to("main-chat")) != 0 || len(conversationSwitchTestPreparations(r)) != 0 {
				t.Fatalf("an unavailable backup chain acted or retried: %+v", fallbacks)
			}
		})
	}
}
