package portscan

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const lsofOut = `p4242
cnode
f23
n[::1]:5173
p4300
cPython
f3
n*:8000
p4401
cnext-server (v15.2.0)
f20
n*:3000
f21
n[::]:3000
`

func TestParseLsof(t *testing.T) {
	got := ParseLsof(lsofOut)
	want := []Listener{
		{pid: 4242, port: 5173, addr: "::1", cmd: "node"},
		{pid: 4300, port: 8000, addr: "*", cmd: "Python"},
		{pid: 4401, port: 3000, addr: "*", cmd: "next-server (v15.2.0)"},
		{pid: 4401, port: 3000, addr: "::", cmd: "next-server (v15.2.0)"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseLsof:\n got %+v\nwant %+v", got, want)
	}
}

func TestParsePs(t *testing.T) {
	procs := ParsePs(`    1     0 ??       /sbin/launchd
  900     1 ttys003  -zsh
  950   900 ttys003  /Users/me/.local/bin/claude
  960   950 ttys003  /opt/homebrew/bin/node
  970     1 ttys003  /usr/bin/python3
  980     1 ??       /usr/libexec/some daemon
`)
	if p := procs[960]; p.ppid != 950 || p.tty != "ttys003" || p.cmd != "node" {
		t.Fatalf("960 = %+v", p)
	}
	if procs[1].tty != "" || procs[980].cmd != "some daemon" {
		t.Fatalf("launchd %+v, daemon %+v", procs[1], procs[980])
	}
}

func TestParseProcStatBytes(t *testing.T) {
	for _, tc := range []struct {
		line string
		want Proc
		ok   bool
	}{
		{"4242 (node) S 4200 4242 4100 34817 4242 4194304\n", Proc{ppid: 4200, tty: "34817", cmd: "node"}, true},
		{"7 (my server) R 1 7 7 0 -1\n", Proc{ppid: 1, cmd: "my server"}, true},
		{"8 (a) S 1 (b) S 2 8 8 34818 -1", Proc{ppid: 2, tty: "34818", cmd: "a) S 1 (b"}, true},
		{"9 ((sd-pam)) S 1 9 9 0 -1", Proc{ppid: 1, cmd: "(sd-pam)"}, true},
		{"10 () Z 3 10 10 0", Proc{ppid: 3, cmd: ""}, true},
		{"11 (tab\tname)\tS\t5\t11 11  \t34816\n", Proc{ppid: 5, tty: "34816", cmd: "tab\tname"}, true},
		{"12 (x)S 6 12 12 00", Proc{ppid: 6, tty: "00", cmd: "x"}, true},
		{"13 (x) S +6 13 13 0 -1 extra fields 1 2 3 4 5 6 7 8 9", Proc{ppid: 6, cmd: "x"}, true},
		{"14 (x) S 6 14 14", Proc{}, false},
		{"15 (x) S 6 15 15 \n", Proc{}, false},
		{"16 (x) S notapid 16 16 0", Proc{}, false},
		{"17 (unterminated S 1 17 17 0", Proc{}, false},
		{"18 x) S 1 18 18 0", Proc{}, false},
		{"19 )x( S 1 19 19 0", Proc{}, false},
		{"", Proc{}, false},
	} {
		ppid, tty, cmd, ok := ParseProcStat([]byte(tc.line))
		got := Proc{ppid: ppid, tty: tty, cmd: cmd}
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseProcStat(%q) = %+v %v, want %+v %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseProcNet(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1 0000000000000000 100 0 0 10 0
   1: 00000000:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 222 1 0000000000000000 100 0 0 10 0
   2: 0100007F:1435 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 333 1 0000000000000000 20 4 30 10 -1
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 444 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 555 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:22B8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 666 1 0000000000000000 100 0 0 10 0
`
	got := ParseProcNet(tcp)
	if len(got) != 2 || got[111] != (Listener{port: 5173, addr: "127.0.0.1"}) || got[222] != (Listener{port: 8000, addr: "0.0.0.0"}) {
		t.Fatalf("tcp = %+v", got)
	}
	got6 := ParseProcNet(tcp6)
	if got6[444] != (Listener{port: 3000, addr: "::1"}) || got6[555] != (Listener{port: 3000, addr: "::"}) ||
		got6[666] != (Listener{port: 8888, addr: "127.0.0.1"}) {
		t.Fatalf("tcp6 = %+v", got6)
	}
}

func TestProcfsListenersFake(t *testing.T) {
	root := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("net/tcp", "header\n   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1 0 100 0 0 10 0\n")
	write("net/tcp6", "header\n")
	if err := os.MkdirAll(filepath.Join(root, "42", "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[111]", filepath.Join(root, "42", "fd", "20")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	_ = os.Symlink("socket:[999]", filepath.Join(root, "42", "fd", "21"))
	_ = os.Symlink("/dev/null", filepath.Join(root, "42", "fd", "0"))
	got := ProcfsListeners(root, []int{42, 43})
	if len(got) != 1 || got[0] != (Listener{pid: 42, port: 5173, addr: "127.0.0.1"}) {
		t.Fatalf("ProcfsListeners = %+v", got)
	}
}

func TestOwned(t *testing.T) {
	procs := map[int]Proc{
		1:   {ppid: 0},
		900: {ppid: 1, tty: "ttys003"},
		950: {ppid: 900, tty: "ttys003"},
		955: {ppid: 950},
		960: {ppid: 955},
		961: {ppid: 960},
		970: {ppid: 1, tty: "ttys003"},
		980: {ppid: 1, tty: "ttys004"},
		990: {ppid: 1},
	}
	got := Owned([]int{950}, procs)
	for _, pid := range []int{950, 955, 960, 961, 970, 900} {
		if !got[pid] {
			t.Errorf("%d should be the agent's", pid)
		}
	}
	for _, pid := range []int{1, 980, 990} {
		if got[pid] {
			t.Errorf("%d is not the agent's", pid)
		}
	}
}
