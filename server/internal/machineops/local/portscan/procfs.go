package portscan

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ProcfsListeners returns the TCP listeners of pids (Linux): the sockets in /proc/net/tcp{,6} in
// state LISTEN, matched by inode to the pids' file descriptors.
func ProcfsListeners(root string, pids []int) []Listener {
	socks := map[uint64]Listener{}
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err == nil {
			for ino, l := range ParseProcNet(string(b)) {
				socks[ino] = l
			}
		}
	}
	if len(socks) == 0 {
		return nil
	}
	var ls []Listener
	for _, pid := range pids {
		dir := filepath.Join(root, strconv.Itoa(pid), "fd")
		fds, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(dir, fd.Name()))
			if err != nil || !strings.HasPrefix(target, "socket:[") {
				continue
			}
			ino, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]"), 10, 64)
			if err != nil {
				continue
			}
			if l, ok := socks[ino]; ok {
				l.pid = pid
				ls = append(ls, l)
			}
		}
	}
	slices.SortFunc(ls, func(a, b Listener) int { return a.port - b.port })
	return ls
}

// ParseProcNet maps socket inode to the listener parsed from /proc/net/tcp{,6}.
func ParseProcNet(data string) map[uint64]Listener {
	out := map[uint64]Listener{}
	ParseProcNetListen(data, func(ino uint64, port int, addr string) {
		out[ino] = Listener{port: port, addr: addr}
	})
	return out
}
