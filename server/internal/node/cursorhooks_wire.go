package node

import (
	"os"
	"os/exec"
	"path/filepath"
)

func (n *Node) cursorHooksFile() string { return filepath.Join(cursorRoot(n.home), "hooks.json") }

func (n *Node) cursorInstalled() bool {
	if st, err := os.Stat(cursorRoot(n.home)); err == nil && st.IsDir() {
		return true
	}
	_, err := exec.LookPath("cursor-agent")
	return err == nil
}

func (n *Node) cursorHooksOptedOut() bool {
	_, err := os.Stat(filepath.Join(n.dir, cursorHooksOffFile))
	return err == nil
}

func (n *Node) hasCursorLauncher() bool {
	n.managed.mu.Lock()
	defer n.managed.mu.Unlock()
	for _, l := range n.managed.byID {
		if l.AgentType() == cursorAgent {
			return true
		}
	}
	return false
}

func (n *Node) cursorEnabled() bool {
	return n.cursor.on.Load() || n.hasCursorLauncher()
}

func (n *Node) ensureCursorHooks() {
	if !n.cursorEnabled() || !n.cursorInstalled() {
		return
	}
	n.ensureCursorHooksForLaunch()
}

func (n *Node) ensureCursorHooksAsync() {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" || !n.cursorEnabled() || !n.cursorInstalled() || n.cursorHooksOptedOut() {
		return
	}
	n.cursor.hooksWait.Add(1)
	go func() {
		defer n.cursor.hooksWait.Done()
		n.ensureCursorHooks()
	}()
}

func (n *Node) ensureCursorHooksForLaunch() {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" || n.cursorHooksOptedOut() {
		return
	}
	n.cursor.hooksMu.Lock()
	defer n.cursor.hooksMu.Unlock()
	if n.cursorHooksOptedOut() {
		return
	}
	path := n.cursorHooksFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	switch changed, err := editCursorHooks(path, cursorHooksWanted(n.bin, n.dir, n.home)); {
	case err != nil:
		n.logf("cursor hooks (%s): %v", path, err)
	case changed:
		n.logf("cursor hooks installed in %s", path)
	}
}
