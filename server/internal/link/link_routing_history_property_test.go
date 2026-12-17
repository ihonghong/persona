package link

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/netaddr"
)

func TestLinkCommandHistory(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "test", "-v", "-count=1", "-overlay=internal/link/testdata/cmd-overlay.json",
		"-run=^TestLinkCommandHistory$", "./cmd/persona-link")
	cmd.Dir = filepath.Join("..", "..")
	if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("--- PASS: TestLinkCommandHistory (")) {
		t.Fatalf("command history: %v\n%s", err, out)
	}
}

func history(t *testing.T, id string, seed uint64, test func(*testing.T, *rand.Rand)) {
	t.Helper()
	t.Run(id, func(t *testing.T) {
		t.Logf("PCG seed %#x", seed)
		test(t, rand.New(rand.NewPCG(seed, 1)))
	})
}

func TestLinkRoutingHistory(t *testing.T) {
	// LINK-DISCOVER, #20224, #20639, #19814. The command tests separately exercise
	// mDNS merging and invalid --wait (testdata/cmd_history_test.go). Link owns local address selection and ranking.
	history(t, "LINK-DISCOVER", 0x49e0f5022f984391, func(t *testing.T, r *rand.Rand) {
		lanIP := netip.AddrFrom4([4]byte{192, 168, 3, 2})
		var addrs []netaddr.Addr
		for _, ip := range []netip.Addr{lanIP, netip.MustParseAddr("2400:cb00::4"), lanIP, netip.MustParseAddr("fe80::2"), netip.MustParseAddr("::1")} {
			addrs = append(addrs, netaddr.Addr{IP: ip, InterfaceFlags: net.FlagUp})
		}
		for i := range 32 {
			r.Shuffle(len(addrs), func(i, j int) { addrs[i], addrs[j] = addrs[j], addrs[i] })
			port := strconv.Itoa(1 + r.IntN(65535))
			want := []string{net.JoinHostPort(lanIP.String(), port), net.JoinHostPort("2400:cb00::4", port)}
			if got := candidates(addrs, port, false, false); !slices.Equal(got, want) {
				t.Fatalf("round %d: %v, want %v", i, got, want)
			}
		}
	})
	// LINK-PORTS, #4751. A malformed sibling never removes a valid address.
	history(t, "LINK-PORTS", 0xb5aeb585af09e0a0, func(t *testing.T, r *rand.Rand) {
		corpus := []string{"", "0", "1", "65535", "65536", "-5", "+80", "00001", "000001", "1a", " 2"}
		for i := range 160 {
			port := strconv.Itoa(r.IntN(120000))
			if i < len(corpus) {
				port = corpus[i]
			} else if i%3 == 0 {
				port += string(rune(33 + r.IntN(60)))
			}
			n, err := strconv.ParseUint(port, 10, 16)
			valid := err == nil && n > 0 && len(port) <= 5
			if ValidPort(port) != valid {
				t.Fatalf("port %q, want valid=%t", port, valid)
			}
			all := []string{"good.example:443", "other.example:" + port}
			got, _, _, err := ParseConnectorLink(ConnectorLink(all, "pin", "code"))
			want := all[:1]
			if valid {
				want = all
			}
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("port %q: %v, %v", port, got, err)
			}
		}
	})
	// LINK-ROUTE-PERMUTATION, #10692. Include moving the last route in a two-element slice.
	history(t, "LINK-ROUTE-PERMUTATION", 0x06fc82455ab694c1, func(t *testing.T, r *rand.Rand) {
		for i := range 96 {
			proxy, ssh := r.IntN(2) == 0, r.IntN(2) == 0
			pref := []string{"", KindSSH, KindProxy, "missing"}[r.IntN(4)]
			if i == 0 {
				proxy, ssh, pref = false, true, KindSSH
			}
			cfg := Config{Endpoints: []Endpoint{{URL: "https://hub.example:443"}}}
			base := []string{""}
			if proxy {
				base = append(base, KindProxy)
			}
			if ssh {
				cfg.SSH = &SSH{}
				base = append(base, KindSSH)
			}
			var want []string
			if slices.Contains(base, pref) {
				want = append(want, pref)
			}
			for _, k := range base {
				if k != pref {
					want = append(want, k)
				}
			}
			got := routeOrder(&cfg, proxy, pref)
			var tried []string
			_, err := tryRoutes(got, func(k string) (int, error) { tried = append(tried, k); return 0, syscall.ECONNREFUSED }, func(error) bool { return false })
			if !errors.Is(err, syscall.ECONNREFUSED) || !slices.Equal(tried, want) {
				t.Fatalf("routes %v / %q: %v", base, pref, tried)
			}
		}
	})
	// LINK-PROXY-ONLY, #12965. Exercise the dispatcher shared by control and redemption.
	history(t, "LINK-PROXY-ONLY", 0xf5614d8a2e84d5e2, func(t *testing.T, r *rand.Rand) {
		for _, env := range proxyEnv {
			t.Setenv(env, "")
		}
		c := Config{ProxyAlways: true, SSH: &SSH{}, Endpoints: []Endpoint{{URL: "https://hub.example:443", Kind: "name"}}}
		for i := range 48 {
			configured := i == 0 || r.IntN(2) == 0
			c.Proxy = ProxyOff
			if configured {
				c.Proxy = "http://proxy.example:8080"
			}
			calls := 0
			_, err := dialRoutes(&c, KindSSH, func(eps []Endpoint, p *url.URL) (bool, error) {
				calls++
				if p == nil || p.Hostname() != "proxy.example" || len(eps) != 1 || eps[0].Kind != KindProxy {
					t.Fatal("unexpected direct route")
				}
				return true, nil
			}, func() (bool, error) { t.Fatal("unexpected entry route"); return false, nil },
				func() (bool, error) { t.Fatal("unexpected SSH route"); return false, nil }, func(error) bool { return false })
			if (configured && (calls != 1 || err != nil)) || (!configured && (calls != 0 || !errors.Is(err, errProxyOnlyNone) || hubProbe(&c) != nil)) {
				t.Fatalf("configured=%t calls=%d err=%v", configured, calls, err)
			}
		}
	})
	// LINK-ROUTE-FLAGS, #20320. The command rejects duplicate switches. Its setters
	// must also reject mutually exclusive settings without changing any persisted bytes.
	history(t, "LINK-ROUTE-FLAGS", 0x9c57b7db293bf9b7, func(t *testing.T, r *rand.Rand) {
		path := filepath.Join(t.TempDir(), "link.json")
		if err := SetProxy(path, "http://proxy.example:8080"); err != nil {
			t.Fatal(err)
		}
		var ssh, proxy bool
		for i := range 48 {
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			setSSH, on := r.IntN(2) == 0, r.IntN(2) == 0
			if i < 2 {
				setSSH, on = i == 0, true
			}
			conflict := on && (setSSH && proxy || !setSSH && ssh)
			if setSSH {
				_, err = SetSSH(path, &SSH{Server: "example.org", Target: "127.0.0.1:443", Always: on})
				if !conflict {
					ssh = on
				}
			} else {
				err = SetProxyAlways(path, on)
				if !conflict {
					proxy = on
				}
			}
			after, readErr := os.ReadFile(path)
			c, loadErr := Read(path)
			if readErr != nil || loadErr != nil || (err != nil) != conflict || conflict && string(before) != string(after) ||
				(c.SSH != nil && c.SSH.Always) != ssh || c.ProxyAlways != proxy {
				t.Fatalf("step %d, ssh=%t proxy=%t err=%v", i, ssh, proxy, err)
			}
		}
	})
	// LINK-PROXY-PREFIX, #2669. Pair, control, stream and SSH use the same origin and prefix.
	history(t, "LINK-PROXY-PREFIX", 0x3ed66a6da163af49, func(t *testing.T, r *rand.Rand) {
		for i := range 64 {
			prefix := fmt.Sprintf("/org/%x/hub", r.Uint32())
			base := "https://hub.example:443" + prefix
			q := url.Values{"url": {base + strings.Repeat("/", i%4)}, "token": {"example"}}
			_, c, err := parsePairLink("persona://pair?" + q.Encode())
			if err != nil || !c.SystemTrust() || len(c.Endpoints) != 1 || c.Endpoints[0].URL != base {
				t.Fatalf("%s: %+v %v", prefix, c.Endpoints, err)
			}
			for _, path := range []string{Path, StreamPath + "?id=abc"} {
				u, err := url.Parse(wsURL(tunnelBaseURL(&c, SSH{}), path))
				if err != nil || u.Scheme != "wss" || u.Host != "hub.example:443" || u.RequestURI() != prefix+path {
					t.Fatalf("wrong websocket target %v", u)
				}
			}
		}
	})
	// LINK-HANDOFF, #8538. A completed upgrade may take over only while its original
	// pairing, endpoint and route policy are current. A failed upgrade stays on SSH.
	history(t, "LINK-HANDOFF", 0xefc173ac1b3b753f, func(t *testing.T, r *rand.Rand) {
		path := filepath.Join(t.TempDir(), "link.json")
		ep := Endpoint{URL: "https://example.org:443", Kind: "name"}
		c := Config{Hub: "one", Machine: "machine", Token: "example", Trust: TrustSystem, SSH: &SSH{Server: "ssh.example"}, Endpoints: []Endpoint{ep}}
		// Keep traffic on the established fallback when a reachable direct server refuses upgrade.
		declined := make(chan struct{}, 1)
		direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			declined <- struct{}{}
		}))
		defer direct.Close()
		pair := openStreams(t, websocket.CompressionDisabled, websocket.CompressionDisabled, 1)[0]
		active := &link{conn: pair.link, streams: &http.Client{}, ep: Endpoint{Kind: KindSSH}}
		current := c
		current.FP = Pin(direct.Certificate())
		current.Endpoints = []Endpoint{{URL: direct.URL, Kind: "lan"}}
		check := make(chan struct{}, 1)
		presence := NewPresenceBox()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		done := make(chan struct{})
		go func() {
			defer close(done)
			active.serve(ctx, &current, Options{Path: path, Check: check, Presence: presence, PairCheck: time.Hour,
				DirectRetryEvery: time.Hour, PingEvery: time.Hour, PingTimeout: time.Second, Logf: func(string, ...any) {}}, &reporter{}, nil)
		}()
		defer func() { cancel(); pair.hub.CloseNow(); <-done }()
		if _, _, err := pair.hub.Read(ctx); err != nil {
			t.Fatal(err)
		} // hello
		check <- struct{}{}
		select {
		case <-declined:
		case <-ctx.Done():
			t.Fatal("direct upgrade was never attempted")
		}
		presence.Set(Presence{Active: true, Notifies: true}, time.Now())
		_, data, err := pair.hub.Read(ctx)
		var msg Message
		if err != nil || json.Unmarshal(data, &msg) != nil || msg.Type != "presence" || !msg.Active {
			t.Fatalf("fallback after refused upgrade: %q %v", data, err)
		}
		for i := range 32 {
			change := r.IntN(8)
			if i < 8 {
				change = i
			}
			next := c
			switch change {
			case 1:
				next.Token += "x"
			case 2:
				next.Endpoints = nil
			case 3:
				next.ProxyAlways = true
			case 4:
				next.Hub += "x"
			case 5:
				next.SSH = &SSH{Always: true}
			case 6:
				next.HubName = "Updated"
			case 7:
				next.Mode = ModePassive
			}
			if err := Update(path, func(f *Config) error { *f = next; return nil }); err != nil {
				t.Fatal(err)
			}
			if got := directHandoffConfig(path, &c, ep); (got != nil) != (change == 0 || change == 6) {
				t.Fatalf("change %d, adopted=%t", change, got != nil)
			}
		}
	})
	// LINK-ROUTE-MEMORY, #10759. The persisted hint is tied to both identities.
	history(t, "LINK-ROUTE-MEMORY", 0x27fd66269119f613, func(t *testing.T, r *rand.Rand) {
		c, path := seedRouteMemory(t)
		c.Proxy = ProxyOff
		if err := Update(path, func(f *Config) error { *f = c; return nil }); err != nil {
			t.Fatal(err)
		}
		var network int
		addresses := func() ([]net.Addr, error) {
			if network < 0 {
				return nil, nil
			}
			return routeTestAddresses(fmt.Sprintf("192.0.2.%d/24", network+1))()
		}
		m := routeMemory{path: path, addresses: addresses}
		var savedKind, savedToken string
		savedNetwork := -1
		for i := range 72 {
			next := r.IntN(4) - 1
			if i < 4 {
				next = []int{0, 0, -1, 1}[i]
			}
			network = next
			if i > 3 && r.IntN(6) == 0 {
				c.Token += "x"
				if err := Update(path, func(f *Config) error { *f = c; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			m = routeMemory{path: path, addresses: addresses} // process restart
			if c.Token != savedToken || network >= 0 && network != savedNetwork {
				savedKind = ""
			}
			want := savedKind
			if network < 0 {
				want = ""
			}
			if got := m.beforeDial(&c); got != want {
				t.Fatalf("step %d network %d: got %q, want %q", i, network, got, want)
			}
			kind := []string{"lan", KindProxy, KindSSH}[r.IntN(3)]
			if i < 3 {
				kind = KindSSH
			}
			m.connected(kind)
			if kind == "lan" {
				savedKind = ""
			} else if network >= 0 {
				savedKind, savedToken, savedNetwork = kind, c.Token, network
			}
			if h := readRouteHint(path); h.Kind != savedKind {
				t.Fatalf("step %d saved %q, want %q", i, h.Kind, savedKind)
			}
		}
	})
	// LINK-RACE-CANCEL, #631. Each started candidate either wins once or is reclaimed.
	history(t, "LINK-RACE-CANCEL", 0xc3f5e94775a5dd73, func(t *testing.T, r *rand.Rand) {
		synctest.Test(t, func(t *testing.T) {
			for i := range 32 {
				n := 1 + r.IntN(6)
				eps := make([]Endpoint, n)
				gates := make([]chan struct{}, n)
				for j := range eps {
					eps[j].URL = strconv.Itoa(j)
					gates[j] = make(chan struct{})
				}
				ctx, cancel := context.WithCancel(t.Context())
				finished := make(chan error, 1)
				started := make(chan int, n)
				var dropped atomic.Int32
				winner := r.IntN(n)
				canceled := i%2 == 0
				go func() {
					got, _, err := race(ctx, eps, func(_ context.Context, ep Endpoint) (int, error) {
						j, _ := strconv.Atoi(ep.URL)
						started <- j
						<-gates[j]
						return j, nil
					}, func(int) { dropped.Add(1) })
					if err == nil && got != winner {
						err = fmt.Errorf("winner %d, want %d", got, winner)
					}
					finished <- err
				}()
				for range n {
					<-started
				}
				if canceled {
					cancel()
				} else {
					close(gates[winner])
				}
				err := <-finished
				if canceled && !errors.Is(err, context.Canceled) || !canceled && err != nil {
					t.Fatalf("round %d: %v", i, err)
				}
				for j := range gates {
					if canceled || j != winner {
						close(gates[j])
					}
				}
				synctest.Wait()
				cancel()
				want := n
				if !canceled {
					want--
				}
				if int(dropped.Load()) != want {
					t.Fatalf("closed %d, want %d", dropped.Load(), want)
				}
			}
		})
	})
	// LINK-RECOVERY, #10762. Only a down-to-up transition can shorten ordinary backoff.
	history(t, "LINK-RECOVERY", 0x05975a94091196af, func(t *testing.T, r *rand.Rand) {
		synctest.Test(t, func(t *testing.T) {
			for i := range 24 {
				down := r.IntN(5)
				limited := i%3 == 0
				status := 502
				if limited {
					status = 429
				}
				delay, probe := retryWait(&httpError{status: status, retry: time.Minute}, time.Minute)
				calls := 0
				var reach func(context.Context) bool
				if probe {
					reach = func(context.Context) bool { calls++; return calls > down }
				}
				o := Options{PairCheck: time.Hour}
				start := time.Now()
				o.waitWithProbe(t.Context(), delay, fileStamp{}, reach)
				want := delay
				if !limited && down > 0 {
					want = time.Duration(down) * probeEvery
				}
				if time.Since(start) != want || limited && calls != 0 {
					t.Fatalf("down=%d limited=%t duration=%s calls=%d", down, limited, time.Since(start), calls)
				}
			}
		})
	})
}

// Formal A4. A deliberately slow dial cannot allocate a worker for every queued
// endpoint. The next candidate still starts when a worker returns its slot.
func TestCandidateWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		eps := make([]Endpoint, maxParallelDials+4)
		for i := range eps {
			eps[i].URL = strconv.Itoa(i)
		}
		release, stop := make(chan struct{}, 1), make(chan struct{})
		defer close(stop)
		started := make(chan int, len(eps))
		done := make(chan error, 1)
		go func() {
			_, _, err := raceRanked(ctx, eps, true, func(_ context.Context, _ Endpoint, i int) (int, error) {
				started <- i
				select {
				case <-release:
				case <-stop:
				}
				return 0, syscall.ECONNREFUSED
			}, func(int) {})
			done <- err
		}()
		for range maxParallelDials {
			<-started
		}
		<-time.After(2 * stagger)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("exceeded the dial window")
		}
		release <- struct{}{}
		if next := <-started; next != maxParallelDials+1 {
			t.Fatalf("next ordinal %d", next)
		}
		cancel()
		if err := <-done; err == nil {
			t.Fatal("canceled unfinished race returned success")
		}
	})
}

func TestDefinitiveFailureAdvancesOnlyControl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eps := []Endpoint{{URL: "one"}, {URL: "two"}, {URL: "three"}}
		for _, test := range []struct {
			name    string
			control bool
			failure error
			want    time.Duration
		}{
			{"refused control", true, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, 0},
			{"refused pairing", false, syscall.ECONNREFUSED, 2 * stagger},
			{"hub response", true, &httpError{status: 429}, 2 * stagger},
		} {
			start := time.Now()
			got, _, err := raceRanked(t.Context(), eps, test.control, func(_ context.Context, ep Endpoint, ordinal int) (string, error) {
				if ordinal < len(eps) {
					return "", test.failure
				}
				return ep.URL, nil
			}, func(string) {})
			if err != nil || got != "three" || time.Since(start) != test.want {
				t.Fatalf("%s: %s after %s (%v), want %s", test.name, got, time.Since(start), err, test.want)
			}
		}
	})
}
