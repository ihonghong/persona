//go:build !windows

package peer

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

// AuthRequired: on macOS and Linux Claude Code's inbox takes a line without the auth line (the socket's directory
// is the user's own, 0700); the token is still sent when its key file is there, as Claude Code's own sender does.
const AuthRequired = false

// PathUsable reports whether socket is a unix socket path this platform dials:
// absolute and ending in .sock (never a Windows named pipe).
func PathUsable(socket string) bool {
	return filepath.IsAbs(socket) && filepath.Ext(socket) == ".sock" && !PipeRe.MatchString(socket)
}

// InboxExists waits for the socket created by a newly opened desktop session without connecting to it.
func InboxExists(socket string) bool {
	st, err := os.Stat(socket)
	return err == nil && st.Mode()&os.ModeSocket != 0
}

// dialPeer connects to the inbox's unix socket.
func dialPeer(ctx context.Context, socket string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", socket)
}

// finish ends the sending side (the inbox reads the end of the line at once) and waits, at most wait, for the
// inbox to close its end, which it does once it read the line. A socket closed before that is the line's last chance
// gone: the transcript says whether it counted.
func finish(c net.Conn, wait time.Duration) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 4<<10))
	return nil
}
