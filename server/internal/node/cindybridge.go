package node

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cindy"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin RuntimeHost wiring for the in-process Cindy bridge. The bridge protocol
// and adapter logic live in server/internal/agentexec/cindy; this file only owns
// the RuntimeHost lifecycle state and the Node engine probe.

const cindyRuntimeID = cindy.RuntimeID

// Compatibility aliases for the node white-box tests that predate the Cindy
// extraction. The implementation lives in server/internal/agentexec/cindy.
type cindyDBRow = cindy.DBRow

var mapCindySessionRow = cindy.MapSessionRow

// Test and lifecycle knobs. Tests override these to isolate timing and the binary.
var (
	cindyBridgePoll    = cindy.PollInterval
	cindyBridgeRestart = cindy.RestartInterval
	cindyBin           = cindy.FindBin
)

// cindyBridgeState is the RuntimeHost-owned lifecycle wrapper for the Cindy bridge.
type cindyBridgeState struct {
	// lifecycleMu serializes start/stop transitions across unlocked waits (<-done); always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	status      string
}

// setCindyBridge starts or stops the Cindy runtime bridge on rh.
func (rh *RuntimeHost) setCindyBridge(on bool) {
	if !on {
		rh.stopCindyBridge("the engine is not Cindy any more")
		return
	}
	b := &rh.cindy
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return
	}
	base := rh.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	done := make(chan struct{})
	b.cancel, b.done, b.status = cancel, done, ""
	go rh.cindyBridgeLoop(ctx, done)
}

func (rh *RuntimeHost) stopCindyBridge(reason string) {
	b := &rh.cindy
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel == nil {
		return
	}
	b.cancel()
	b.cancel = nil
	done := b.done
	b.mu.Unlock()
	<-done
	b.mu.Lock()
	if reason != "" {
		rh.logger.Printf("cindy bridge: stopped (%s)", reason)
	}
}

func (rh *RuntimeHost) cindyBridgeStatus() string {
	rh.cindy.mu.Lock()
	defer rh.cindy.mu.Unlock()
	if rh.cindy.cancel == nil {
		return ""
	}
	return rh.cindy.status
}

func (rh *RuntimeHost) setCindyStatus(s string) {
	rh.cindy.mu.Lock()
	rh.cindy.status = s
	rh.cindy.mu.Unlock()
}

func (rh *RuntimeHost) cindyBridgeLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		ep, ok := cindy.DiscoverEndpoint(ctx, cindy.DataDirs())
		if ok && (ep.BaseURL != "" || ep.DBPath != "") {
			err := rh.runCindyBridge(ctx, ep)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rh.setCindyStatus(err.Error())
				rh.logger.Printf("cindy bridge: %v (again in %s)", err, cindyBridgeRestart)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cindyBridgeRestart):
		}
	}
}

func (rh *RuntimeHost) runCindyBridge(ctx context.Context, ep *cindy.Endpoint) error {
	// If an external runtime connection already owns "cindy", yield until it leaves.
	if rh.reg != nil {
		rh.reg.mu.Lock()
		existing := rh.reg.byRuntime(cindyRuntimeID)
		rh.reg.mu.Unlock()
		if existing != nil {
			return nil
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostEnd, bridgeEnd := net.Pipe()
	go func() {
		rh.serveConn(ctx, hostEnd, "")
		cancel()
	}()
	ver := ep.Version
	if ver == "" {
		ver = cindy.InstalledVersion(cindyBin(), cindy.DataDirs())
	}
	if ver == "" {
		ver = rh.version
	}
	b := cindy.NewBridge(ep, bridgeEnd, rh.logger.Printf)
	b.SetPollInterval(cindyBridgePoll)
	rh.setCindyStatus("")
	return b.Run(ctx, ver)
}

// cindyEngine is the Cindy engine as found on this machine for node.info: available when its runtime bridge is
// connected, its host / desktop endpoint or database is present, or the `cindy` application is installed.
func (n *Node) cindyEngine(ctx context.Context) proto.Engine {
	e := proto.Engine{ID: proto.EngineCindy, Name: proto.EngineNames[proto.EngineCindy]}
	var h *runtimeConn
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		h = n.runtimes.byRuntime(cindyRuntimeID)
		n.runtimes.mu.Unlock()
	}
	dirs := cindy.DataDirs()
	bin := cindyBin()
	if h != nil {
		h.mu.Lock()
		e.Version = h.hello.Version
		h.mu.Unlock()
		if e.Version == "" {
			e.Version = cindy.InstalledVersion(bin, dirs)
		}
		e.Available = true
		return e
	}
	if ep, ok := cindy.DiscoverEndpoint(ctx, dirs); ok {
		e.Available = true
		e.Version = ep.Version
	}
	if bin != "" {
		e.Available = true
	}
	if e.Version == "" && (e.Available || bin != "") {
		e.Version = cindy.InstalledVersion(bin, dirs)
	}
	if n.runtimeHost != nil && e.Available {
		if s := n.runtimeHost.cindyBridgeStatus(); s != "" {
			e.Note = "Cindy 在运行，但 Persona 连不上它：" + s
		}
	}
	return e
}
