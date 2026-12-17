package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func BenchmarkManagerBroadcastValidation(b *testing.B) {
	h := &Hub{}
	data := append([]byte(`{"type":"file_transfer","rows":[`), bytes.Repeat([]byte(`{"progress":42,"label":"change"},`), 256)...)
	data = append(data[:len(data)-1], ']', '}')
	for b.Loop() {
		if err := h.relayBroadcastFrom(busAssistant, data); err != nil {
			b.Fatal(err)
		}
	}
}

func exactJSON(raw []byte) error {
	_, _, err := (&Hub{}).rewriteManagerMessage(busAssistant, raw)
	return err
}

type historyCaller func(context.Context, string, any, any) error

func (f historyCaller) Call(c context.Context, m string, p, out any) error { return f(c, m, p, out) }

// HUB-BUS-BODY-LANE and HUB-BUS-STREAM-FALLBACK (#6630). Refusals before
// taking the relay and after a partial read may replay. Losing an answer may not.
func TestHubBusHistoryUpload(t *testing.T) {
	h, srv := bodyHub(t)
	token := busToken(t, h, busAssistant, "fixture")
	rng := rand.New(rand.NewPCG(6630, 3199))
	for _, mode := range []string{"accept", "unknown", "refused_after_take", "lost_reply", "short", "long"} {
		for _, rewind := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rewind=%t", mode, rewind), func(t *testing.T) {
				data := bytes.Repeat([]byte{byte(rng.Uint32())}, bus.BodyChunk+1+rng.IntN(113))
				r := httptest.NewRequest("POST", "/upload", bytes.NewReader(data))
				if rewind {
					r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
				}
				if rewind && mode == "unknown" {
					r.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("unread body must not be reopened") }
				}
				if mode == "short" {
					r.ContentLength++
				}
				if mode == "long" {
					r.ContentLength--
				}
				var attempts []string
				caller := historyCaller(func(ctx context.Context, method string, params, out any) error {
					attempts = append(attempts, method)
					if method == assistantwire.MethodHTTP {
						p := params.(rpc.Appended)
						var got assistantwire.HTTPRequest
						if err := json.Unmarshal(p.Append(nil), &got); err != nil || !bytes.Equal(got.Body, data) {
							t.Fatalf("replay changed input: %v", err)
						}
						return nil
					}
					if mode == "unknown" {
						return &rpc.Error{Code: bus.CodeUnknownMethod}
					}
					req := params.(assistantwire.HTTPRequest)
					ws, err := bus.DialAt(ctx, srv.URL, token, nil, devicewire.RelayPath, url.Values{"id": {req.BodyStream.ID}}.Encode())
					if err != nil {
						return err
					}
					if mode == "refused_after_take" {
						ws.SetReadLimit(bus.BodyChunk)
						_, part, err := ws.Read(ctx)
						_ = ws.CloseNow()
						if err != nil || len(part) == 0 {
							t.Fatalf("missing prefix: %v", err)
						}
						return &rpc.Error{Code: assistantwire.CodeBodyIncomplete}
					}
					got, err := bus.ReadBody(ctx, ws, req.BodyStream.Size)
					if mode == "short" || mode == "long" {
						if err == nil {
							t.Fatal("executed an invalid prefix")
						}
						return &rpc.Error{Code: assistantwire.CodeBodyIncomplete}
					}
					if err != nil || !bytes.Equal(got, data) {
						t.Fatalf("stream changed input: %v", err)
					}
					if mode == "lost_reply" {
						return errBusDropped
					}
					return nil
				})
				err, bodyErr := h.relayUpload(t.Context(), caller, busAssistant, assistantwire.HTTPRequest{Method: "POST", Path: "/upload"}, &assistantwire.HTTPResponse{}, httptest.NewRecorder(), r)
				want := []string{assistantwire.MethodHTTPStreamed}
				if mode != "accept" && mode != "lost_reply" {
					want = append(want, assistantwire.MethodHTTP)
				}
				if !slices.Equal(want, attempts) || bodyErr != nil || (err != nil) != (mode == "lost_reply") {
					t.Fatalf("methods=%v err=%v input=%v", attempts, err, bodyErr)
				}
			})
		}
	}
}

// HUB-BUS-BROADCAST-ROUTING (#20217) and HUB-BUS-CAPABILITIES (#13943).
func TestHubBusHistoryRouting(t *testing.T) {
	r := rand.New(rand.NewPCG(20217, 13943))
	h := &Hub{clients: map[*client]struct{}{}}
	a := &client{role: roleFull, out: make(chan []byte, 1), urlFeatures: map[string]bool{proto.FileTransferEvent: true}}
	b := &client{role: roleAnswer, out: make(chan []byte, 1), urlFeatures: a.urlFeatures}
	addTestClient(h, a, b)
	for range 40 {
		label := strconv.Itoa(r.IntN(10000))
		raw := []byte(`{"type":"file_transfer","manager":"ignored","event_seq":9,"data":[{"marker":"` + label + `"}]}`)
		if err := h.relayBroadcastFrom("sender", raw); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if json.Unmarshal(<-a.out, &got) != nil || got["manager"] != "sender" || got["event_seq"] != nil || len(b.out) != 0 {
			t.Fatal(got)
		}
		for _, bad := range []string{`{"type":"hello"}`, `{"type":"file_transfer","data":{"KEY":0,"KEY":1}}`, `{"type":"file_transfer","Manager":1}`, `{"type":"file_transfer"}null`} {
			if h.relayBroadcastFrom("sender", []byte(bad)) == nil || len(a.out)+len(b.out) != 0 {
				t.Fatal(bad)
			}
		}
		n := 33 + r.IntN(maxManagerCapabilities)
		var in, want []string
		for i := range n {
			s := fmt.Sprint("cap.", i)
			in = append(in, s, "", s)
			if i < maxManagerCapabilities {
				want = append(want, s)
			}
		}
		gotCaps, cut := capabilityList(in)
		if !slices.Equal(gotCaps, want) || len(cut) != n-len(want) {
			t.Fatalf("caps %d cut %d", len(gotCaps), len(cut))
		}
	}
}

// HUB-BUS-CREDENTIAL-QUEUE (#10775), HUB-BUS-RELAY-STREAM-AUTH (#6290),
// HUB-MANAGER-RELAY-CUT (#17475) and HUB-BUS-RELAY-POOL (#9220).
// A worker may take its admission before a replacement, and finish after it.
func TestHubBusHistoryOwnershipGenerations(t *testing.T) {
	r := rand.New(rand.NewPCG(10775, 17475))
	h := &Hub{logger: log.New(io.Discard, "", 0)}
	ids := []string{"manager-a", "manager-b", "manager-c"}
	lastCut := map[string]uint64{}
	var cut uint64
	for _, id := range ids {
		rosterConn(h, id, io.Discard)
	}
	for i := range 192 {
		id, other := ids[r.IntN(len(ids))], ids[r.IntN(len(ids))]
		before := cut
		old := h.busConnOf(id)
		pool := h.relayPool(id)
		if h.relayPool(id) != pool {
			t.Fatal("discarded healthy pool")
		}
		if i%2 == 0 {
			h.cutRelays(other, "")
			cut++
			lastCut[other] = cut
			rosterConn(h, other, io.Discard)
		}
		handle := &relayTaken{handed: relayFor{manager: id}}
		allowed := h.holdRelay(handle, before)
		if allowed != (lastCut[id] <= before) || h.busCurrent(old) != allowed {
			t.Fatalf("step %d owner %s other %s", i, id, other)
		}
		h.letRelayGo(handle)
		current := h.relayPool(id)
		if (current == pool) != allowed || pool.retired.Load() == allowed {
			t.Fatal("wrong transport generation")
		}
		if !allowed {
			h.retireRelays(id, old)
			if current.retired.Load() {
				t.Fatal("late teardown retired successor")
			}
		}
	}
}

// HUB-BUS-READ-QUIESCE (#12054) and HUB-BUS-ROSTER-BLOCK (#2177).
func TestHubBusHistoryCoalescing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		store := &busSeenRecordingStore{}
		h.bus.idents = store
		r := rand.New(rand.NewPCG(12054, 2177))
		ctx := t.Context()
		if err := h.quiesce.pause(ctx); err != nil {
			t.Fatal(err)
		}
		want := map[string]*db.BusIdentity{}
		for i := range 40 {
			id := fmt.Sprint("manager-", r.IntN(3))
			var where *db.BusIdentity
			if i%3 != 0 {
				where = &db.BusIdentity{Version: strconv.Itoa(i)}
			}
			want[id] = where
			h.busSeen(ctx, id, where)
		}
		h.resumeDevelopmentWriters()
		synctest.Wait()
		store.seenMu.Lock()
		if !reflect.DeepEqual(want, store.latest) {
			t.Errorf("latest = %v, want %v", store.latest, want)
		}
		store.seenMu.Unlock()
		slow := &rosterLog{gate: make(chan struct{}), started: make(chan struct{}, 1)}
		c := rosterConn(h, "blocked", slow)
		fast := &rosterLog{}
		other := rosterConn(h, "fast", fast)
		for n := 1; n <= 20; n++ {
			list := make([]busManagerBrief, n)
			c.sendRoster(uint64(n), list)
			other.sendRoster(uint64(n), list)
			synctest.Wait()
		}
		if len(fast.got()) != 20 {
			t.Fatal("healthy roster stalled")
		}
		close(slow.gate)
		synctest.Wait()
		lists := slow.got()
		if len(lists) != 2 || len(lists[0]) != 1 || len(lists[1]) != 20 {
			t.Fatalf("roster %v", lists)
		}
	})
}

// HUB-BUS-HUMAN-WAIT (#5975). Advance a virtual clock beyond the ordinary
// bus timeout, with the card still live on the manager.
func TestHubBusHistoryHumanDeadline(t *testing.T) {
	for _, delay := range []time.Duration{3 * time.Minute, 9 * time.Minute, 14 * time.Minute} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				h.askVia = nil
				card := &askedCard{start: time.Now(), allowAfter: delay, expires: true}
				playManager(t, h, card.answer)
				got, err := waitPreparedSettingForTest(h, t.Context(), hubSettingCard())
				if err != nil || !got.UserAllowed() || time.Since(card.start) != delay || card.withdrawnAfter() != 0 {
					t.Fatalf("answer %v, err %v", got, err)
				}
			})
		})
	}
}

// HUB-BUS-PAGING (#1208). Empty and absent paging fields differ from an explicit zero.
func TestHubBusHistoryPaging(t *testing.T) {
	r := rand.New(rand.NewPCG(1208, 1))
	for range 18 {
		var got map[string]any
		m := wireNode(t, func(raw json.RawMessage) any {
			_ = json.Unmarshal(raw, &got)
			return map[string]any{"items": []any{}, "has_more": false}
		})
		q := url.Values{}
		want := map[string]any{"session_id": "s"}
		for _, k := range []string{"limit", "before_seq", "turns"} {
			switch r.IntN(4) {
			case 1:
				q.Set(k, "")
			case 2, 3:
				n := r.IntN(3)
				q.Set(k, strconv.Itoa(n))
				want[k] = float64(n)
			}
		}
		req := httptest.NewRequest("GET", "/items?"+q.Encode(), nil)
		req.SetPathValue("sid", "s")
		w := httptest.NewRecorder()
		(&Hub{}).sessionItems(w, req, m)
		if !reflect.DeepEqual(got, want) || w.Code != 200 {
			t.Fatalf("query %v got %v want %v", q, got, want)
		}
	}
}

// HUB-BUS-KEEPER (#5235). The authoritative store records the owner passed by the handover.
type historyShareStore struct {
	*memStore
	shareRoutingStore
}

func (s *historyShareStore) ShareRouting(_ context.Context, hub, mid, owner string) (db.ShareRoute, error) {
	return db.ShareRoute{Handle: []byte(owner)}, nil
}

func TestHubBusHistoryKeepers(t *testing.T) {
	h := newTestHub(t)
	h.store = &historyShareStore{memStore: newMemStore()}
	h.cfg.Machines = nil
	h.devices.kept = map[string]string{}
	r := rand.New(rand.NewPCG(5235, 10181))
	for i := range 32 {
		id := fmt.Sprint("machine-", i)
		h.devices.kept[id] = []string{busAssistant, "second"}[r.IntN(2)]
	}
	for _, owner := range []string{busAssistant, "second"} {
		cfg := h.devicesConfigFor(owner)
		for id, actual := range h.devices.kept {
			_, ok := cfg.ShareAuthorities[id]
			if ok != (owner == actual) {
				t.Fatalf("owner=%s machine=%s actual=%s", owner, id, actual)
			}
		}
	}
}

// Record routing lookups as well as the serialized map, which alone would hide duplicate grants.
type historyAuthorityStore struct {
	historyShareStore
	calls map[string]int
}

func (s *historyAuthorityStore) ShareRouting(_ context.Context, hub, mid, owner string) (db.ShareRoute, error) {
	s.calls[mid]++
	return db.ShareRoute{Authority: devicewire.ShareAuthority{Machine: mid, Issuer: hub, Generation: owner}}, nil
}

// Repeat the manager's actual hello on a current duplex connection and decode its RPC reply at the far end.
func keeperHelloPeer(t *testing.T, h *Hub, owner string) *rpc.Peer {
	t.Helper()
	c := rosterConn(h, owner, io.Discard)
	c.helloed = make(chan struct{})
	var manager *rpc.Peer
	c.peer, manager = testRPCPair(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		return h.busRequest(ctx, c, method, raw)
	}, nil, nil)
	return manager
}

// HUB-BUS-KEEPER (#5235, 5ffcae8ad5). A report never grants ownership. The hello must
// include a machine found only in persisted keeper records, even before its first report.
func TestHubBusHistoryKeeperHandover(t *testing.T) {
	const seed = 0xba9e4e60e0beadfc
	rng := rand.New(rand.NewPCG(seed, 5235))
	for _, order := range []string{"RSH", "RHS", "SRH", "SHR", "HRS", "HSR"} {
		t.Run(order, func(t *testing.T) {
			h := newTestHub(t)
			routes := &historyAuthorityStore{historyShareStore: historyShareStore{memStore: newMemStore()}}
			h.store = routes
			identities := &keptIdents{ids: &memIdents{}, kept: map[string]json.RawMessage{}}
			h.bus.idents = identities
			owners := []string{devicesOwner, "keeper-a", "keeper-b"}
			rng.Shuffle(2, func(i, j int) { owners[i+1], owners[j+1] = owners[j+1], owners[i+1] })
			peers := map[string]*rpc.Peer{}
			for _, owner := range owners {
				peers[owner] = keeperHelloPeer(t, h, owner)
				if err := identities.SaveBusIdentity(t.Context(), db.BusIdentity{ID: owner, Role: bus.RoleManager}, owner); err != nil {
					t.Fatal(err)
				}
			}
			// The configuration owns the overlapping entry. The trusted keeper owns the store-only entry.
			configured := map[string]string{"ordinary": devicesOwner, "overlap": owners[1]}
			stored := map[string]string{"store-only": owners[2], "overlap": owners[2]}
			for i := range 4 + rng.IntN(10) {
				stored[fmt.Sprintf("kept-%d", i)] = owners[rng.IntN(len(owners))]
			}
			h.cfg.Machines = []MachineConfig{{ID: "ordinary"}, {ID: "overlap"}}
			h.devices.assign = map[string]string{"overlap": owners[1]}
			eligible := maps.Clone(configured)
			handover := func() {
				got := map[string]string{}
				for _, owner := range owners {
					routes.calls = map[string]int{}
					var reply busHelloReply
					ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
					err := peers[owner].Call(ctx, busHello, busManagerHello{ID: owner}, &reply)
					cancel()
					if err != nil || reply.Devices == nil {
						t.Fatalf("%s handover missing: %v", owner, err)
					}
					wantCalls := map[string]int{}
					for id, actual := range eligible {
						if actual == owner {
							wantCalls[id] = 1
						}
					}
					if !maps.Equal(routes.calls, wantCalls) {
						t.Fatalf("%s route lookups %v, want %v", owner, routes.calls, wantCalls)
					}
					for id, a := range reply.Devices.ShareAuthorities {
						if got[id] != "" || a.Machine != id || a.Generation != owner || a.Issuer != h.hubID() {
							t.Fatalf("%s received unexpected or duplicate authority for %s: %+v", owner, id, a)
						}
						got[id] = owner
					}
				}
				if !maps.Equal(got, eligible) {
					t.Fatalf("handover %v, want %v", got, eligible)
				}
				// Mutation control: enumerating only configured entries must miss the store-only witness.
				if eligible["store-only"] != "" && maps.Equal(configured, eligible) {
					t.Fatal("configured-only authority set survived")
				}
			}
			for _, step := range order {
				switch step {
				case 'R':
					for _, owner := range owners {
						h.takeMachineEntries(owner, devicewire.States{Entries: []devicewire.RecMachine{{ID: "reported-only"}, {ID: "overlap"}}})
					}
				case 'S':
					if err := identities.PutSetting(t.Context(), machinesKeptKey, stored); err != nil {
						t.Fatal(err)
					}
					if err := h.loadMachinesKept(t.Context()); err != nil {
						t.Fatal(err)
					}
					eligible = maps.Clone(stored)
					maps.Copy(eligible, configured)
				case 'H':
					handover()
				}
			}
			handover()
		})
	}
}

// HUB-BUS-OWNER-OFFLINE (#10181), HUB-LINK-SWITCH-MANAGER-READY (#10813).
func TestHubBusHistoryManagerReadiness(t *testing.T) {
	for _, lost := range []string{busAssistant, perManagerOther} {
		t.Run(lost, func(t *testing.T) {
			h, srv := newPerManagerBusHub(t, false)
			a := connectFakeManager(t, h, srv, busAssistant)
			b := connectFakeManager(t, h, srv, perManagerOther)
			a.report(t, "ma")
			b.report(t, "mb")
			lostManager, liveManager, down, up := a, b, "ma", "mb"
			if lost == perManagerOther {
				lostManager, liveManager, down, up = b, a, "mb", "ma"
			}
			eventually(t, time.Second, "both machines online", func() bool {
				m, n := h.machineByID(down), h.machineByID(up)
				return m != nil && n != nil && m.snapshot().Online && n.snapshot().Online
			})
			_ = lostManager.bus.ws.CloseNow()
			eventually(t, time.Second, "own machines offline", func() bool {
				m := h.machineByID(down)
				return h.busConnOf(lost) == nil && m != nil && !m.snapshot().Online
			})
			if got := perManagerDevicesList(t, liveManager); len(got.Devices) != 1 || !got.Devices[0].Reachable || got.Devices[0].ID != up {
				t.Fatal(got)
			}
		})
	}
}

// HUB-LINK-SWITCH-ROLLBACK-ORDER (#10717). Unrelated edits can proceed during a
// keeper RPC, while a second operation on the same entry waits for its predecessor.
func TestHubBusHistorySwitchExclusion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &linkSwitches{}
		move, err := s.hold([]string{"reserved"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.serialize(t.Context(), "reserved", true); err == nil {
			t.Fatal("begin waited on or passed an active move")
		}
		move()
		one, _ := s.serialize(t.Context(), "one", false)
		two, _ := s.serialize(t.Context(), "two", true)
		two()
		if _, err := s.hold([]string{"one"}, time.Now()); !errors.Is(err, errLinkSwitchInProgress) {
			t.Fatal(err)
		}
		acquired := make(chan struct{})
		go func() { release, _ := s.serialize(t.Context(), "one", false); defer release(); close(acquired) }()
		synctest.Wait()
		select {
		case <-acquired:
			t.Fatal("end passed begin")
		default:
		}
		one()
		<-acquired
		synctest.Wait()
		for i := range 12 {
			op := strconv.Itoa(i)
			s.claim("one", &linkSwitchRun{operation: op, until: time.Now().Add(time.Hour)}, time.Now())
			s.drop("one", "prior")
			if !s.live("one", time.Now()) {
				t.Fatal("stale rollback removed successor")
			}
			s.finish("one", linkSwitchEnded{operation: op, step: switchRolledBack})
		}
	})
}

// HUB-BUS-FORWARD-STATUS (#2177), HUB-MANAGER-RELAY-CALLER-METADATA (#5267).
// The route preserves a trusted role across varied header spellings. An invalid
// final status exposes neither manager headers nor its body.
func TestHubBusHistoryResponseBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		playManagerRaw(t, h, func(_ context.Context, method string, p json.RawMessage) (any, error) {
			if method != assistantwire.MethodHTTP {
				return map[string]any{}, nil
			}
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(p, &req); err != nil {
				return nil, err
			}
			code, _ := strconv.Atoi(req.Query)
			for k := range req.Header {
				if k != assistantwire.RoleHeader && strings.EqualFold(k, assistantwire.RoleHeader) || strings.EqualFold(k, assistantwire.DeviceIDHeader) {
					return nil, errors.New("unexpected caller header")
				}
			}
			if req.Header[assistantwire.RoleHeader][0] != roleFull {
				return nil, errors.New("wrong trusted role")
			}
			return assistantwire.HTTPResponse{Status: code, Header: map[string][]string{"X-Fixture": {"manager"}}, Body: []byte(`{"error":"manager summary","detail":"underlying reason"}`)}, nil
		})
		for _, code := range []int{-1, 0, 99, 101, 199, 200, 201, 399, 500, 599, 600, 1000} {
			req := httptest.NewRequest("GET", "/read?"+strconv.Itoa(code), nil)
			req.Header[strings.ToLower(assistantwire.RoleHeader)] = []string{"untrusted"}
			req.Header[strings.ToLower(assistantwire.DeviceIDHeader)] = []string{"untrusted"}
			req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
			w := httptest.NewRecorder()
			h.forwardHTTP(w, req, busAssistant)
			valid := code == 0 || code >= 200 && code <= 599
			expected := code
			if code == 0 {
				expected = 200
			} else if !valid {
				expected = 502
			}
			if w.Code != expected || (w.Header().Get("X-Fixture") != "") != valid || (w.Body.String() == `{"error":"manager summary","detail":"underlying reason"}`) != valid {
				t.Fatalf("status %d got %d", code, w.Code)
			}
		}
	})
}

// HUB-MANAGER-RELAY-STALE-POOLED-POST (#12829). A retry body exists only for
// an eligible bounded POST and reading it leaves the first attempt identical.
func TestHubBusHistoryReplayablePost(t *testing.T) {
	for _, size := range []int{0, 1, 131, relayRetryBodyLimit, relayRetryBodyLimit + 1} {
		data := bytes.Repeat([]byte("f"), size)
		req := httptest.NewRequest("POST", "/extension", bytes.NewReader(data))
		req.GetBody = nil
		copy, err := cloneRelayRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(copy.Body)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(size, err)
		}
		if copy.GetBody != nil {
			again, err := copy.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(again)
			again.Close()
			if err != nil || !bytes.Equal(b, data) || size > relayRetryBodyLimit {
				t.Fatal(size, err)
			}
		} else if size > 0 && size <= relayRetryBodyLimit {
			t.Fatal("unwritten POST cannot replay", size)
		}
	}
}

// HUB-HTTP-TOKEN-STORE (#4428, #5650). Transient lookup failures and absence
// remain distinguishable throughout a sequence of outages and recoveries.
func TestHubBusHistoryCredentialLookup(t *testing.T) {
	h := newTestHub(t)
	store := &flakyIdents{}
	h.bus.idents = store
	tok := busToken(t, h, "m-fixture", "Fixture")
	for i := range 12 {
		down, known := i%3 == 0, i%2 == 0
		store.down.Store(down)
		h.bus.storeDown.Store(0)
		req := httptest.NewRequest("GET", "/bus", nil)
		req.RemoteAddr = "127.0.0.1:1"
		credential := tok
		if !known {
			credential += "x"
		}
		req.Header = http.Header{"Authorization": {"Bearer " + credential}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		w := httptest.NewRecorder()
		_, ok := h.busCaller(w, req, bus.RoleManager, bus.RoleComponent)
		want := 200
		if down {
			want = 503
		} else if !known {
			want = 401
		}
		if w.Code != want || ok != (want == 200) {
			t.Fatal(i, w.Code, ok)
		}
	}
}

// HUB-HTTP-LENGTH-LIMIT and HUB-BUS-STREAM-FALLBACK. Even at the actual
// route limit, sending the last data frame never authorizes a prefix: only a
// normal close does. Canceling a caller also releases a pump blocked on ingress.
func TestHubBusHistoryStreamInputFailures(t *testing.T) {
	h, srv := bodyHub(t)
	token := busToken(t, h, busAssistant, "fixture")
	for _, mode := range []string{"over_limit", "broken", "canceled", "premature_success"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r := httptest.NewRequest("POST", assistantwire.StarredImportPath, nil)
			size := int64(assistantwire.StarredImportBodyMax)
			cause := errors.New("input failed")
			var blocked *historyBlockedRead
			switch mode {
			case "over_limit":
				r.Body = io.NopCloser(io.LimitReader(zerosReader{}, size+1))
			case "broken":
				r.Body = io.NopCloser(io.MultiReader(strings.NewReader("x"), iotest.ErrReader(cause)))
			default:
				pr, pw := io.Pipe()
				defer pw.Close()
				blocked = &historyBlockedRead{ReadCloser: pr, started: make(chan struct{})}
				r.Body = blocked
			}
			r.ContentLength = size
			calls := 0
			request := historyCaller(func(callCtx context.Context, method string, p, out any) error {
				calls++
				if method != assistantwire.MethodHTTPStreamed {
					t.Fatal("retried invalid input")
				}
				request := p.(assistantwire.HTTPRequest)
				ws, err := bus.DialAt(ctx, srv.URL, token, nil, devicewire.RelayPath, url.Values{"id": {request.BodyStream.ID}}.Encode())
				if err != nil {
					return err
				}
				defer ws.CloseNow()
				if blocked != nil {
					<-blocked.started
					if mode == "canceled" {
						cancel()
						<-callCtx.Done()
						return callCtx.Err()
					}
					return nil
				}
				ws.SetReadLimit(bus.BodyChunk)
				for {
					_, reader, err := ws.Reader(ctx)
					if err != nil {
						if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
							t.Fatal("normal close for invalid body")
						}
						break
					}
					if _, err = io.Copy(io.Discard, reader); err != nil {
						break
					}
				}
				// A stalled manager never returns a refusal. Source failure
				// must still cancel this pending call immediately.
				<-callCtx.Done()
				return callCtx.Err()
			})
			err, bodyErr := h.relayUpload(ctx, request, busAssistant, assistantwire.HTTPRequest{Method: "POST", Path: assistantwire.StarredImportPath}, &assistantwire.HTTPResponse{}, httptest.NewRecorder(), r)
			if calls != 1 {
				t.Fatal(calls)
			}
			switch mode {
			case "over_limit":
				var limit *http.MaxBytesError
				if !errors.As(bodyErr, &limit) || limit.Limit != size {
					t.Fatal(err, bodyErr)
				}
			case "broken":
				if !errors.Is(bodyErr, cause) {
					t.Fatal(err, bodyErr)
				}
			case "canceled":
				if !errors.Is(err, context.Canceled) || bodyErr != nil {
					t.Fatal(err, bodyErr)
				}
			default:
				if !errors.Is(err, errBusDropped) || bodyErr != nil {
					t.Fatal(err, bodyErr)
				}
			}
		})
	}
}

type zerosReader struct{}

func (zerosReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type historyBlockedRead struct {
	io.ReadCloser
	started chan struct{}
}

func (r *historyBlockedRead) Read(p []byte) (int, error) {
	close(r.started)
	return r.ReadCloser.Read(p)
}

// HUB-HTTP-CLIENT-CANCEL (#22262). A send canceled before RPC admission has
// a definite outcome; the same client cancellation after dispatch is in doubt.
func TestHubBusHistoryUnwrittenSend(t *testing.T) {
	h := answeringManager(t)
	for _, size := range []int{0, 1, 1024} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequest("POST", "/send", bytes.NewReader(make([]byte, size))).WithContext(ctx)
		w := httptest.NewRecorder()
		h.forwardSend(w, req, busAssistant)
		var msg struct {
			Code      string
			Delivered string
		}
		if json.Unmarshal(w.Body.Bytes(), &msg) != nil || w.Code != 503 || msg.Code != assistantwire.CodeAssistantOffline || msg.Delivered == "unknown" {
			t.Fatalf("unwritten send: %d %s", w.Code, w.Body)
		}
	}
}

// HUB-BUS-BODY-LANE (#6630). The manager must receive the stream offer before
// ingress can finish. A second RPC completes while that ingress is gated.
func TestHubBusHistoryControlWhileUploading(t *testing.T) {
	h, srv := bodyHub(t)
	manager := &bodyManager{}
	connectBodyManager(t, h, srv, nil, true, manager)
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()
	source := &historyGateReader{ReadCloser: pr, entered: make(chan struct{})}
	r := httptest.NewRequest("PUT", "/upload", nil)
	r.Body = source
	r.ContentLength = bodyStreamMin + 7
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.forwardHTTP(w, r.WithContext(ctx), busAssistant) }()
	select {
	case <-source.entered:
	case <-ctx.Done():
		t.Fatal("no streamed ingress")
	}
	if relaysLeft(h) == 0 {
		t.Fatal("hub read ingress before offering the negotiated relay")
	}
	how, _ := manager.requests()
	if len(how) != 0 {
		t.Fatal("partial body reached a handler")
	}
	if err := h.callBus(ctx, busAssistant, "ping", nil, nil); err != nil {
		t.Fatal("control RPC stalled", err)
	}
	data := bytes.Repeat([]byte("x"), int(r.ContentLength))
	if _, err := pw.Write(data); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	<-done
	how, requests := manager.requests()
	if w.Code != 200 || !slices.Equal(how, []string{assistantwire.MethodHTTPStreamed}) || !bytes.Equal(requests[0].Body, data) {
		t.Fatal(w.Code, how)
	}
}

type historyGateReader struct {
	io.ReadCloser
	once    sync.Once
	entered chan struct{}
}

func (r *historyGateReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	return r.ReadCloser.Read(p)
}
