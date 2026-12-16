//go:build go1.25

package hub

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

type heartbeatSocket struct {
	writes chan []byte
	pings  chan time.Time
	pongs  chan struct{}
}

func (s *heartbeatSocket) Write(_ context.Context, _ websocket.MessageType, b []byte) error {
	s.writes <- b
	return nil
}
func (s *heartbeatSocket) Ping(ctx context.Context) error {
	s.pings <- time.Now()
	select {
	case <-s.pongs:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func startHeartbeatWriter(t *testing.T) (*client, *heartbeatSocket, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &client{out: make(chan []byte, 16), meta: clientMeta{updates: make(chan heartbeatConfig, 16), done: ctx.Done()}}
	s := &heartbeatSocket{writes: make(chan []byte, 16), pings: make(chan time.Time, 16), pongs: make(chan struct{}, 16)}
	done := make(chan error, 1)
	go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
	synctest.Wait()
	return c, s, done
}

func TestHeartbeatLegacyTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, s, done := startHeartbeatWriter(t)
		time.Sleep(19 * time.Second)
		requireThat(t, len(s.pings) == 0 && len(s.writes) == 0, "legacy connection sent early")
		time.Sleep(time.Second)
		synctest.Wait()
		requireThat(t, len(s.pings) == 1, "legacy ping must start at 20 seconds")
		time.Sleep(14 * time.Second)
		select {
		case err := <-done:
			t.Fatalf("early timeout: %v", err)
		default:
		}
		time.Sleep(time.Second)
		synctest.Wait()
		requireErrorIs(t, <-done, context.DeadlineExceeded)
	})
}

func TestHeartbeatChangeResetsTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s, _ := startHeartbeatWriter(t)
		h := &Hub{}
		time.Sleep(19 * time.Second)
		h.onClientHello(c, []byte(`{"heartbeat":{"interval":240,"pong_timeout":45}}`))
		synctest.Wait()
		checkHelloAck(t, <-s.writes, c.meta.heartbeat)
		time.Sleep(2 * time.Second)
		requireThat(t, len(s.pings) == 0, "old timer survived background negotiation")
		h.onClientHello(c, []byte(`{"heartbeat":{"interval":10,"pong_timeout":5}}`))
		synctest.Wait()
		checkHelloAck(t, <-s.writes, c.meta.heartbeat)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		requireThat(t, len(s.pings) == 1, "foreground negotiation waited for the old timer")
	})
}

func TestHeartbeatChangeWhileAwaitingPong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s, done := startHeartbeatWriter(t)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		h := &Hub{}
		h.onAppPing(c, []byte(`{"id":"pending"}`))
		synctest.Wait()
		requireEqual(t, string(<-s.writes), `{"id":"pending","type":"pong"}`, "app pong blocked")
		h.onClientHello(c, []byte(`{"heartbeat":{"interval":240,"pong_timeout":60}}`))
		synctest.Wait()
		checkHelloAck(t, <-s.writes, c.meta.heartbeat)
		time.Sleep(16 * time.Second)
		select {
		case err := <-done:
			t.Fatalf("old pong deadline survived: %v", err)
		default:
		}
		h.onClientHello(c, []byte(`{"heartbeat":{"interval":10,"pong_timeout":5}}`))
		synctest.Wait()
		requireErrorIs(t, <-done, context.DeadlineExceeded)
	})
}

func TestHeartbeatPongPreservesCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, s, done := startHeartbeatWriter(t)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		<-s.pings
		time.Sleep(3 * time.Second)
		s.pongs <- struct{}{}
		synctest.Wait()
		time.Sleep(17 * time.Second)
		synctest.Wait()
		requireThat(t, len(s.pings) == 1, "legacy cadence changed after pong")
		select {
		case err := <-done:
			t.Fatalf("completed pong timed out: %v", err)
		default:
		}
	})
}

func TestHeartbeatConnectionsNegotiateIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		background, bgSocket, _ := startHeartbeatWriter(t)
		_, legacySocket, _ := startHeartbeatWriter(t)
		(&Hub{}).onClientHello(background, []byte(`{"heartbeat":{"interval":240,"pong_timeout":60}}`))
		synctest.Wait()
		time.Sleep(20 * time.Second)
		synctest.Wait()
		requireThat(t, len(bgSocket.pings) == 0 && len(legacySocket.pings) == 1, "one connection's negotiation changed another connection")
	})
}

func TestHeartbeatAckFollowsBootstrapAndLiveQueueStaysBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Hub{events: newEventLog()}
		h.events.add([]byte(`{"type":"notice"}`), false, time.Now())
		c := &client{out: make(chan []byte, 512), bootstrap: &socketBootstrap{batches: make(chan [][]byte, 2)},
			meta: clientMeta{updates: make(chan heartbeatConfig, 1)}}
		h.helloLocked(c, wsHello{Type: "hello"}, h.events.stream, 0, true)
		c.bootstrap.publish(c.out, false)
		s := &heartbeatSocket{writes: make(chan []byte, 604)}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
		synctest.Wait()
		requireEqual(t, len(s.writes), 2, "hello and replay before snapshots")
		type event struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
		}
		for i := range 600 {
			frame, err := json.Marshal(event{"interaction", i})
			requireNoError(t, err)
			requireThat(t, c.queueProjected(frame), "lost live frame %d during bootstrap", i)
		}
		c.bootstrap.publish(c.out, true)
		hb := defaultHeartbeat()
		c.helloAck(hb)
		synctest.Wait()
		for i := range 602 {
			var msg event
			requireNoError(t, json.Unmarshal(<-s.writes, &msg))
			want := "interaction"
			switch i {
			case 0:
				want = "hello"
			case 1:
				want = "notice"
			default:
				requireEqual(t, msg.Index, i-2, "live frame order")
			}
			requireEqual(t, msg.Type, want, "bootstrap frame")
		}
		checkHelloAck(t, <-s.writes, hb)
		cancel()
		<-done
		for range 512 {
			requireThat(t, c.queue(nil), "lost live capacity")
		}
		requireThat(t, !c.queue(nil) && c.dropped.Load(), "the live limit grew with bootstrap")
	})
}

type lateWriteSocket struct {
	heartbeatSocket
	writesStarted int
}

func (s *lateWriteSocket) Write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	s.writesStarted++
	if s.writesStarted == 1 {
		<-ctx.Done()
	} // the peer accepted the write as its deadline expired
	return s.heartbeatSocket.Write(ctx, typ, b)
}

func TestHeartbeatCompletedWriteAndMinuteBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		c := &client{hub: h, device: "device", out: make(chan []byte, 2)}
		c.startSocketTraffic()
		old := time.Now().UTC().Truncate(time.Minute)
		synctest.Sleep(time.Until(old.Add(59 * time.Second)))
		c.meter.read.add(1)
		s := &lateWriteSocket{heartbeatSocket: heartbeatSocket{writes: make(chan []byte, 2), pings: make(chan time.Time, 2), pongs: make(chan struct{}, 2)}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		c.out <- []byte("first")
		go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
		synctest.Wait()
		synctest.Sleep(2 * time.Second)
		c.meter.read.add(2)
		c.out <- []byte("next")
		synctest.Sleep(19 * time.Second)
		synctest.Wait()
		requireEqual(t, len(s.writes), 2, "a successful first write keeps the writer running")
		cancel()
		<-done
		c.rotateSocketTraffic(time.Now(), true)
		defer h.flushTraffic(time.Now(), true)
		counts := map[string]int64{}
		for k, row := range h.traffic.rows {
			if k.event == "websocket_frame" {
				counts[k.minute.Format("15:04")+"/"+k.action] = row.bytes
			}
		}
		now := old.Add(time.Minute).Format("15:04")
		requireThat(t, len(counts) == 3 && counts[old.Format("15:04")+"/received"] == 1 && counts[now+"/received"] == 2 && counts[now+"/written"] == 9, "frame minutes: %v", counts)
	})
}

func TestReadOnlyRejectCancelsBeforePeerCloses(t *testing.T) {
	phone, server := slowNotifySocket(t)
	defer server.CloseNow()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &client{role: roleReadOnly, conn: server, cancel: cancel}
	h := &Hub{}
	done := make(chan struct{})
	go func() { defer close(done); h.onClientMessage(ctx, c, []byte(`{"type":"ping"}`)) }()
	receiveWithin(t, done, time.Second, "reader rejection while the peer is not reading")
	requireErrorIs(t, ctx.Err(), context.Canceled)
	_, _, err := phone.Read(t.Context())
	requireEqual(t, websocket.CloseStatus(err), wsCloseReadOnlyExpired, "disabled-session close")
}

func TestHeartbeatRenegotiationKeepsQueuedFramesBeforeAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &client{out: make(chan []byte, 1), meta: clientMeta{updates: make(chan heartbeatConfig, 1), done: ctx.Done()}}
		c.out <- []byte(`{"type":"look","id":"old"}`)
		handled := make(chan struct{})
		go func() {
			defer close(handled)
			(&Hub{}).onClientMessage(ctx, c, []byte(`{"type":"client_hello","heartbeat":{"interval":10}}`))
		}()
		synctest.Wait()
		var applied heartbeatConfig
		var atWrite []heartbeatConfig
		s := &stubWSWriter{onWrite: func() { atWrite = append(atWrite, applied) }}
		done := make(chan error, 1)
		go func() { done <- c.writeWS(ctx, s, func(hb heartbeatConfig) { applied = hb }) }()
		<-handled
		synctest.Wait()
		requireEqual(t, len(s.written), 2, "frame count")
		requireEqual(t, string(s.written[0]), `{"type":"look","id":"old"}`, "previous contract frame")
		checkHelloAck(t, s.written[1], atWrite[1])
		requireThat(t, !atWrite[0].negotiated && atWrite[1].negotiated && !c.dropped.Load(), "settings applied outside the ack's FIFO position")
		cancel()
		<-done
	})
}

type pacedHeartbeatSocket struct {
	writeDelay time.Duration
	writes     int
	pings      chan context.Context
	pongs      chan struct{}
	onWrite    func()
}

func (s *pacedHeartbeatSocket) Write(ctx context.Context, _ websocket.MessageType, _ []byte) error {
	if s.writeDelay > 0 {
		select {
		case <-time.After(s.writeDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.writes++
	if s.onWrite != nil {
		s.onWrite()
	}
	return nil
}

func (s *pacedHeartbeatSocket) Ping(ctx context.Context) error {
	s.pings <- ctx
	select {
	case <-s.pongs:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestHeartbeatPongDeadlineNotStarvedByQueuedFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &client{out: make(chan []byte, 32), meta: clientMeta{updates: make(chan heartbeatConfig, 1), done: ctx.Done()}}
		s := &pacedHeartbeatSocket{
			writeDelay: time.Second,
			pings:      make(chan context.Context, 4),
			pongs:      make(chan struct{}, 4),
			onWrite: func() {
				// Keep c.out saturated so a non-prioritized select could keep choosing out past pongDeadline.
				select {
				case c.out <- []byte(`{"type":"event"}`):
				default:
				}
			},
		}
		done := make(chan error, 1)
		go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
		synctest.Wait()

		// Advance to the first protocol ping (20s), then flood c.out continuously for the 15s pong timeout.
		time.Sleep(20 * time.Second)
		synctest.Wait()
		pingCtx := <-s.pings
		for range cap(c.out) {
			c.out <- []byte(`{"type":"event"}`)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()

		requireErrorIs(t, <-done, context.DeadlineExceeded)
		requireEqual(t, s.writes, 15, "must stop writing immediately once pong deadline expires")
		requireErrorIs(t, pingCtx.Err(), context.Canceled)
	})
}

func TestHeartbeatPongDeadlineInterruptsBootstrapPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		batches := make(chan [][]byte, 1)
		batch := make([][]byte, 50)
		for i := range batch {
			batch[i] = []byte(`{"type":"snapshot"}`)
		}
		batches <- batch
		close(batches)

		c := &client{
			out:       make(chan []byte, 8),
			bootstrap: &socketBootstrap{batches: batches},
			meta:      clientMeta{updates: make(chan heartbeatConfig, 1), done: ctx.Done()},
		}
		s := &pacedHeartbeatSocket{
			writeDelay: time.Second,
			pings:      make(chan context.Context, 4),
			pongs:      make(chan struct{}, 4),
		}
		done := make(chan error, 1)
		go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()

		// 20s triggers ping during pending drain; 15s later pongDeadline must abort before all 50 frames write.
		time.Sleep(35 * time.Second)
		synctest.Wait()

		pingCtx := <-s.pings
		requireErrorIs(t, <-done, context.DeadlineExceeded)
		requireEqual(t, s.writes, 35, "pending bootstrap batch must not starve ping/pong deadline")
		requireErrorIs(t, pingCtx.Err(), context.Canceled)
	})
}

func TestHeartbeatPingContextCanceledOnPong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &client{out: make(chan []byte, 4), meta: clientMeta{updates: make(chan heartbeatConfig, 1), done: ctx.Done()}}
		s := &pacedHeartbeatSocket{
			pings: make(chan context.Context, 4),
			pongs: make(chan struct{}, 4),
		}
		done := make(chan error, 1)
		go func() { done <- c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
		synctest.Wait()

		time.Sleep(20 * time.Second)
		synctest.Wait()
		pingCtx := <-s.pings
		requireThat(t, pingCtx.Err() == nil, "ping context should stay live while awaiting pong")

		s.pongs <- struct{}{}
		synctest.Wait()
		requireErrorIs(t, pingCtx.Err(), context.Canceled)

		cancel()
		requireErrorIs(t, <-done, context.Canceled)
	})
}
