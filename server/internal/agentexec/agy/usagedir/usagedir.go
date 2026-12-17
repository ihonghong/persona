// Package agyusagedir keeps the usage-only ~/.gemini directories Antigravity quota reads run on (#33342): one per
// source ~/.gemini, holding links to its sign-in, settings and installation files and none of its conversations.
//
//persona:layer library
package usagedir

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// A quota read (`agy usage --json`) starts agy's whole backend, and on the data directory of an account's
// conversations that backend goes through every one of them on each start, although the quota needs none. Measured
// with agy 1.5.31 and 1,800 conversations (1.1 GB): about 1.0 s user and 0.7-1.0 s system CPU a read; on a directory
// holding only the sign-in, about 0.4 s and 0.1 s, the same quota and the same wall time.
//
// So the read runs on a usage-only ~/.gemini kept for each source ~/.gemini under the node's data directory
// (Folder/<hash>) and handed to agy as its top-level --gemini_dir: `config` and Names of the source's antigravity-cli
// are links to the source, so agy has the same sign-in (the token file where no keyring is), settings, installation
// and gateway, and no conversation. Placing the links again before and after every read relinks a link agy replaced
// with a file of its own and drops one whose source is gone. A token file is never copied: where a link can't be
// made (Windows without the privilege) there is no such directory and the read runs on the source as before.
//
// agy renews an access token by writing a new file over the link, not through it (agy 1.5.31): a renewal on the
// usage-only directory would leave the source's token as it was. A read whose token ends within RenewMargin, or
// whose token file can't be read, therefore runs on the source, where the renewed token belongs (TokenDue).

const (
	// Folder is the node data directory's folder of usage-only directories. It is one of identity.DataSecretDirs:
	// the links lead to sign-ins, and agy may leave a renewed token there between reads.
	Folder = "agy-usage"
	// RenewMargin: a token that ends sooner is read on the source, where agy renews it.
	RenewMargin = 15 * time.Minute
	// SweepEvery bounds how often the folder is swept of directories whose source is gone.
	SweepEvery = time.Hour
	// SourceFile records, in each usage-only directory, the source it stands for (a path, no secret).
	SourceFile = "source"
	// KeepLogs is how many of agy's own logs a usage-only directory keeps. agy writes one (about 20 KB) at every start
	// and never removes one: at a read every five minutes, a directory would grow by about 6 MB a day.
	KeepLogs = 12
)

// agy's file names in antigravity-cli (node/modelrun_agy_account.go has the same): the legacy token, agy 1.5.30's
// unified token and the flag that makes agy read it.
const (
	legacyToken    = "antigravity-oauth-token"
	unifiedToken   = "antigravity-oauth-token-unified"
	unifiedSession = "antigravity-oauth-token-unified-session"
)

// Names are the files of the source's antigravity-cli a quota read needs: the sign-in files, the settings (a
// proxy), the installation and agy's own state file.
var Names = []string{legacyToken, unifiedToken, unifiedSession, "settings.json", "installation_id", "jetski_state.pbtxt"}

// Tokens are never copied in place of a link.
var Tokens = []string{legacyToken, unifiedToken}

// dirFlags are agy's flags that choose a data directory: an agy process started with one of them does not use the
// HOME of its environment.
var dirFlags = []string{"--gemini_dir", "--gemini-dir", "--app_data_dir", "--app-data-dir", "--cli_dir_name"}

var (
	configDirRe = lazyre.New(`(?:^|[\x00\s])ANTIGRAVITY_CLI_CONFIG_DIR=([^\x00\s]+)`)
	homeRe      = lazyre.New(`(?:^|[\x00\s])HOME=([^\x00\s]+)`)
)

// Seams for tests.
var (
	goos    = runtime.GOOS
	symlink = os.Symlink
)

var locks struct {
	sync.Mutex
	dirs  map[string]*sync.Mutex
	swept time.Time
}

// Lock is the lock of one usage-only directory: links are never placed under a running read, and two reads never
// share one backend's files.
func Lock(dir string) *sync.Mutex {
	locks.Lock()
	defer locks.Unlock()
	if locks.dirs == nil {
		locks.dirs = map[string]*sync.Mutex{}
	}
	mu := locks.dirs[dir]
	if mu == nil {
		mu = &sync.Mutex{}
		locks.dirs[dir] = mu
	}
	return mu
}

// Path is the usage-only directory for source (an absolute, clean ~/.gemini) under root.
func Path(root, source string) string {
	sum := sha256.Sum256([]byte(source))
	return filepath.Join(root, hex.EncodeToString(sum[:])[:16])
}

// Prepare places the usage-only directory for source under root and returns it, or "" when it can't be made as it
// must be (the caller then reads on source). The caller holds Lock(Path(root, source)).
func Prepare(root, source string) string {
	if root == "" || source == "" || !filepath.IsAbs(root) || !filepath.IsAbs(source) {
		return ""
	}
	source = filepath.Clean(source)
	if st, err := os.Stat(filepath.Join(source, "antigravity-cli")); err != nil || !st.IsDir() {
		return ""
	}
	dir := Path(root, source)
	data := filepath.Join(dir, "antigravity-cli")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return ""
	}
	for _, d := range []string{root, dir, data} {
		if st, err := os.Lstat(d); err != nil || !st.IsDir() || os.Chmod(d, 0o700) != nil {
			return ""
		}
	}
	if err := writeSource(dir, source); err != nil {
		return ""
	}
	if placeLink(filepath.Join(source, "config"), filepath.Join(dir, "config"), false) != nil {
		return ""
	}
	for _, name := range Names {
		if placeLink(filepath.Join(source, "antigravity-cli", name), filepath.Join(data, name), !slices.Contains(Tokens, name)) != nil {
			return ""
		}
	}
	pruneLogs(filepath.Join(data, "log"))
	return dir
}

// pruneLogs keeps the KeepLogs newest of agy's logs in dir (their names, cli-<date>_<time>.log, sort by time).
func pruneLogs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var logs []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".log") {
			logs = append(logs, e.Name())
		}
	}
	slices.Sort(logs)
	for _, name := range logs[:max(0, len(logs)-KeepLogs)] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func writeSource(dir, source string) error {
	at := filepath.Join(dir, SourceFile)
	if old, err := os.ReadFile(at); err == nil && string(old) == source {
		return nil
	}
	return os.WriteFile(at, []byte(source), 0o600)
}

// placeLink has a link at at to target, whatever agy left there; at goes with target. copyOK lets a file that can't
// be linked be copied on Windows instead; a token file never is.
func placeLink(target, at string, copyOK bool) error {
	st, err := os.Stat(target)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// A file agy wrote in the link's place goes too: a sign-in signed out of in the source isn't kept here.
		if have, err := os.Lstat(at); err == nil && (have.Mode()&fs.ModeSymlink != 0 || !have.IsDir()) {
			return os.Remove(at)
		}
		return nil
	}
	if have, err := os.Lstat(at); err == nil {
		if have.Mode()&fs.ModeSymlink != 0 {
			if dest, err := os.Readlink(at); err == nil && dest == target {
				return nil
			}
			if err := os.Remove(at); err != nil {
				return err
			}
		} else if err := os.RemoveAll(at); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := symlink(target, at); err != nil {
		if !copyOK || st.IsDir() || goos != "windows" {
			return err
		}
		return copyFile(target, at)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if err := out.Close(); copyErr == nil {
		copyErr = err
	}
	return copyErr
}

// TokenDue says whether data's active token file (the unified one while its session flag is there, as agy 1.5.31
// reads it) ends within RenewMargin of now, or can't be read as agy writes it. No token file (a keyring sign-in) is
// not due: agy renews it in the keyring, not in data.
func TokenDue(data string, now time.Time) bool {
	token := filepath.Join(data, legacyToken)
	if _, err := os.Stat(filepath.Join(data, unifiedSession)); err == nil {
		token = filepath.Join(data, unifiedToken)
	}
	f, err := os.Open(token)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return true
	}
	var stored struct {
		Token *struct {
			Expiry string `json:"expiry"`
		} `json:"token"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.Token == nil {
		return true
	}
	ends, err := time.Parse(time.RFC3339Nano, stored.Token.Expiry)
	if err != nil {
		return true
	}
	if ends.Year() <= 1 { // Go's zero time: the token does not end
		return false
	}
	return ends.Sub(now) < RenewMargin
}

// Sweep removes, at most once per SweepEvery, the usage-only directories under root whose source is gone (a deleted
// profile, a wrapper's home moved). os.RemoveAll takes links away without following them.
func Sweep(root string, now time.Time) {
	if root == "" {
		return
	}
	locks.Lock()
	if !locks.swept.IsZero() && now.Sub(locks.swept) < SweepEvery {
		locks.Unlock()
		return
	}
	locks.swept = now
	locks.Unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		source, err := os.ReadFile(filepath.Join(dir, SourceFile))
		if err != nil || !filepath.IsAbs(string(source)) || Path(root, string(source)) != dir {
			continue
		}
		if _, err := os.Stat(filepath.Join(string(source), "antigravity-cli")); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		mu := Lock(dir)
		if mu.TryLock() {
			_ = os.RemoveAll(dir)
			mu.Unlock()
		}
	}
}

// GeminiOfProc is the ~/.gemini an agy process with this command line and environment listing (NUL- or
// space-separated, as /proc or `ps -E` give them) uses: HOME's .gemini, the one agy 1.5.31 reads. "" when it can't be
// told from HOME alone: a flag names the data directory, or ANTIGRAVITY_CLI_CONFIG_DIR is set (older agy builds read
// it; 1.5.31 does not), or there is no absolute HOME.
func GeminiOfProc(args, env []byte) string {
	for _, text := range [][]byte{args, env} {
		for _, flag := range dirFlags {
			if bytes.Contains(text, []byte(flag)) {
				return ""
			}
		}
	}
	if len(env) == 0 || configDirRe.Match(env) {
		return ""
	}
	m := homeRe.FindSubmatch(env)
	if m == nil || !filepath.IsAbs(string(m[1])) {
		return ""
	}
	return filepath.Join(filepath.Clean(string(m[1])), ".gemini")
}

// Read runs read on the usage-only directory for source under root (read's gemini is that directory), or on the
// source itself (gemini "") when root or source is "", when the source's token is due for renewal, or when the
// directory can't be made. read reports whether it got a quota, and whether it ran out of time or was cancelled. A
// usage-only read with no quota that did not run out of time is read again on the source. fellBack reports that the
// usage-only read failed while the source read answered: the caller then reads on the source alone for a while.
// The links are placed again right after the usage-only read, since agy renews a token by replacing its link.
func Read(root, source string, now time.Time, read func(gemini string) (answered, outOfTime bool)) (fellBack bool) {
	if root == "" || source == "" || TokenDue(filepath.Join(source, "antigravity-cli"), now) {
		read("")
		return false
	}
	mu := Lock(Path(root, filepath.Clean(source)))
	mu.Lock()
	own := Prepare(root, source)
	if own == "" {
		mu.Unlock()
		read("")
		return false
	}
	answered, outOfTime := read(own)
	Prepare(root, source)
	mu.Unlock()
	if answered || outOfTime {
		return false
	}
	answered, _ = read("")
	return answered
}

// Memory is what the quota reads remember per launcher between rounds: the ~/.gemini its agy was seen with, and until
// when it is read on its source alone. The zero Memory is empty and ready.
type Memory struct {
	mu       sync.Mutex
	geminis  map[string]string
	offUntil map[string]time.Time
}

// Learn records the ~/.gemini key's agy was seen with; "" forgets it.
func (m *Memory) Learn(key, gemini string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if gemini == "" {
		delete(m.geminis, key)
		return
	}
	if m.geminis == nil {
		m.geminis = map[string]string{}
	}
	m.geminis[key] = gemini
}

// Gemini is the ~/.gemini key's agy was last seen with, "" when unknown.
func (m *Memory) Gemini(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.geminis[key]
}

// SourceOnly records that key is read on its source alone until until.
func (m *Memory) SourceOnly(key string, until time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offUntil == nil {
		m.offUntil = map[string]time.Time{}
	}
	m.offUntil[key] = until
}

// UsageOnly says whether key may be read on a usage-only directory at now.
func (m *Memory) UsageOnly(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !now.Before(m.offUntil[key])
}

// Reset forgets everything.
func (m *Memory) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.geminis, m.offUntil = nil, nil
}

// GeminiBelow is the ~/.gemini the processes named agy at or below pid use (GeminiOfProc), walking at most max
// processes of the table parents/names. "" when there is none, when they disagree or when one can't be told.
func GeminiBelow(pid int, parents map[int]int, names map[int]string, args, env func(int) []byte, max int) string {
	children := map[int][]int{}
	for p, parent := range parents {
		if parent > 0 && parent != p {
			children[parent] = append(children[parent], p)
		}
	}
	seen := map[int]bool{}
	gemini := ""
	for queue := []int{pid}; len(queue) > 0 && len(seen) < max; queue = queue[1:] {
		p := queue[0]
		if seen[p] || p <= 0 {
			continue
		}
		seen[p] = true
		queue = append(queue, children[p]...)
		if name := strings.ToLower(filepath.Base(strings.TrimSpace(names[p]))); name != "agy" && name != "agy.exe" {
			continue
		}
		g := GeminiOfProc(args(p), env(p))
		if g == "" || gemini != "" && g != gemini {
			return ""
		}
		gemini = g
	}
	return gemini
}
