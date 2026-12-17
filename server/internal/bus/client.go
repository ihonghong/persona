package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrOffline: the client has no connection to the hub that said its handshake right now.
var ErrOffline = errors.New("not connected to the hub")

// stableAfter: a connection that stayed up this long starts the backoff over when it drops.
const stableAfter = time.Minute

// Long retries probe health and reconnect when an initially unreachable hub recovers.
const (
	probeOver  = 3 * time.Second
	probeEvery = 2 * time.Second
)

// Require a lead larger than small wall-clock corrections before inferring sleep.
const sleepThreshold = 5 * time.Second

// HelloHandler runs before the peer is published.
type HelloHandler func(json.RawMessage) error

// Client reconnects and handshakes with capped backoff until cancellation or token revocation.
type Client struct {
	Hub        string       // the hub's base URL, http(s)://host:port
	Token      string       // the service's bus token
	HTTPClient *http.Client // optional: a TLS client pinned to the hub's key for its public port

	// HelloParams is evaluated per handshake. OnHello runs before the peer is published.
	HelloMethod string
	HelloParams func() any
	OnHello     HelloHandler
	// OnConnecting binds both handlers to this transport before any event or
	// handshake response arrives. When set, the pair replaces OnEvent and OnHello.
	OnConnecting func() (rpc.EventHandler, HelloHandler)

	// OnRequest answers the hub's calls, OnEvent takes its one-way events (nil: calls fail, events are dropped).
	OnRequest rpc.Handler
	OnEvent   rpc.EventHandler
	// Cancels are the methods whose calls tell the hub when their caller stops waiting (rpc.Peer.Cancels).
	Cancels map[string]bool

	Logf func(format string, args ...any)
	// Zero values are the protocol's: 1 s doubling to a minute; a ping every 30 s, 20 s for its pong.
	Backoff, MaxBackoff    time.Duration
	PingEvery, PingTimeout time.Duration
	// StopWhenRevoked ends Run on explicit revocation.
	StopWhenRevoked bool
	// StopWhenRejected also accepts a legacy plain refusal when StopWhenRevoked is enabled.
	StopWhenRejected bool
	// Uncompressed skips permessage-deflate for local services.
	Uncompressed bool
	// ManagerLanes enables framing for a manager that offers assistantwire.CapabilityBusLanes in HelloParams.
	ManagerLanes bool

	// Tests can override the probe schedule, message limit, and wall clock.
	probeOver, probeEvery time.Duration
	maxMessage            int
	wallNow               func() time.Time

	mu   sync.Mutex
	peer *rpc.Peer     // the connection that said its handshake; nil between connections
	up   chan struct{} // closed while peer is set
}

func orDefault[T ~int | ~int64](d, def T) T {
	if d > 0 {
		return d
	}
	return def
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// Run keeps the connection up until ctx ends, and returns ctx's error (or ErrRevoked, with StopWhenRevoked).
func (c *Client) Run(ctx context.Context) error {
	if c.HelloMethod == "" {
		return errors.New("bus: the client has no HelloMethod")
	}
	most := orDefault(c.MaxBackoff, time.Minute)
	first := min(orDefault(c.Backoff, time.Second), most)
	delay := first
	reach := c.prober()
	for {
		began := time.Now()
		helloed, err := c.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if helloed && time.Since(began) >= stableAfter {
			delay = first
		}
		if c.StopWhenRevoked && (errors.Is(err, ErrRevoked) || c.StopWhenRejected && errors.Is(err, ErrRejected)) {
			c.logf("bus: the hub refused this token: %v; not trying again", err)
			if !errors.Is(err, ErrRevoked) {
				err = fmt.Errorf("%w (%v)", ErrRevoked, err)
			}
			return err
		}
		rejected := errors.Is(err, ErrRejected)
		wait := delay
		if rejected {
			wait = most // the hub answered, and said no: only someone fixing the token helps
		} else {
			delay += min(delay, most-delay)
		}
		c.logf("bus: the connection to the hub ended: %v; again in %s", err, wait)
		slept, err := c.pause(ctx, wait, reach, rejected)
		if err != nil {
			return err
		}
		if slept {
			delay = first
			c.logf("bus: the computer slept; reconnecting now")
		}
	}
}

// pause can end an ordinary wait early on wake or when an initially unreachable hub recovers.
// Its first result reports sleep so Run can reset the backoff.
func (c *Client) pause(ctx context.Context, d time.Duration, reach func(context.Context, time.Duration) bool, rejected bool) (bool, error) {
	began := time.Now()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	if rejected {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		}
	}

	wallBegan := c.wallTime(began)
	slept := func() bool {
		now := time.Now()
		elapsed, wallElapsed := now.Sub(began), c.wallTime(now).Sub(wallBegan)
		return wallElapsed > elapsed && wallElapsed-elapsed > sleepThreshold
	}
	every := orDefault(c.probeEvery, probeEvery)
	probe := false
	if reach != nil && d > orDefault(c.probeOver, probeOver) {
		probe = !reach(ctx, every)
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if slept() {
			return true, nil
		}
	}
	var check <-chan time.Time
	if d > every || probe {
		t := time.NewTicker(every)
		defer t.Stop()
		check = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return slept(), nil
		case <-check:
			if slept() {
				return true, nil
			}
			if !probe {
				continue
			}
			recovered := reach(ctx, every)
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if slept() {
				return true, nil
			}
			if recovered {
				c.logf("bus: the hub answers again; trying now")
				return false, nil
			}
		}
	}
}

// wallTime removes the monotonic reading from the same clock sample used for elapsed time.
func (c *Client) wallTime(now time.Time) time.Time {
	if c.wallNow != nil {
		now = c.wallNow()
	}
	return now.Round(0)
}

// healthPath is the hub's one route without authentication (hub/hello.go): {"ok": true, …} while it runs.
const healthPath = "/api/v1/health"

// prober checks the hub's health through the same proxy or pinned client used for upgrades.
func (c *Client) prober() func(ctx context.Context, within time.Duration) bool {
	u, err := HTTPURL(c.Hub, healthPath)
	if err != nil {
		return nil
	}
	hc := cmp.Or(c.HTTPClient, http.DefaultClient)
	return func(ctx context.Context, within time.Duration) bool {
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return false
		}
		resp, err := hc.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var body struct {
			OK bool `json:"ok"`
		}
		return resp.StatusCode/100 == 2 && json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) == nil && body.OK
	}
}

// HTTPURL resolves a Hub path through the same reverse proxy as the bus.
func HTTPURL(hub, path string) (string, error) {
	base, err := hubURL(hub, path)
	if err != nil {
		return "", err
	}
	switch base.Scheme {
	case "ws":
		base.Scheme = "http"
	case "wss":
		base.Scheme = "https"
	}
	return base.String(), nil
}

// session is one connection: dial, handshake, serve until it drops. helloed: the handshake went through.
func (c *Client) session(ctx context.Context) (helloed bool, err error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mode := websocket.CompressionContextTakeover
	if c.Uncompressed {
		mode = websocket.CompressionDisabled
	}
	ws, err := upgrade(sctx, c.Hub, c.Token, c.HTTPClient, Path, "", mode, false)
	if err != nil {
		return false, err
	}
	defer ws.CloseNow()
	limit := orDefault(c.maxMessage, MaxMessage)
	conn := newConn(sctx, ws, int64(limit))
	p := rpc.New("s", conn)
	p.ReadLimit, p.WriteLimit = limit, limit
	p.OnWriteRejected = func(kind, op string, size, max int) {
		c.logf("bus: rejected outgoing %s %s: %d bytes (limit %d)", kind, op, size, max)
	}
	p.OnRequest, p.OnEvent, p.Cancels = c.OnRequest, c.OnEvent, c.Cancels
	if c.ManagerLanes {
		EnableManagerLanes(p)
		enableManagerReplies(p)
		// The manager is the sole initiator of an upgrade, after reading the hub's hello.
		p.AcceptLanes = func() bool { return false }
		answer := p.OnRequest
		p.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == MethodPing {
				return struct{}{}, nil
			}
			if answer == nil {
				return nil, fmt.Errorf("no handler for %s", method)
			}
			return answer(ctx, method, params)
		}
	}
	onHello := c.OnHello
	if c.OnConnecting != nil {
		p.OnEvent, onHello = c.OnConnecting()
	}
	served := make(chan error, 1)
	go func() { served <- p.Serve(sctx, conn) }()
	go func() {
		err := conn.Keepalive(sctx, p, orDefault(c.PingEvery, PingEvery), orDefault(c.PingTimeout, PingTimeout))
		if sctx.Err() == nil {
			c.logf("bus: %v: hanging up", err)
			_ = ws.CloseNow()
		}
	}()

	var params any = map[string]any{}
	if c.HelloParams != nil {
		params = c.HelloParams()
	}
	var res json.RawMessage
	hctx, hcancel := context.WithTimeout(sctx, HelloTimeout)
	err = p.Call(hctx, c.HelloMethod, params, &res)
	if err != nil {
		err = helloError(err, p, served, sctx, hctx)
		hcancel()
		return false, fmt.Errorf("%s: %w", c.HelloMethod, err)
	}
	hcancel()
	if c.ManagerLanes {
		c.upgradeManagerLanes(sctx, p, res)
	}
	if onHello != nil {
		if err := onHello(res); err != nil {
			return false, err
		}
	}
	c.setPeer(p)
	defer c.setPeer(nil)
	select {
	case err := <-served:
		return true, closeReason(err)
	case <-p.Done():
		// A service can close its peer while Serve is still in a handler. Retire the socket immediately.
		return true, closeReason(cmp.Or(p.Err(), rpc.ErrClosed))
	}
}

// helloError preserves a refusal or explicit revocation that raced with the handshake write.
func helloError(err error, p *rpc.Peer, served <-chan error, sctx, hctx context.Context) error {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		if coded.Code == CodeWrongIdentity {
			return fmt.Errorf("%w: %s", ErrRejected, coded.Message)
		}
		return err
	}
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return closeReason(err)
	}
	perr := p.Err()
	if perr != nil {
		if errors.As(perr, &ce) {
			return closeReason(perr)
		}
		err = perr // A write may have closed the RPC peer before Serve returned the close frame.
	}
	if sctx.Err() != nil || hctx.Err() != nil {
		return err
	}
	// Allow the reader to publish a close frame racing with a failed write.
	select {
	case serr := <-served:
		if serr != nil && (perr == nil || errors.As(serr, &ce)) {
			return closeReason(serr)
		}
	case <-time.After(50 * time.Millisecond):
	case <-hctx.Done():
	case <-sctx.Done():
	}
	return err
}

// closeReason says why the hub closed the connection: a revoked token or a refused handshake is ErrRejected.
func closeReason(err error) error {
	var ce websocket.CloseError
	if !errors.As(err, &ce) {
		return err
	}
	switch ce.Code {
	case CloseRevoked:
		return fmt.Errorf("%w: %s", ErrRevoked, ce.Reason)
	case CloseRefused:
		return fmt.Errorf("%w: %s", ErrRejected, ce.Reason)
	case CloseReplaced:
		return fmt.Errorf("replaced by a newer connection: %s", ce.Reason)
	}
	return err
}

func (c *Client) setPeer(p *rpc.Peer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p != nil && c.peer == nil {
		close(c.ready())
	} else if p == nil && c.peer != nil {
		c.up = nil
	}
	c.peer = p
}

// ready returns the current handshake signal while mu is held.
func (c *Client) ready() chan struct{} {
	if c.up == nil {
		c.up = make(chan struct{})
	}
	return c.up
}

// Peer is the connection that said its handshake, nil while there is none.
func (c *Client) Peer() *rpc.Peer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peer
}

// Wait returns once the client is connected and its handshake went through, or when ctx ends.
func (c *Client) Wait(ctx context.Context) error {
	c.mu.Lock()
	up := c.ready()
	c.mu.Unlock()
	select {
	case <-up:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Call calls a hub method on the current connection (ErrOffline while there is none).
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	p := c.Peer()
	if p == nil {
		return ErrOffline
	}
	return p.Call(ctx, method, params, out)
}

// Notify sends the hub a one-way event on the current connection (ErrOffline while there is none).
func (c *Client) Notify(event string, params any) error {
	p := c.Peer()
	if p == nil {
		return ErrOffline
	}
	return p.Notify(event, params)
}

const (
	// EventCredentialRevoked tells managers which device credential was signed out.
	EventCredentialRevoked = "credential.revoked"
	// MethodCredentialRevoked checks a queued message's sender even if its manager missed the event.
	MethodCredentialRevoked = "credential.is_revoked"
)

// DeviceCredential identifies a device credential by its hub-issued ID.
type DeviceCredential struct {
	ID string `json:"credential_id"`
}

// CredentialStatus is the hub's answer about a device credential.
type CredentialStatus struct {
	Revoked bool `json:"revoked"`
}

// CredentialRevoked checks the hub before a manager sends a queued message with device provenance.
func CredentialRevoked(ctx context.Context, call func(context.Context, string, any, any) error, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var status CredentialStatus
	err := call(ctx, MethodCredentialRevoked, DeviceCredential{ID: id}, &status)
	return status.Revoked, err
}
