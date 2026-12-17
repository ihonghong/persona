package codexdesktop

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolvePlacementIdleAndInterrupt(t *testing.T) {
	if p := ResolvePlacement(proto.StatusDone, false, true, false, false, true); p.Status() != proto.StatusIdle {
		t.Fatalf("unread done should be idle: %q", p.Status())
	}
	if p := ResolvePlacement(proto.StatusDone, true, true, true, false, true); p.Status() != proto.StatusIdle {
		t.Fatalf("subagent done should be idle: %q", p.Status())
	}
	p := ResolvePlacement(proto.StatusWorking, false, true, true, false, true)
	if p.Status() != proto.StatusWorking || !p.EnableInterrupt() {
		t.Fatalf("working sendable should keep working + interrupt, got %q %v", p.Status(), p.EnableInterrupt())
	}
	if p := ResolvePlacement(proto.StatusWorking, true, true, true, false, true); p.EnableInterrupt() {
		t.Fatal("subagent must not expose interrupt")
	}
	if p := ResolvePlacement(proto.StatusWorking, false, true, true, false, false); p.EnableInterrupt() {
		t.Fatal("session without send capability must not expose interrupt")
	}
}

func TestChatFactsEligibility(t *testing.T) {
	// A desktop vscode thread corroborated by a matching DB row is a chat.
	f := ChatFacts{desktop: true, originVSCode: true, listed: true,
		dbFound: true, dbSource: "vscode", dbOriginator: "Codex Desktop"}
	if !f.Eligible() {
		t.Fatal("corroborated desktop vscode thread should be eligible")
	}
	// An exec origin is never a chat even when desktop-shaped.
	f = ChatFacts{exec: true, desktop: true, originVSCode: true, listed: true,
		dbFound: true, dbSource: "vscode", dbOriginator: "Codex Desktop"}
	if f.Eligible() {
		t.Fatal("exec origin must be ineligible")
	}
	// A gone rollout is eligible only when a DB row exists and is not a subagent.
	if (ChatFacts{pathGone: true, goneFound: true}).Eligible() != true {
		t.Fatal("gone non-subagent DB thread should be eligible")
	}
	if (ChatFacts{pathGone: true, goneFound: true, goneSub: true}).Eligible() {
		t.Fatal("gone subagent DB thread must be ineligible")
	}
}
