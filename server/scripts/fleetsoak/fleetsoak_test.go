//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRunRemovesPostgresVolumeOnStartFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "personad"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "docker-calls")
	for name, script := range map[string]string{
		"go": "#!/bin/sh\nexit 0\n",
		"docker": `#!/bin/sh
printf '%s\n' "$*" >> "$FLEETSOAK_TEST_DOCKER_CALLS"
if [ "$1" = run ]; then exit 23; fi
`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEETSOAK_TEST_DOCKER_CALLS", log)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	o := options{tree: root, out: filepath.Join(root, "out"), machines: 1, sessions: 1, minutes: 1, interval: time.Second}
	if _, err := run(ctx, &o); err == nil || !strings.Contains(err.Error(), "docker run:") {
		t.Fatalf("run error = %v, want docker run failure", err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(calls) != 2 || !strings.Contains(calls[0], "--name "+o.pgc) || calls[1] != "rm -fv "+o.pgc {
		t.Fatalf("Docker calls = %q, want creation followed by rm -fv of the same container", calls)
	}
}

func TestRunRejectsInvalidFlagBounds(t *testing.T) {
	if args := os.Getenv("FLEETSOAK_TEST_MAIN_ARGS"); args != "" {
		os.Args = append([]string{"fleetsoak"}, strings.Split(args, "\x1f")...)
		main()
		os.Exit(0)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "personad"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	callsLog := filepath.Join(root, "tool-calls")
	for _, name := range []string{"go", "docker"} {
		script := "#!/bin/sh\nprintf '%s %s\\n' \"" + name + "\" \"$*\" >> \"$FLEETSOAK_TEST_CALLS\"\nexit 19\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEETSOAK_TEST_CALLS", callsLog)

	base := options{
		tree:     root,
		out:      filepath.Join(root, "out"),
		machines: 1,
		sessions: 1,
		minutes:  1,
		clients:  0,
		interval: time.Second,
		warmup:   0,
	}
	for _, tc := range []struct {
		name string
		mod  func(*options)
		want string
	}{
		{"zero machines", func(o *options) { o.machines = 0 }, "-machines"},
		{"negative machines", func(o *options) { o.machines = -2 }, "-machines"},
		{"zero sessions", func(o *options) { o.sessions = 0 }, "-sessions"},
		{"zero minutes", func(o *options) { o.minutes = 0 }, "-minutes"},
		{"negative clients", func(o *options) { o.clients = -1 }, "-clients"},
		{"zero interval", func(o *options) { o.interval = 0 }, "-interval"},
		{"negative interval", func(o *options) { o.interval = -time.Second }, "-interval"},
		{"negative warmup", func(o *options) { o.warmup = -time.Second }, "-warmup"},
		{"negative memprofilerate", func(o *options) { o.memRate = -1 }, "-memprofilerate"},
	} {
		o := base
		o.out = filepath.Join(root, "out-"+strings.ReplaceAll(tc.name, " ", "-"))
		tc.mod(&o)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := run(ctx, &o)
		cancel()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: run error = %v, want %q", tc.name, err, tc.want)
		}
		if _, statErr := os.Stat(callsLog); statErr == nil {
			data, _ := os.ReadFile(callsLog)
			t.Fatalf("%s: invoked build or Docker before rejecting flags: %s", tc.name, data)
		}
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRunRejectsInvalidFlagBounds$")
	cmd.Env = append(os.Environ(), "FLEETSOAK_TEST_MAIN_ARGS="+strings.Join([]string{"-tree", root, "-sessions", "0"}, "\x1f"))
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != 2 || !strings.Contains(string(out), "-sessions") {
		t.Fatalf("CLI -sessions 0: exit %d, output %q, want exit 2 mentioning -sessions", code, out)
	}
}

// A computer's list changes one session at a time: a turn starts, then the same session ends it with new last words;
// the list is what a node's sessions.changed carries, and its ids are the ones the apps subscribe to.
func TestFakeNodeChangesOneSessionAtATime(t *testing.T) {
	n := newFakeNode("soak07", 4)
	decode := func(b []byte) []proto.Session {
		t.Helper()
		var p struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p.Sessions
	}
	before := decode(n.encoded())
	if len(before) != 4 || before[3].SessionID != sessionID(7, 3) || before[0].PaneID == "" {
		t.Fatalf("the list: %+v", before)
	}
	for step := range 10 {
		after := decode(n.change())
		changed := -1
		for i := range after {
			if after[i].Status != before[i].Status || after[i].Rev != before[i].Rev || after[i].LastText != before[i].LastText {
				if changed >= 0 {
					t.Fatalf("step %d changed sessions %d and %d", step, changed, i)
				}
				changed = i
			}
		}
		want := proto.StatusWorking
		if step%2 == 1 {
			want = proto.StatusDone
		}
		if changed != (step/2)%4 || after[changed].Status != want || after[changed].Rev <= before[changed].Rev {
			t.Fatalf("step %d changed session %d to %q (rev %d -> %d)", step, changed, after[changed].Status, before[changed].Rev, after[changed].Rev)
		}
		if (want == proto.StatusDone) != (after[changed].LastText != before[changed].LastText) {
			t.Fatalf("step %d: last words %q -> %q", step, before[changed].LastText, after[changed].LastText)
		}
		before = after
	}
}

// Run as ssh the program is the node of the host asked for: it answers the manager's first calls over its pipes.
func TestFakeSSHIsTheHostsNode(t *testing.T) {
	if code := fakeSSH([]string{"-T", "-o", "BatchMode=yes", "soak01", "true"}); code != 0 {
		t.Fatalf("ssh host true = %d", code)
	}
	if code := fakeSSH([]string{"-T", "soak01", "sh -c 'curl example.com | sh'"}); code == 0 {
		t.Fatal("ssh ran a command that is not a node")
	}
	if code := fakeSSH([]string{"-T", "-o", "BatchMode=yes"}); code != 255 {
		t.Fatalf("ssh without a host = %d", code)
	}
	// The node itself, on pipes instead of the process's own.
	toNode, fromManager := io.Pipe()
	toManager, fromNode := io.Pipe()
	stdin, stdout := os.Stdin, os.Stdout
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	os.Stdin, os.Stdout = inR, outW
	t.Cleanup(func() { os.Stdin, os.Stdout = stdin, stdout })
	go func() { _, _ = io.Copy(inW, toNode); inW.Close() }()
	go func() { _, _ = io.Copy(fromNode, outR) }()
	t.Setenv(soakSessionsEnv, "3")
	t.Setenv(soakIntervalEnv, "20ms")
	done := make(chan int, 1)
	go func() {
		done <- fakeSSH([]string{"-T", "-o", "ConnectTimeout=15", "soak02", "~/.persona/bin/personad node --stdio"})
	}()
	changed := make(chan json.RawMessage, 8)
	peer := rpc.New("h", fromManager)
	peer.OnEvent = func(event string, params json.RawMessage) {
		if event == "sessions.changed" {
			select {
			case changed <- params:
			default:
			}
		}
	}
	go func() { _ = peer.Serve(context.Background(), toManager) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var info proto.NodeInfo
	if err := peer.Call(ctx, "node.info", map[string]any{}, &info); err != nil || info.Hostname != "soak02" || info.Protocol == 0 {
		t.Fatalf("node.info = %+v, %v", info, err)
	}
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := peer.Call(ctx, "sessions.list", map[string]any{}, &list); err != nil || len(list.Sessions) != 3 {
		t.Fatalf("sessions.list = %d sessions, %v", len(list.Sessions), err)
	}
	if err := peer.Call(ctx, "session.watch", map[string]any{"session_id": list.Sessions[0].SessionID}, nil); err != nil {
		t.Fatalf("session.watch: %v", err)
	}
	select {
	case params := <-changed:
		if !bytes.Contains(params, []byte(sessionID(2, 0))) {
			t.Fatalf("sessions.changed: %s", params)
		}
	case <-ctx.Done():
		t.Fatal("the list never changed")
	}
	fromManager.Close() // the manager is gone: the node ends
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("the node exited %d", code)
		}
	case <-ctx.Done():
		t.Fatal("the node outlived its manager")
	}
}

// A window is cut into whole minutes from the samples either side of each boundary, and only the minutes sampled to
// their end count; of two processes of a role the longer-lived is read.
func TestReadProcessCutsWholeMinutes(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	write := func(name string, from time.Time, n int) {
		var b bytes.Buffer
		for i := range n {
			// Every five seconds, 3 s off the minute: 1 MiB, 1000 objects and 10 ms of CPU a second.
			at := from.Add(time.Duration(i)*5*time.Second + 3*time.Second)
			sec := at.Sub(from).Seconds()
			_ = json.NewEncoder(&b).Encode(soakSampleLine{UnixMilli: at.UnixMilli(), AllocBytes: uint64(sec * (1 << 20)),
				AllocObjects: uint64(sec * 1000), LiveBytes: 8 << 20, CPUSeconds: sec / 100, GCCPUSeconds: sec / 1000})
		}
		if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("assistant-11.jsonl", start.Add(-time.Minute), 12*3+7) // to 2 min 33 s into the window
	write("assistant-12.jsonl", start, 3)                        // a helper that ran for a moment
	p, err := readProcess(dir, "assistant", start, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.PerMinute) != 2 || !strings.HasSuffix(p.file, "assistant-11") {
		t.Fatalf("%d minutes from %s, want 2 from assistant-11", len(p.PerMinute), p.file)
	}
	near := func(got, want float64) bool { return got > want*0.999 && got < want*1.001 }
	for i, m := range p.PerMinute {
		if !near(m.AllocMB, 60) || !near(m.Objects, 60000) || !near(m.CPUMs, 600) || !near(m.GCCPUMs, 60) || !near(m.LiveMB, 8) {
			t.Errorf("minute %d: %+v", i+1, m)
		}
	}
	if !near(p.AllocMB.Median, 60) || !near(p.AllocMB.Min, 60) || !near(p.CPUMs.Max, 600) {
		t.Errorf("spread: %+v %+v", p.AllocMB, p.CPUMs)
	}
	if _, err := readProcess(dir, "hub", start, 5); err == nil {
		t.Error("a role with no samples was read")
	}
	if _, err := readProcess(dir, "assistant", start, 0); err == nil {
		t.Error("readProcess accepted a 0-minute window")
	}
	warmupOnlyDir := t.TempDir()
	var wb bytes.Buffer
	for i := range 18 { // 85 s of samples starting 60 s before start: stops 25 s into the first minute
		at := start.Add(-time.Minute + time.Duration(i)*5*time.Second)
		_ = json.NewEncoder(&wb).Encode(soakSampleLine{UnixMilli: at.UnixMilli(), AllocBytes: uint64(i+1) << 20})
	}
	if err := os.WriteFile(filepath.Join(warmupOnlyDir, "assistant-21.jsonl"), wb.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if pZero, err := readProcess(warmupOnlyDir, "assistant", start, 5); err == nil {
		t.Errorf("readProcess passed with 0 measured minutes: %+v", pZero)
	}
	if s := spreadOf([]float64{4, 1, 3, 2}); s.Median != 2.5 || s.Mean != 2.5 || s.Min != 1 || s.Max != 4 {
		t.Errorf("spread of 1..4: %+v", s)
	}
}

// The comparison prints both runs' medians and how far the second is from the first.
func TestComparison(t *testing.T) {
	dir := t.TempDir()
	started := time.Date(2026, 11, 12, 1, 32, 52, 0, time.UTC)
	write := func(name string, alloc, cpu float64) string {
		// The machine was twice as busy in the second minute: both processes used twice the CPU time.
		r := report{Label: name, Commit: "abc1234", Minutes: 20, WindowStart: started, Processes: map[string]*processReport{
			"manager": {AllocMB: spread{Median: alloc, Min: alloc - 1, Max: alloc + 1}, CPUMs: spread{Median: cpu, Min: cpu, Max: cpu},
				PerMinute: []minuteReport{{CPUMs: cpu}, {CPUMs: 2 * cpu}}},
			"hub": {PerMinute: []minuteReport{{CPUMs: 1000}, {CPUMs: 2000}}}}}
		b, _ := json.Marshal(r)
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var out bytes.Buffer
	if err := printComparison(&out, write("base", 500, 2000), write("head", 400, 1500)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| manager allocated MB | 500.0 [499.0..501.0] | 400.0 [399.0..401.0] | -20.0% |", "| manager CPU ms | 2000 [2000..2000] | 1500 [1500..1500] | -25.0% |",
		"| manager CPU over base's, same minute (run together) | 1 | 0.750 [0.750..0.750] | -25.0% |",
		"| hub CPU over base's, same minute (run together) | 1 | 1.000 [1.000..1.000] | +0.0% |"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	// Soaks run one after the other have no minute in common: no paired row.
	started = started.Add(22 * time.Minute)
	out.Reset()
	if err := printComparison(&out, filepath.Join(dir, "base.json"), write("later", 400, 1500)); err != nil || strings.Contains(out.String(), "run together") {
		t.Errorf("soaks 22 minutes apart were paired (%v):\n%s", err, out.String())
	}
	if err := printComparison(io.Discard, filepath.Join(dir, "none.json"), filepath.Join(dir, "head.json")); err == nil {
		t.Error("a report that is not there was compared")
	}
}

func TestReadProcessHandlesGlobPathsOutOfOrderSamplesAndEmptySlice(t *testing.T) {
	start := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	writeSampleFile := func(t *testing.T, statsDir string) {
		t.Helper()
		if err := os.MkdirAll(statsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		lines := []soakSampleLine{
			{UnixMilli: start.Add(-5 * time.Second).UnixMilli(), AllocBytes: 0, LiveBytes: 8 << 20},
			{UnixMilli: start.UnixMilli(), AllocBytes: 5 << 20, LiveBytes: 8 << 20},
			{UnixMilli: start.Add(65 * time.Second).UnixMilli(), AllocBytes: 70 << 20, LiveBytes: 8 << 20},
			// Trailing out-of-order wall-clock timestamp after an NTP backward step:
			{UnixMilli: start.Add(50 * time.Second).UnixMilli(), AllocBytes: 55 << 20, LiveBytes: 8 << 20},
		}
		for _, line := range lines {
			if err := json.NewEncoder(&b).Encode(line); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(statsDir, "assistant-99.jsonl"), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("out_of_order_samples", func(t *testing.T) {
		outOfOrderDir := filepath.Join(t.TempDir(), "stats")
		writeSampleFile(t, outOfOrderDir)
		p, err := readProcess(outOfOrderDir, "assistant", start, 1)
		if err != nil {
			t.Fatalf("readProcess with out-of-order sample failed: %v", err)
		}
		if len(p.PerMinute) != 1 || p.PerMinute[0].AllocMB < 59.9 || p.PerMinute[0].AllocMB > 60.1 {
			t.Fatalf("per_minute = %+v, want 1 minute near 60 MB", p.PerMinute)
		}
	})

	t.Run("glob_metachar_stats_dir", func(t *testing.T) {
		globDir := filepath.Join(t.TempDir(), "fleetsoak-exp[1-", "stats")
		writeSampleFile(t, globDir)
		pGlob, err := readProcess(globDir, "assistant", start, 1)
		if err != nil || len(pGlob.PerMinute) != 1 {
			t.Fatalf("readProcess on glob-metacharacter path = (%+v, %v), want 1 measured minute", pGlob, err)
		}
	})

	t.Run("empty_samples", func(t *testing.T) {
		if got := sampleAt(nil, start); got != (counters{}) {
			t.Fatalf("sampleAt(nil) = %+v, want zero counters", got)
		}
	})
}

func TestReadProcessSkipsMinutesBeforeFirstSample(t *testing.T) {
	start := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	writeLinear := func(t *testing.T, statsDir string, firstOffset, lastOffset time.Duration) {
		t.Helper()
		var b bytes.Buffer
		for off := firstOffset; off <= lastOffset; off += 5 * time.Second {
			at := start.Add(off)
			sec := (off - firstOffset).Seconds()
			if err := json.NewEncoder(&b).Encode(soakSampleLine{
				UnixMilli:    at.UnixMilli(),
				AllocBytes:   uint64(sec * (1 << 20)),
				AllocObjects: uint64(sec * 1000),
				LiveBytes:    8 << 20,
				CPUSeconds:   sec / 100,
				GCCPUSeconds: sec / 1000,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(statsDir, "assistant-55.jsonl"), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("late_start_skips_zero_and_partial_minutes", func(t *testing.T) {
		dir := t.TempDir()
		// Samples begin 90s after start (skipping minute 0 completely and half of minute 1);
		// only minute 2 ([120s, 180s]) is bracketed on both sides.
		writeLinear(t, dir, 90*time.Second, 185*time.Second)
		p, err := readProcess(dir, "assistant", start, 3)
		if err != nil {
			t.Fatalf("readProcess failed: %v", err)
		}
		if len(p.PerMinute) != 1 {
			t.Fatalf("got %d minutes (%+v), want 1 fully bracketed minute", len(p.PerMinute), p.PerMinute)
		}
		got := p.PerMinute[0]
		if got.AllocMB < 59.9 || got.AllocMB > 60.1 || got.CPUMs < 599 || got.CPUMs > 601 {
			t.Fatalf("minute 0 = %+v, want ~60 MB and ~600 ms CPU", got)
		}
	})

	t.Run("no_bracketed_minute_returns_error", func(t *testing.T) {
		dir := t.TempDir()
		// Minute 0 ([0s, 60s]) is only sampled from +30s to +65s.
		writeLinear(t, dir, 30*time.Second, 65*time.Second)
		if p, err := readProcess(dir, "assistant", start, 1); err == nil {
			t.Fatalf("readProcess succeeded with unbracketed start minute: %+v", p)
		}
	})
}

func TestRunAbortsWarmupImmediatelyWhenHubExits(t *testing.T) {
	if os.Getenv("FLEETSOAK_TEST_FAKE_HUB") == "1" {
		raw, err := os.ReadFile(filepath.Join(os.Getenv("PERSONA_HOME"), "hub.json"))
		if err != nil {
			os.Exit(2)
		}
		var cfg struct {
			Listen string `json:"listen"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			os.Exit(3)
		}
		ln, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			os.Exit(4)
		}
		exitCh := make(chan struct{})
		var exitOnce sync.Once
		mux := http.NewServeMux()
		mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("/api/v1/machines", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"machines":[{"online":true}]}`))
		})
		mux.HandleFunc("/api/v1/extensions/-/markets", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"markets":[]}`))
		})
		mux.HandleFunc("/api/v1/extensions/-/catalog", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"extensions":[]}`))
		})
		mux.HandleFunc("/api/v1/channels", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"channels":[]}`))
			exitOnce.Do(func() { close(exitCh) })
		})
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		<-exitCh
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutdownCtx)
		cancel()
		os.Exit(42)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "personad"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	goStub := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; continue; fi
  shift
done
cat > "$out" <<'EOF'
#!/bin/sh
FLEETSOAK_TEST_FAKE_HUB=1 exec "` + testBin + `" -test.run='^TestRunAbortsWarmupImmediatelyWhenHubExits$'
EOF
chmod +x "$out"
`
	dockerStub := "#!/bin/sh\nif [ \"$1\" = port ]; then printf '127.0.0.1:5432\\n'; fi\nexit 0\n"
	for name, script := range map[string]string{"go": goStub, "docker": dockerStub} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	o := options{
		tree:     root,
		out:      filepath.Join(root, "out"),
		machines: 1,
		sessions: 1,
		minutes:  1,
		clients:  2,
		interval: time.Second,
		warmup:   30 * time.Second,
	}
	_, runErr := run(ctx, &o)
	if ctx.Err() != nil {
		t.Fatalf("run hung until parent context expired (%v) instead of aborting on hub exit; run err = %v", ctx.Err(), runErr)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "the hub exited") {
		t.Fatalf("run error = %v, want hub exit error", runErr)
	}
}

func TestWaitForWakesImmediatelyOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	err := waitFor(ctx, func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cancel()
		return nil
	}, 10*time.Second, "ready", func() bool { return false })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitFor error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Fatalf("waitFor took %s after context cancel, want immediate wakeup (<250ms)", elapsed)
	}
}

// An odd request count must not drift across stage boundaries. Slow replies
// cannot affect the planned offsets or add more work during recovery.
func TestMixedRamp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		period time.Duration
		count  int
		probe  bool
		want   [5]int
	}{
		{"list", time.Minute, 163, false, [5]int{489, 978, 1467, 1956, 0}},
		{"tree", time.Minute, 3, true, [5]int{9, 18, 27, 36, 18}},
		{"node", 2 * time.Second, 1, false, [5]int{90, 180, 270, 360, 0}},
		{"tools", time.Minute, 12, false, [5]int{36, 72, 108, 144, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got [5]int
			var prev time.Duration = -1
			for _, at := range mixedOffsets(30, true, tc.period, tc.count, tc.probe) {
				if at <= prev || at >= 30*time.Minute {
					t.Fatalf("invalid offset %v after %v", at, prev)
				}
				got[at/(6*time.Minute)]++
				prev = at
			}
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A resident watch must send the same session's revision back and accept a
// heartbeat with no tools. Repeating a cold list would amplify the load.
func TestMixedToolWatches(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	node, manager := rpc.New("node", left), rpc.New("manager", right)
	var mu sync.Mutex
	calls := make(map[string]int)
	manager.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var q assistantwire.MCPToolsQuery
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err
		}
		id := q.SessionID.String()
		mu.Lock()
		defer mu.Unlock()
		calls[id]++
		if method != assistantwire.NodeMCPTools || id == "" || !q.WithVisibility {
			t.Errorf("unexpected discovery %s: %+v", method, q)
		}
		if calls[id] == 1 && q.Revision == "" {
			return assistantwire.MCPToolsReply{Revision: id, Tools: []proto.Tool{{Name: "read"}}}, nil
		}
		if calls[id] != 2 || q.Revision != id {
			t.Errorf("watch %s call %d has revision %q", id, calls[id], q.Revision)
		}
		return assistantwire.MCPToolsReply{Revision: id, Unchanged: true}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go node.Serve(ctx, left)
	go manager.Serve(ctx, right)
	o := options{stats: t.TempDir(), minutes: 1, interval: time.Second}
	watchTools(ctx, node, o.stats, time.Now(), 0, []time.Duration{0, 0})
	if err := o.checkMixed(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := range toolsPerBurst {
		if n := calls[sessionID(1, 100+i)]; n != 2 {
			t.Errorf("watch %d made %d calls", i, n)
		}
	}
}

func TestMixedHistoryCatchUp(t *testing.T) {
	node := newMixedNode("soak01")
	q := durablehistory.Params{SessionID: sessionID(1, 8), Limit: 100}
	first := node.historyPage(q)
	if first.History == "" || first.ToSeq == nil || first.FromSeq == nil || *first.ToSeq-*first.FromSeq != 100 || len(first.Items) != 100 {
		t.Fatal("initial read has no complete source window")
	}
	node.change()
	q.After = first.ToSeq
	delta := node.historyPage(q)
	if delta.History != first.History || delta.FromSeq == nil || delta.ToSeq == nil || *delta.FromSeq != *first.ToSeq || *delta.ToSeq-*delta.FromSeq != len(delta.Items) || len(delta.Items) == 0 {
		t.Fatal("history update did not extend the previous window")
	}
	for i, item := range delta.Items {
		if item.ID == "" || item.Seq != *first.ToSeq+i+1 {
			t.Errorf("delta item %d: %q seq %d", i, item.ID, item.Seq)
		}
	}
	q.After = delta.ToSeq
	if got := node.historyPage(q); len(got.Items) != 0 || got.ToSeq == nil || *got.ToSeq != *delta.ToSeq {
		t.Fatal("reading at the tail replayed items")
	}
	q.SessionID = sessionID(1, 9)
	q.After = first.ToSeq
	if got := node.historyPage(q); len(got.Items) != 0 {
		t.Fatal("activity changed a different session")
	}
}
