package actionbatchgate

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func fixture() (proto.ActionBatch, []proto.CommandGate) {
	a := proto.ExternalAction{Connector: "lark", Command: "ex", Account: "1", Method: "POST", Path: "/conversations/A/messages", Body: `{"text":"$5"}`}
	reply := a
	reply.Path = "/messages/M/replies"
	g := proto.CommandGate{Command: "ex", Headers: []string{"x-account"}, Auth: &proto.GateAuth{}, PathPrefix: "/agent/v1"}
	return proto.ActionBatch{MachineID: "m", SessionID: "s", InteractionID: "owner-card", ExpiresAt: time.Now().Add(time.Minute), Items: []proto.ExternalAction{a, reply}}, []proto.CommandGate{g, g}
}

func approved(t *testing.T) (*Book, proto.ActionBatch) {
	t.Helper()
	b, g := fixture()
	book := new(Book)
	if book.Prepare(b, "m", 1, 2, g, true) == nil || book.Prepare(b, "m", 1, 2, g, false) != nil {
		t.Fatal("inspection")
	}
	if _, ok := arm(book)("m", "s", 1, 2, b.Items[0]); ok {
		t.Fatal("inspection allowed a send")
	}
	if book.Prepare(b, "m", 1, 2, g, true) != nil || book.Prepare(b, "m", 1, 2, g, true) == nil {
		t.Fatal("approval must install once")
	}
	return book, b
}

func TestBothPhasesBindEveryField(t *testing.T) {
	book, b := approved(t)
	for i, a := range b.Items {
		if _, ok := book.Consume("m", "s", 1, 2, a); ok {
			t.Fatal("direct HTTP")
		}
		for _, step := range []func(string, string, uint64, uint64, proto.ExternalAction) (proto.LarkLetThrough, bool){arm(book), book.Consume} {
			for _, change := range []func(*proto.ExternalAction){
				func(x *proto.ExternalAction) { x.Body = `{"text":"$6"}` },
				func(x *proto.ExternalAction) { x.Body = `{"text":"$5","text":"$5"}` },
				func(x *proto.ExternalAction) { x.Body = "" },
				func(x *proto.ExternalAction) { x.Path = "/messages/other/replies" },
				func(x *proto.ExternalAction) { x.Command = "other" },
				func(x *proto.ExternalAction) { x.Connector = "other" },
				func(x *proto.ExternalAction) { x.Method = "PUT" },
				func(x *proto.ExternalAction) { x.Query = "ol_account=1" },
				func(x *proto.ExternalAction) { x.Account = "2" },
			} {
				changed := a
				change(&changed)
				if _, ok := step("m", "s", 1, 2, changed); ok {
					t.Fatalf("changed request accepted: %+v", changed)
				}
			}
			for _, origin := range []struct {
				m, s          string
				epoch, policy uint64
			}{{"m", "", 1, 2}, {"m", "other", 1, 2}, {"other", "s", 1, 2}, {"m", "s", 2, 2}, {"m", "s", 1, 3}} {
				if _, ok := step(origin.m, origin.s, origin.epoch, origin.policy, a); ok {
					t.Fatal(origin)
				}
			}
			a.Body = `{ "text": "\u00245" }`
			if p, ok := step("m", "s", 1, 2, a); !ok || p.BatchItem != i+1 || p.InteractionID != "owner-card" || p.Kind != proto.LarkThroughCard {
				t.Fatal(p)
			}
			if _, ok := step("m", "s", 1, 2, a); ok {
				t.Fatal("replay")
			}
		}
	}
}

func TestConcurrentArmAndConsumption(t *testing.T) {
	book, b := approved(t)
	for _, step := range []func(string, string, uint64, uint64, proto.ExternalAction) (proto.LarkLetThrough, bool){arm(book), book.Consume} {
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				if _, ok := step("m", "s", 1, 2, b.Items[0]); ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("allowed %d", wins.Load())
		}
	}
}

func TestExpiryRestartAndDisconnect(t *testing.T) {
	for _, clear := range []func(*Book) *Book{
		func(b *Book) *Book { return new(Book) },
		func(b *Book) *Book { b.Reset(); return b },
		func(b *Book) *Book { b.batches["owner-card"].until = time.Now(); return b },
	} {
		book, b := approved(t)
		arm(book)("m", "s", 1, 2, b.Items[0])
		book = clear(book)
		if _, ok := book.Consume("m", "s", 1, 2, b.Items[0]); ok {
			t.Fatal("stale consumption")
		}
		if _, ok := arm(book)("m", "s", 1, 2, b.Items[1]); ok {
			t.Fatal("stale arm")
		}
	}
	for _, ttl := range []time.Duration{0, 16 * time.Minute} {
		b, g := fixture()
		b.ExpiresAt = time.Now().Add(ttl)
		if new(Book).Prepare(b, "m", 1, 2, g, false) == nil {
			t.Fatal(ttl)
		}
	}
	b, g := fixture()
	book := new(Book)
	if err := book.Prepare(b, "m", 1, 2, g, false); err != nil {
		t.Fatal(err)
	}
	b.Items[1].Account = "2"
	if book.Prepare(b, "m", 1, 2, g, true) == nil {
		t.Fatal("changed batch")
	}
	if _, ok := arm(book)("m", "s", 1, 2, b.Items[0]); ok {
		t.Fatal("partial installation")
	}
}

func TestProxyRequiresExactRouteAndSingleAccount(t *testing.T) {
	b, g := fixture()
	path := b.Items[0].Path
	r := httptest.NewRequest("POST", "http://example.test/", nil)
	g[0].PathPrefix = "agent/v1/"
	g[0].Headers = append(g[0].Headers, "content-type", "accept", "x-method-override")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "*/*")
	valid := func(rest string) bool { return ExactHTTP(r, g[0], rest, path, "x-account") }
	if !valid("agent/v1"+path) || valid(path[1:]) || valid("agent/v1/"+path) {
		t.Fatal("prefix")
	}
	r.Header.Set("X-Method-Override", "DELETE")
	if valid("agent/v1" + path) {
		t.Fatal("unexpected routing header")
	}
	r.Header.Del("X-Method-Override")
	r.Header.Add("X-Account", "1")
	r.Header.Add("X-Account", "2")
	if valid("agent/v1" + path) {
		t.Fatal("duplicate account")
	}
	r.Header.Set("X-Account", "2")
	r.Header.Set("Connection", "X-Account")
	if valid("agent/v1" + path) {
		t.Fatal("hop-by-hop account")
	}
}

func arm(b *Book) func(string, string, uint64, uint64, proto.ExternalAction) (proto.LarkLetThrough, bool) {
	return func(machine, session string, epoch, generation uint64, a proto.ExternalAction) (proto.LarkLetThrough, bool) {
		return b.Arm(machine, session, epoch, generation, a, func(id string) bool { return id == "owner-card" })
	}
}

func TestLostAcknowledgementAndDisconnectDuringArm(t *testing.T) {
	book, b := approved(t)
	for _, received := range []func(string) bool{func(string) bool { return false }, func(string) bool { book.Reset(); return true }} {
		if _, ok := book.Arm("m", "s", 1, 2, b.Items[0], received); ok {
			t.Fatal("unconfirmed delivery")
		}
		if _, ok := book.Consume("m", "s", 1, 2, b.Items[0]); ok {
			t.Fatal("armed on failed RPC")
		}
	}
}

func TestCannotStackLiveApprovals(t *testing.T) {
	book, _ := approved(t)
	b, g := fixture()
	b.InteractionID = "second"
	if err := book.Prepare(b, "m", 1, 2, g, false); err != nil {
		t.Fatal(err)
	}
	if book.Prepare(b, "m", 1, 2, g, true) == nil {
		t.Fatal("duplicate authorization")
	}
}
