package local_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func fakeLookPath() func(string) (string, error) {
	return func(bin string) (string, error) { return "/usr/bin/" + bin, nil }
}

func TestServiceLaunchdCommandShape(t *testing.T) {
	var got []string
	c := local.NewServiceController(
		local.WithGOOS("darwin"),
		local.WithUID(func() int { return 501 }),
		local.WithLookPath(fakeLookPath()),
		local.WithCommandRunner(func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			got = append([]string{name}, args...)
			return nil, false, nil
		}),
	)
	res, err := c.Run(context.Background(), proto.ServiceKindLaunchd, proto.ServiceID("homebrew.mxcl.redis"), proto.ServiceActionRestart)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("expected ok result: %+v", res)
	}
	if want := "launchctl kickstart -k gui/501/homebrew.mxcl.redis"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestServiceSystemdRejectsOtherOS(t *testing.T) {
	c := local.NewServiceController(local.WithGOOS("windows"))
	_, err := c.Run(context.Background(), proto.ServiceKindSystemd, proto.ServiceID("redis.service"), proto.ServiceActionStart)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "bad_request" {
		t.Fatalf("expected bad_request on non-Linux, got %v", err)
	}
}

func TestServiceDockerResolvesNameBeforeAction(t *testing.T) {
	var calls [][]string
	c := local.NewServiceController(
		local.WithGOOS("linux"),
		local.WithLookPath(fakeLookPath()),
		local.WithCommandRunner(func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			calls = append(calls, append([]string{name}, args...))
			if name == "docker" && len(args) > 0 && args[0] == "inspect" {
				return []byte("/my-web\n"), false, nil
			}
			return []byte("ok\n"), false, nil
		}),
	)
	if _, err := c.Run(context.Background(), proto.ServiceKindDocker, proto.ServiceID("112233445566"), proto.ServiceActionStop); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0][1] != "inspect" || calls[1][1] != "stop" {
		t.Fatalf("expected inspect then stop, got %#v", calls)
	}
}

func TestServiceDockerFailsClosedOnInspectError(t *testing.T) {
	var calls [][]string
	c := local.NewServiceController(
		local.WithGOOS("linux"),
		local.WithLookPath(fakeLookPath()),
		local.WithCommandRunner(func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			calls = append(calls, append([]string{name}, args...))
			if name == "docker" && len(args) > 0 && args[0] == "inspect" {
				return []byte("Error response from daemon: busy\n"), false, errors.New("exit status 1")
			}
			return []byte("ok\n"), false, nil
		}),
	)
	if _, err := c.Run(context.Background(), proto.ServiceKindDocker, proto.ServiceID("112233445566"), proto.ServiceActionStop); err == nil {
		t.Fatal("expected inspect failure to refuse the action")
	}
	if len(calls) != 1 || calls[0][1] != "inspect" {
		t.Fatalf("docker action must not run after inspect failure, got %#v", calls)
	}
}

func TestServiceDockerEmptyResolvedNameRefuses(t *testing.T) {
	c := local.NewServiceController(
		local.WithGOOS("linux"),
		local.WithLookPath(fakeLookPath()),
		local.WithCommandRunner(func(_ context.Context, _ int, name string, args ...string) ([]byte, bool, error) {
			if name == "docker" && len(args) > 0 && args[0] == "inspect" {
				return []byte("/\n"), false, nil
			}
			return []byte("ok\n"), false, nil
		}),
	)
	if _, err := c.Run(context.Background(), proto.ServiceKindDocker, proto.ServiceID("112233445566"), proto.ServiceActionStop); err == nil {
		t.Fatal("expected empty resolved name to refuse the action")
	}
}
