package procinfo

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// UserHZ is USER_HZ, the unit of /proc/<pid>/stat's start time: 100 on every Linux Persona runs on.
const UserHZ = 100

// StartTime is when pid started, from the system's own record of it (StartMark): seconds on macOS, clock ticks since
// boot on Linux. ok is false where the system does not tell (Windows: WindowsStartMarkTime).
func StartTime(pid int) (time.Time, bool) {
	mark := StartMark(pid)
	switch {
	case strings.HasPrefix(mark, "darwin:"):
		sec, usec, _ := strings.Cut(strings.TrimPrefix(mark, "darwin:"), ".")
		s, err1 := strconv.ParseInt(sec, 10, 64)
		u, err2 := strconv.ParseInt(usec, 10, 64)
		if err1 != nil || err2 != nil {
			return time.Time{}, false
		}
		return time.Unix(s, u*1000), true
	case strings.HasPrefix(mark, "linux:"):
		ticks, err := strconv.ParseInt(strings.TrimPrefix(mark, "linux:"), 10, 64)
		boot, ok := bootTime()
		if err != nil || !ok {
			return time.Time{}, false
		}
		return linuxStartTime(boot, ticks)
	}
	return time.Time{}, false
}

// linuxStartTime computes a Linux process start time from system boot time and /proc/<pid>/stat starttime clock ticks
// without overflowing time.Duration on hosts with uptime above ~1,067.5 days.
func linuxStartTime(boot time.Time, ticks int64) (time.Time, bool) {
	if ticks < 0 {
		return time.Time{}, false
	}
	sec := ticks / UserHZ
	rem := ticks % UserHZ
	return time.Unix(boot.Unix()+sec, int64(boot.Nanosecond())+rem*(int64(time.Second)/UserHZ)).In(boot.Location()), true
}

// bootTime is when the system booted (/proc/stat's btime).
func bootTime() (time.Time, bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			if s, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				return time.Unix(s, 0), true
			}
		}
	}
	return time.Time{}, false
}
