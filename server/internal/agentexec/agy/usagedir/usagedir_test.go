package usagedir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sourceFixture lays out a ~/.gemini as agy 1.5.31 leaves it, with conversations a quota read must not see.
func sourceFixture(t *testing.T, expiry time.Time) string {
	t.Helper()
	gemini := filepath.Join(t.TempDir(), ".gemini")
	data := filepath.Join(gemini, "antigravity-cli")
	token := fmt.Sprintf(`{"token":{"access_token":"a","refresh_token":"r","expiry":%q},"id_token_email":"me@example.com"}`,
		expiry.UTC().Format(time.RFC3339Nano))
	for name, body := range map[string]string{
		legacyToken:                                  token,
		"settings.json":                              `{"trustedWorkspaces":[]}`,
		"installation_id":                            "install",
		"jetski_state.pbtxt":                         "state",
		"conversation_summaries.db":                  "summaries",
		filepath.Join("conversations", "c.db"):       "conversation",
		filepath.Join("brain", "c", "task.md"):       "brain",
		filepath.Join("..", "config", "config.json"): `{"gateway":{"enabled":false}}`,
	} {
		writeFixture(t, filepath.Join(data, name), body)
	}
	return gemini
}

func skipWithoutSymlinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("file links need a privilege on Windows; the fallback is tested through the seam")
	}
}

func assertLink(t *testing.T, at, target string) {
	t.Helper()
	st, err := os.Lstat(at)
	if err != nil || st.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("%s is not a link: %v, %v", at, st, err)
	}
	if got, err := os.Readlink(at); err != nil || got != target {
		t.Fatalf("%s links to %q (%v), want %q", at, got, err, target)
	}
}

func assertMissing(t *testing.T, at string) {
	t.Helper()
	if _, err := os.Lstat(at); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s should not exist: %v", at, err)
	}
}

func TestPrepareLinksTheSignInAndNoConversation(t *testing.T) {
	skipWithoutSymlinks(t)
	source := sourceFixture(t, time.Now().Add(time.Hour))
	src := filepath.Join(source, "antigravity-cli")
	// agy 1.5.31's unified sign-in: the token and its session flag beside the legacy one.
	writeFixture(t, filepath.Join(src, unifiedToken), `{"token":{}}`)
	writeFixture(t, filepath.Join(src, unifiedSession), "")
	root := filepath.Join(t.TempDir(), Folder)

	dir := Prepare(root, source)
	if dir == "" || filepath.Dir(dir) != root || dir != Path(root, source) {
		t.Fatalf("usage-only dir = %q under %q", dir, root)
	}
	if again := Prepare(root, source); again != dir {
		t.Fatalf("a second read got %q, want the same %q", again, dir)
	}
	for _, d := range []string{root, dir, filepath.Join(dir, "antigravity-cli")} {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %v, %v", d, st, err)
		}
	}
	assertLink(t, filepath.Join(dir, "config"), filepath.Join(source, "config"))
	for _, name := range Names {
		assertLink(t, filepath.Join(dir, "antigravity-cli", name), filepath.Join(src, name))
	}
	for _, name := range []string{"conversations", "brain", "conversation_summaries.db"} {
		assertMissing(t, filepath.Join(dir, "antigravity-cli", name))
	}
	if got, err := os.ReadFile(filepath.Join(dir, SourceFile)); err != nil || string(got) != source {
		t.Fatalf("source record = %q, %v", got, err)
	}
	// Another data directory gets a directory of its own.
	if other := Prepare(root, sourceFixture(t, time.Now().Add(time.Hour))); other == "" || other == dir {
		t.Fatalf("second source got %q", other)
	}
	if Prepare(root, filepath.Join(t.TempDir(), ".gemini")) != "" {
		t.Fatal("a source without antigravity-cli got a usage-only directory")
	}
	if Prepare("relative", source) != "" || Prepare(root, "relative") != "" {
		t.Fatal("a relative path got a usage-only directory")
	}
}

func TestPrepareRelinksWhatAgyReplaced(t *testing.T) {
	skipWithoutSymlinks(t)
	source := sourceFixture(t, time.Now().Add(time.Hour))
	src := filepath.Join(source, "antigravity-cli")
	root := filepath.Join(t.TempDir(), Folder)
	dir := Prepare(root, source)
	token := filepath.Join(dir, "antigravity-cli", legacyToken)
	before, err := os.ReadFile(filepath.Join(src, legacyToken))
	if err != nil {
		t.Fatal(err)
	}

	// agy 1.5.31 renews a token by writing a new file over the link (rename), not through it.
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, token, `{"token":{"access_token":"renewed"}}`)
	// A link that leads elsewhere and a directory agy made where the config link was.
	settings := filepath.Join(dir, "antigravity-cli", "settings.json")
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), settings); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(config, "hooks.json"), "{}")

	if Prepare(root, source) != dir {
		t.Fatal("relinking failed")
	}
	assertLink(t, token, filepath.Join(src, legacyToken))
	assertLink(t, settings, filepath.Join(src, "settings.json"))
	assertLink(t, config, filepath.Join(source, "config"))
	if after, err := os.ReadFile(filepath.Join(src, legacyToken)); err != nil || string(after) != string(before) {
		t.Fatalf("the source token changed: %q, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(source, "config", "config.json")); err != nil {
		t.Fatalf("relinking touched the source config: %v", err)
	}
}

func TestPrepareDropsWhatTheSourceLost(t *testing.T) {
	skipWithoutSymlinks(t)
	source := sourceFixture(t, time.Now().Add(time.Hour))
	src := filepath.Join(source, "antigravity-cli")
	writeFixture(t, filepath.Join(src, unifiedToken), `{"token":{}}`)
	writeFixture(t, filepath.Join(src, unifiedSession), "")
	root := filepath.Join(t.TempDir(), Folder)
	dir := Prepare(root, source)
	data := filepath.Join(dir, "antigravity-cli")

	// Signed out of the unified track in the source; agy had left a file of its own where the legacy token link was.
	for _, name := range []string{unifiedToken, unifiedSession, legacyToken} {
		if err := os.Remove(filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(data, legacyToken)); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(data, legacyToken), `{"token":{"access_token":"renewed"}}`)
	if err := os.RemoveAll(filepath.Join(source, "config")); err != nil {
		t.Fatal(err)
	}
	// agy's own directories in the usage-only directory stay.
	writeFixture(t, filepath.Join(data, "log", "cli.log"), "log")

	if Prepare(root, source) != dir {
		t.Fatal("prepare failed")
	}
	for _, name := range []string{unifiedToken, unifiedSession, legacyToken} {
		assertMissing(t, filepath.Join(data, name))
	}
	assertMissing(t, filepath.Join(dir, "config"))
	assertLink(t, filepath.Join(data, "settings.json"), filepath.Join(src, "settings.json"))
	if _, err := os.Stat(filepath.Join(data, "log", "cli.log")); err != nil {
		t.Fatalf("agy's own log went: %v", err)
	}
}

func TestPrepareWindowsNeverCopiesATokenFile(t *testing.T) {
	oldGOOS, oldLink := goos, symlink
	t.Cleanup(func() { goos, symlink = oldGOOS, oldLink })
	goos = "windows"
	symlink = func(string, string) error { return errors.New("A required privilege is not held by the client.") }

	source := sourceFixture(t, time.Now().Add(time.Hour))
	src := filepath.Join(source, "antigravity-cli")
	root := filepath.Join(t.TempDir(), Folder)
	if dir := Prepare(root, source); dir != "" {
		t.Fatalf("a folder whose config can't be linked was used: %q", dir)
	}
	if err := os.RemoveAll(filepath.Join(source, "config")); err != nil {
		t.Fatal(err)
	}
	if dir := Prepare(root, source); dir != "" {
		t.Fatalf("a token file that can't be linked was used: %q", dir)
	}
	for _, name := range Tokens {
		assertMissing(t, filepath.Join(Path(root, source), "antigravity-cli", name))
	}

	// A sign-in in Credential Manager has no token file: the other files are copied where they can't be linked.
	if err := os.Remove(filepath.Join(src, legacyToken)); err != nil {
		t.Fatal(err)
	}
	dir := Prepare(root, source)
	if dir == "" {
		t.Fatal("a keyring sign-in got no usage-only directory")
	}
	if got, err := os.ReadFile(filepath.Join(dir, "antigravity-cli", "installation_id")); err != nil || string(got) != "install" {
		t.Fatalf("installation_id copy = %q, %v", got, err)
	}
	for _, name := range Tokens {
		assertMissing(t, filepath.Join(dir, "antigravity-cli", name))
	}
}

func TestTokenDue(t *testing.T) {
	now := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	data := filepath.Join(t.TempDir(), "antigravity-cli")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if TokenDue(data, now) {
		t.Fatal("a keyring sign-in (no token file) is due")
	}
	for _, c := range []struct {
		body string
		due  bool
	}{
		{`{"token":{"expiry":"2026-12-16T06:00:00.5Z"}}`, false},
		{`{"token":{"expiry":"2026-12-16T05:14:00Z"}}`, true},
		{`{"token":{"expiry":"2026-12-16T04:00:00Z"}}`, true},
		{`{"token":{"expiry":"0001-01-01T00:00:00Z"}}`, false},
		{`{"token":{}}`, true},
		{`{"refresh_token":"r"}`, true},
		{`not json`, true},
	} {
		writeFixture(t, filepath.Join(data, legacyToken), c.body)
		if got := TokenDue(data, now); got != c.due {
			t.Errorf("%s: due = %v, want %v", c.body, got, c.due)
		}
	}
	// With the unified session flag, agy 1.5.31 reads the unified token, not the legacy one.
	writeFixture(t, filepath.Join(data, legacyToken), `{"token":{"expiry":"2026-12-16T06:00:00Z"}}`)
	writeFixture(t, filepath.Join(data, unifiedSession), "")
	writeFixture(t, filepath.Join(data, unifiedToken), `{"token":{"expiry":"2026-12-16T05:05:00Z"}}`)
	if !TokenDue(data, now) {
		t.Fatal("the unified token's end was not read")
	}
}

func TestGeminiOfProc(t *testing.T) {
	home := filepath.Join(t.TempDir(), "work")
	env := func(kv ...string) []byte { return []byte(strings.Join(kv, "\x00")) }
	for _, c := range []struct {
		name      string
		args, env []byte
		want      string
	}{
		{"HOME", nil, env("PATH=/bin", "HOME="+home), filepath.Join(home, ".gemini")},
		{"no HOME", nil, env("PATH=/bin"), ""},
		{"relative HOME", nil, env("HOME=work"), ""},
		{"config dir variable", nil, env("HOME="+home, "ANTIGRAVITY_CLI_CONFIG_DIR=/elsewhere"), ""},
		{"gemini_dir flag", env("agy", "--gemini_dir", "/elsewhere", "acp"), env("HOME=" + home), ""},
		{"app-data-dir flag", env("agy", "acp", "--app-data-dir=x"), env("HOME=" + home), ""},
		{"ps -E listing", nil, []byte("agy acp --log-file /tmp/x/native.log PATH=/bin HOME=" + home), filepath.Join(home, ".gemini")},
		{"no environment", nil, nil, ""},
	} {
		if got := GeminiOfProc(c.args, c.env); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSweepRemovesDirectoriesWhoseSourceIsGone(t *testing.T) {
	skipWithoutSymlinks(t)
	locks.Lock()
	locks.swept = time.Time{}
	locks.Unlock()
	root := filepath.Join(t.TempDir(), Folder)
	kept := sourceFixture(t, time.Now().Add(time.Hour))
	gone := sourceFixture(t, time.Now().Add(time.Hour))
	keptDir, goneDir := Prepare(root, kept), Prepare(root, gone)
	if err := os.RemoveAll(filepath.Join(gone, "antigravity-cli")); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(root, "not-ours")
	writeFixture(t, filepath.Join(stray, "file"), "x")

	now := time.Now()
	Sweep(root, now)
	assertMissing(t, goneDir)
	if _, err := os.Stat(filepath.Join(kept, "antigravity-cli", legacyToken)); err != nil {
		t.Fatalf("the kept source's token went: %v", err)
	}
	assertLink(t, filepath.Join(keptDir, "antigravity-cli", legacyToken),
		filepath.Join(kept, "antigravity-cli", legacyToken))
	if _, err := os.Stat(stray); err != nil {
		t.Fatalf("a directory without a source record went: %v", err)
	}

	// At most once an hour.
	if err := os.RemoveAll(filepath.Join(kept, "antigravity-cli")); err != nil {
		t.Fatal(err)
	}
	Sweep(root, now.Add(time.Minute))
	if _, err := os.Stat(keptDir); err != nil {
		t.Fatalf("swept again within the hour: %v", err)
	}
	Sweep(root, now.Add(SweepEvery))
	assertMissing(t, keptDir)
}

func TestPrepareKeepsTheNewestLogs(t *testing.T) {
	skipWithoutSymlinks(t)
	source := sourceFixture(t, time.Now().Add(time.Hour))
	root := filepath.Join(t.TempDir(), Folder)
	dir := Path(root, source)
	logs := filepath.Join(dir, "antigravity-cli", "log")
	var names []string
	for i := range KeepLogs + 5 {
		name := fmt.Sprintf("cli-20261216_%06d.log", i)
		names = append(names, name)
		writeFixture(t, filepath.Join(logs, name), "log")
	}
	writeFixture(t, filepath.Join(logs, "notes.txt"), "kept")
	if Prepare(root, source) != dir {
		t.Fatal("prepare failed")
	}
	entries, err := os.ReadDir(logs)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := append(append([]string{}, names[5:]...), "notes.txt")
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("logs = %v, want %v", got, want)
	}
}

func TestReadRunsOnTheUsageOnlyDirectoryAndFallsBack(t *testing.T) {
	skipWithoutSymlinks(t)
	now := time.Now()
	source := sourceFixture(t, now.Add(time.Hour))
	root := filepath.Join(t.TempDir(), Folder)
	own := Path(root, source)
	token := filepath.Join(own, "antigravity-cli", legacyToken)
	var calls []string
	reader := func(outcomes ...string) func(string) (bool, bool) {
		calls = nil
		return func(gemini string) (bool, bool) {
			calls = append(calls, gemini)
			if gemini != "" { // agy renews by replacing the link
				_ = os.Remove(token)
				writeFixture(t, token, "renewed")
			}
			got := outcomes[0]
			outcomes = outcomes[1:]
			return got == "answered", got == "out of time"
		}
	}
	for _, c := range []struct {
		name       string
		root, src  string
		outcomes   []string
		want       []string
		wantFellBk bool
	}{
		{"answered on the usage-only directory", root, source, []string{"answered"}, []string{own}, false},
		{"failed there, answered on the source", root, source, []string{"failed", "answered"}, []string{own, ""}, true},
		{"failed on both", root, source, []string{"failed", "failed"}, []string{own, ""}, false},
		{"out of time is not read again", root, source, []string{"out of time"}, []string{own}, false},
		{"no root", "", source, []string{"answered"}, []string{""}, false},
		{"no known source", root, "", []string{"answered"}, []string{""}, false},
	} {
		if got := Read(c.root, c.src, now, reader(c.outcomes...)); got != c.wantFellBk || strings.Join(calls, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%s: fellBack %v, calls %q", c.name, got, calls)
		}
		if c.root != "" && c.src != "" {
			assertLink(t, token, filepath.Join(source, "antigravity-cli", legacyToken))
		}
	}
	due := sourceFixture(t, now.Add(5*time.Minute))
	if Read(root, due, now, reader("answered")); strings.Join(calls, "|") != "" {
		t.Fatalf("a token due for renewal was read on %q", calls)
	}
	assertMissing(t, Path(root, due))
}

func TestMemory(t *testing.T) {
	var m Memory
	now := time.Now()
	if m.Gemini("a") != "" || !m.UsageOnly("a", now) {
		t.Fatal("the zero Memory is not empty")
	}
	m.Learn("a", "/home/a/.gemini")
	m.SourceOnly("a", now.Add(time.Hour))
	if m.Gemini("a") != "/home/a/.gemini" || m.Gemini("b") != "" || m.UsageOnly("a", now) || !m.UsageOnly("a", now.Add(time.Hour)) {
		t.Fatal("Memory did not keep what it learned")
	}
	m.Learn("a", "")
	if m.Gemini("a") != "" {
		t.Fatal("an empty Learn kept the ~/.gemini")
	}
	m.Learn("a", "/x")
	m.Reset()
	if m.Gemini("a") != "" || !m.UsageOnly("a", now) {
		t.Fatal("Reset kept state")
	}
}

func TestGeminiBelow(t *testing.T) {
	env := map[int]string{2: "HOME=/home/work", 3: "HOME=/home/work", 4: "HOME=/home/other", 5: "HOME=/home/work"}
	args := map[int]string{5: "agy\x00--gemini_dir\x00/x"}
	read := func(m map[int]string) func(int) []byte { return func(p int) []byte { return []byte(m[p]) } }
	parents := map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1, 6: 1}
	names := map[int]string{1: "sh", 2: "agy", 3: "agy", 4: "agy", 5: "agy", 6: "sleep"}
	for _, c := range []struct {
		pid  int
		want string
	}{
		{2, "/home/work/.gemini"}, // agy and its own agy child agree
		{1, ""},                   // agy processes on two HOMEs, and one naming its directory by flag
		{4, "/home/other/.gemini"},
		{5, ""},
		{6, ""}, // no agy
	} {
		if got := GeminiBelow(c.pid, parents, names, read(args), read(env), 64); got != c.want {
			t.Errorf("below %d = %q, want %q", c.pid, got, c.want)
		}
	}
	if got := GeminiBelow(2, parents, names, read(args), read(env), 0); got != "" {
		t.Errorf("max 0 walked %q", got)
	}
}
