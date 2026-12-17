package herdr

import (
	"net"
	"path/filepath"

	"github.com/tailscale/go-winio"
)

func listenHCTest(path string) (net.Listener, string, error) {
	sock := `\\.\pipe\persona-hc-test-` + filepath.Base(filepath.Dir(path))
	ln, err := winio.ListenPipe(sock, nil)
	return ln, sock, err
}
