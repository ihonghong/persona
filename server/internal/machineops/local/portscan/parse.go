package portscan

import (
	"bytes"
	"net"
	"path/filepath"
	"strconv"
	"strings"
)

// ParseProcStat parses one Linux /proc/<pid>/stat line:
// "pid (comm) state ppid pgrp session tty_nr …".
// comm may contain spaces and parentheses, so it ends at the last ')'.
func ParseProcStat(b []byte) (ppid int, tty, cmd string, ok bool) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return 0, "", "", false
	}
	var from, to [5]int
	i := end + 1
	for k := range from {
		for i < len(b) && isStatSpace(b[i]) {
			i++
		}
		from[k] = i
		for i < len(b) && !isStatSpace(b[i]) {
			i++
		}
		if i == from[k] {
			return 0, "", "", false
		}
		to[k] = i
	}
	ppid, err := strconv.Atoi(string(b[from[1]:to[1]]))
	if err != nil {
		return 0, "", "", false
	}
	s := string(b[open+1 : to[4]])
	tty = s[from[4]-open-1:]
	if tty == "0" {
		tty = ""
	}
	return ppid, tty, s[:end-open-1], true
}

func isStatSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\v' || c == '\f'
}

// ParseProcNetListen parses Linux /proc/net/tcp or tcp6 contents and invokes visit for each
// LISTEN (state 0A) socket inode with its port and IP address.
func ParseProcNetListen(data string, visit func(ino uint64, port int, addr string)) {
	for i, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 || f[3] != "0A" {
			continue
		}
		host, port, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		p, err := strconv.ParseUint(port, 16, 16)
		if err != nil {
			continue
		}
		ino, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil || ino == 0 {
			continue
		}
		addr, ok := ProcNetAddr(host)
		if !ok {
			continue
		}
		visit(ino, int(p), addr)
	}
}

// ProcNetAddr decodes a hex IPv4 or IPv6 address from /proc/net/tcp{,6}.
func ProcNetAddr(h string) (string, bool) {
	if len(h) != 8 && len(h) != 32 {
		return "", false
	}
	ip := make(net.IP, len(h)/2)
	for w := 0; w < len(h)/8; w++ {
		v, err := strconv.ParseUint(h[w*8:w*8+8], 16, 32)
		if err != nil {
			return "", false
		}
		ip[w*4], ip[w*4+1], ip[w*4+2], ip[w*4+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
	}
	return ip.String(), true
}

// ParsePs parses `ps -Ao pid=,ppid=,tty=,comm=` output.
func ParsePs(out string) map[int]Proc {
	procs := map[int]Proc{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		tty := f[2]
		if tty == "??" || tty == "?" || tty == "-" {
			tty = ""
		}
		cmd := ""
		if len(f) > 3 {
			cmd = filepath.Base(strings.Join(f[3:], " "))
		}
		procs[pid] = Proc{ppid: ppid, tty: tty, cmd: cmd}
	}
	return procs
}

// ParseLsof parses `lsof -Fpcn` output: "p<pid>", "c<command>", "n<addr>:<port>".
func ParseLsof(out string) []Listener {
	var ls []Listener
	pid, cmd := 0, ""
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		v := line[1:]
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(v)
			cmd = ""
		case 'c':
			cmd = v
		case 'n':
			i := strings.LastIndexByte(v, ':')
			if i < 0 {
				continue
			}
			port, err := strconv.Atoi(v[i+1:])
			if err != nil || port <= 0 {
				continue
			}
			ls = append(ls, Listener{pid: pid, port: port, addr: strings.Trim(v[:i], "[]"), cmd: cmd})
		}
	}
	return ls
}
