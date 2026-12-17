package traex

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// WriterContested reports whether another pane's inferred fresh writer claims
// one of ids on a different pane, or the current pane claims one it does not
// own. A single writer id cannot be contested by a fresh inference.
func WriterContested(pane string, ids []string, fresh map[string]string) bool {
	if len(ids) < 2 {
		return false
	} // fresh inference cannot displace a dedicated single-thread writer
	for other, id := range fresh {
		owns := slices.Contains(ids, id)
		if (other != pane && owns) || (other == pane && !owns) {
			return true
		}
	}
	return false
}

// PaneTitles returns the title spellings that can resolve a pane to one thread.
// The whole title can itself contain " | "; the suffix may be the directory
// that this terminal reports. Both spellings must resolve to at most one
// thread, including when a title on screen is truncated.
func PaneTitles(p host.Agent) []string {
	title := p.RawTitle
	if title == "" {
		title = p.Title
	}
	if title == "" {
		return nil
	}
	if r := []rune(title); len(r) > 2 && r[0] >= 0x2800 && r[0] <= 0x28ff && r[1] == ' ' {
		title = string(r[2:])
	}
	titles := []string{title}
	if i := strings.LastIndex(title, " | "); i > 0 {
		dir := title[i+3:]
		for _, cwd := range []string{p.ForegroundCwd, p.Cwd} {
			if cwd != "" && (dir == cwd || dir == filepath.Base(cwd)) {
				return append(titles, title[:i])
			}
		}
	}
	return titles
}

// PaneDirectoryMatches reports whether a title's " | <dir>" suffix matches one
// of the pane's foreground/current directories or the supplied cwd.
func PaneDirectoryMatches(p host.Agent, cwd string) bool {
	title := p.RawTitle
	if title == "" {
		title = p.Title
	}
	if i := strings.LastIndex(title, " | "); i > 0 {
		dir := title[i+3:]
		for _, candidate := range []string{p.ForegroundCwd, p.Cwd, cwd} {
			if candidate != "" && (dir == candidate || dir == filepath.Base(candidate)) {
				return true
			}
		}
	}
	return false
}

// LogStart returns the process start time used to distinguish a recycled PID.
// On Linux procfs rounds btime down to seconds and the process start to ticks,
// so only times beyond the upper bound distinguish a recycled PID.
func LogStart(pid int) (time.Time, bool) {
	if runtime.GOOS == "windows" {
		return procinfo.WindowsStartMarkTime(procinfo.StartMark(pid))
	}
	t, ok := procinfo.StartTime(pid)
	if ok && runtime.GOOS == "linux" {
		t = t.Add(time.Second + time.Second/procinfo.UserHZ)
	}
	return t, ok
}

// PaneTitleSQL renders every title spelling of a pane as a hex-encoded SQLite
// TEXT literal.
func PaneTitleSQL(p host.Agent) []string {
	var out []string
	for _, title := range PaneTitles(p) {
		out = append(out, fmt.Sprintf("CAST(X'%x' AS TEXT)", title))
	}
	return out
}
