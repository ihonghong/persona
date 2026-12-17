package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"

	machinelocal "github.com/nwverse/persona/server/internal/machineops/local"
	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// machineServiceRunner is the node-side injection seam for service actions. The command, timeout and
// protection logic lives in machineops/local; these fields let RPC tests substitute deterministic
// commands without a real systemd/launchd/Docker.
type machineServiceRunner struct {
	goos     string
	uid      func() int
	lookPath func(string) (string, error)
	run      func(ctx context.Context, maxBytes int, name string, args ...string) ([]byte, bool, error)
}

func (n *Node) servicesRunner() *machineServiceRunner {
	if n.serviceRunner != nil {
		return n.serviceRunner
	}
	return &machineServiceRunner{
		goos:     runtime.GOOS,
		uid:      os.Getuid,
		lookPath: exec.LookPath,
		run:      machinelocal.RunBoundedCommand,
	}
}

// controller builds the standalone local controller matching this runner's injected dependencies.
func (r *machineServiceRunner) controller() *machinelocal.ServiceController {
	return machinelocal.NewServiceController(
		machinelocal.WithGOOS(r.goos),
		machinelocal.WithUID(r.uid),
		machinelocal.WithLookPath(r.lookPath),
		machinelocal.WithCommandRunner(r.run),
	)
}

func init() {
	nodeRPC(proto.MethodMachineServiceAction, (*Node).machineServiceAction)
}

func (n *Node) machineServiceAction(ctx context.Context, params json.RawMessage) (any, error) {
	var a proto.MachineServiceActionParams
	if len(params) == 0 || json.Unmarshal(params, &a) != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: "invalid machine.service_action params"}
	}
	if err := proto.ValidateServiceID(a.Kind, a.ID); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
	}
	if err := proto.ValidateServiceAction(a.Action); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
	}
	if !a.Confirmed {
		return nil, &rpc.Error{Code: "bad_request", Message: "explicit confirmation is required"}
	}

	r := n.servicesRunner()
	if protected, note := machineprobe.IsProtectedService(a.Kind, a.ID, a.ID.String()); protected {
		return nil, &rpc.Error{Code: proto.CodeServiceProtected, Message: note}
	}

	switch a.Kind {
	case proto.ServiceKindSystemd:
		if r.goos != "linux" {
			return nil, &rpc.Error{Code: "bad_request", Message: "systemd is only available on Linux"}
		}
		return r.systemdAction(ctx, a.ID, a.Action)
	case proto.ServiceKindLaunchd:
		if r.goos != "darwin" {
			return nil, &rpc.Error{Code: "bad_request", Message: "launchd is only available on macOS"}
		}
		return r.launchdAction(ctx, a.ID, a.Action)
	case proto.ServiceKindDocker:
		return r.dockerAction(ctx, a.ID, a.Action)
	default:
		return nil, &rpc.Error{Code: "bad_request", Message: "invalid service kind"}
	}
}

func (r *machineServiceRunner) systemdAction(ctx context.Context, unit proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().SystemdAction(ctx, unit, action)
}

func (r *machineServiceRunner) launchdAction(ctx context.Context, label proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().LaunchdAction(ctx, label, action)
}

func (r *machineServiceRunner) dockerAction(ctx context.Context, id proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().DockerAction(ctx, id, action)
}
