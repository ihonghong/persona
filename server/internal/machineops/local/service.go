package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	serviceListTimeout   = 10 * time.Second
	serviceActionTimeout = 20 * time.Second
)

// ServiceCommandRunner runs one bounded local command and reports whether its output was truncated.
type ServiceCommandRunner func(ctx context.Context, maxBytes int, name string, args ...string) ([]byte, bool, error)

// ServiceController performs the permitted service actions on this machine (systemd, launchd, Docker).
// Its dependencies are fields so the RPC layer and tests can substitute deterministic commands; the
// zero construction via NewServiceController wires the real operating-system calls.
type ServiceController struct {
	goos     string
	uid      func() int
	lookPath func(string) (string, error)
	run      ServiceCommandRunner
}

// ServiceOption configures a ServiceController.
type ServiceOption func(*ServiceController)

// WithGOOS overrides the target operating system (tests and cross-platform checks).
func WithGOOS(goos string) ServiceOption {
	return func(c *ServiceController) { c.goos = goos }
}

// WithUID overrides the current user id lookup (macOS launchd target).
func WithUID(uid func() int) ServiceOption {
	return func(c *ServiceController) { c.uid = uid }
}

// WithLookPath overrides executable discovery. A nil lookup keeps the real default.
func WithLookPath(lookPath func(string) (string, error)) ServiceOption {
	return func(c *ServiceController) {
		if lookPath != nil {
			c.lookPath = lookPath
		}
	}
}

// WithCommandRunner overrides command execution. A nil runner keeps the real default.
func WithCommandRunner(run ServiceCommandRunner) ServiceOption {
	return func(c *ServiceController) {
		if run != nil {
			c.run = run
		}
	}
}

// NewServiceController builds a controller backed by the real operating system.
func NewServiceController(opts ...ServiceOption) *ServiceController {
	c := &ServiceController{
		goos:     runtime.GOOS,
		uid:      os.Getuid,
		lookPath: exec.LookPath,
		run:      RunBoundedCommand,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// RunBoundedCommand runs a command with a capped combined stdout/stderr buffer.
func RunBoundedCommand(ctx context.Context, maxBytes int, name string, args ...string) ([]byte, bool, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	w := machineprobe.NewServiceTailBuffer(maxBytes)
	cmd.Stdout = w
	cmd.Stderr = w
	err := cmd.Run()
	return w.Bytes(), w.Truncated(), err
}

// Run dispatches one validated service action on the local machine. The RPC layer owns parameter
// decoding, action confirmation and the first protection check; this performs the OS operation and
// repeats the protection check after Docker name resolution.
func (c *ServiceController) Run(ctx context.Context, kind proto.ServiceKind, id proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	switch kind {
	case proto.ServiceKindSystemd:
		if c.goos != "linux" {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "systemd is only available on Linux"}
		}
		return c.SystemdAction(ctx, id, action)
	case proto.ServiceKindLaunchd:
		if c.goos != "darwin" {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "launchd is only available on macOS"}
		}
		return c.LaunchdAction(ctx, id, action)
	case proto.ServiceKindDocker:
		return c.DockerAction(ctx, id, action)
	default:
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "invalid service kind"}
	}
}

// SystemdAction runs a systemctl --user action.
func (c *ServiceController) SystemdAction(ctx context.Context, unit proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	if _, err := c.lookPath("systemctl"); err != nil {
		return proto.MachineServiceActionResult{}, errors.New("systemctl not found")
	}
	cctx, cancel := context.WithTimeout(ctx, serviceActionTimeout)
	defer cancel()
	out, _, err := c.run(cctx, 16*1024, "systemctl", "--user", action, "--", unit.String())
	if err != nil {
		if cctx.Err() != nil {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "timeout", Message: "systemctl timed out"}
		}
		return proto.MachineServiceActionResult{}, errors.New(machineprobe.FirstErrorLine(out, err))
	}
	return proto.MachineServiceActionResult{
		Kind:   proto.ServiceKindSystemd,
		ID:     unit,
		Action: action,
		OK:     true,
		Output: strings.TrimSpace(string(out)),
	}, nil
}

// LaunchdAction runs a launchctl action targeting the current user's GUI domain.
func (c *ServiceController) LaunchdAction(ctx context.Context, label proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	if _, err := c.lookPath("launchctl"); err != nil {
		return proto.MachineServiceActionResult{}, errors.New("launchctl not found")
	}
	uid := 0
	if c.uid != nil {
		uid = c.uid()
	}
	target := fmt.Sprintf("gui/%d/%s", uid, label)
	var args []string
	switch action {
	case proto.ServiceActionStart:
		args = []string{"kickstart", target}
	case proto.ServiceActionRestart:
		args = []string{"kickstart", "-k", target}
	case proto.ServiceActionStop:
		args = []string{"kill", "SIGTERM", target}
	default:
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "invalid service action"}
	}
	cctx, cancel := context.WithTimeout(ctx, serviceActionTimeout)
	defer cancel()
	out, _, err := c.run(cctx, 16*1024, "launchctl", args...)
	if err != nil {
		if cctx.Err() != nil {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "timeout", Message: "launchctl timed out"}
		}
		return proto.MachineServiceActionResult{}, errors.New(machineprobe.FirstErrorLine(out, err))
	}
	return proto.MachineServiceActionResult{
		Kind:   proto.ServiceKindLaunchd,
		ID:     label,
		Action: action,
		OK:     true,
		Output: strings.TrimSpace(string(out)),
	}, nil
}

// DockerAction resolves a container name before acting so Persona's own containers cannot be
// controlled by passing a container ID; it fails closed when the name cannot be resolved.
func (c *ServiceController) DockerAction(ctx context.Context, id proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	if _, err := c.lookPath("docker"); err != nil {
		return proto.MachineServiceActionResult{}, errors.New("docker not found")
	}
	rawID := id.String()
	inspectCtx, inspectCancel := context.WithTimeout(ctx, serviceListTimeout)
	inspectOut, _, inspectErr := c.run(inspectCtx, 4096, "docker", "inspect", "--format", "{{.Name}}", "--", rawID)
	inspectCtxErr := inspectCtx.Err()
	inspectCancel()
	if inspectErr != nil {
		if inspectCtxErr != nil {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "timeout", Message: "docker inspect timed out"}
		}
		return proto.MachineServiceActionResult{}, errors.New(machineprobe.FirstErrorLine(inspectOut, inspectErr))
	}
	resolvedName := strings.TrimPrefix(strings.TrimSpace(string(inspectOut)), "/")
	if resolvedName == "" {
		return proto.MachineServiceActionResult{}, errors.New("unable to resolve docker container name")
	}
	if protected, note := machineprobe.IsProtectedService(proto.ServiceKindDocker, id, resolvedName); protected {
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: proto.CodeServiceProtected, Message: note}
	}

	cctx, cancel := context.WithTimeout(ctx, serviceActionTimeout)
	defer cancel()
	out, _, err := c.run(cctx, 16*1024, "docker", action, "--", rawID)
	if err != nil {
		if cctx.Err() != nil {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "timeout", Message: "docker command timed out"}
		}
		return proto.MachineServiceActionResult{}, errors.New(machineprobe.FirstErrorLine(out, err))
	}
	return proto.MachineServiceActionResult{
		Kind:   proto.ServiceKindDocker,
		ID:     id,
		Action: action,
		OK:     true,
		Output: strings.TrimSpace(string(out)),
	}, nil
}
