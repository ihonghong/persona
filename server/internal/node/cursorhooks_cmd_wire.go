package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func CursorHooksCommand(args []string, out interface{ Write([]byte) (int, error) }) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := identity.DataDir(home)
	_, bin, err := selfProgram(home, dir)
	if err != nil {
		return err
	}
	bin = nodeProgramForDir(context.Background(), nodeclient.SocketPath(), home, dir, bin)
	n := &Node{home: home, dir: dir, bin: bin}
	path := n.cursorHooksFile()
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	const usage = "usage: personad node cursor-hooks [status|install|uninstall]"
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 {
		return errors.New(usage)
	}
	switch sub {
	case "status":
		st, err := cursor.HooksState(path, cursor.HooksWanted(bin, dir, home))
		if err != nil {
			return err
		}
		if st == "missing" && n.cursorHooksOptedOut() {
			st = "off"
		}
		say("cursor-hooks: %s (%s)", st, path)
	case "install":
		_ = os.Remove(filepath.Join(dir, cursorHooksOffFile))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if _, err := cursor.EditHooks(path, cursor.HooksWanted(bin, dir, home)); err != nil {
			return err
		}
		say("cursor-hooks: installed in %s", path)
	case "uninstall":
		if err := os.WriteFile(filepath.Join(dir, cursorHooksOffFile), nil, 0o600); err != nil {
			return err
		}
		changed, err := cursor.EditHooks(path, nil)
		if err != nil {
			return err
		}
		say("cursor-hooks: %s (%s)", map[bool]string{true: "removed", false: "not installed"}[changed], path)
	default:
		return errors.New(usage)
	}
	return nil
}
