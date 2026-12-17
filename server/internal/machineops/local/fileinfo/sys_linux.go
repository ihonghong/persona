//go:build linux

package fileinfo

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Sys reads the owner and status change time from stat, and the creation time from statx where the
// file system keeps it (ext4, btrfs, xfs with a 4.11+ kernel; never on tmpfs or older kernels).
func Sys(info os.FileInfo, path string) Owner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Owner{}
	}
	o := Owner{uid: int(st.Uid), gid: int(st.Gid), ok: true, changeTime: ChangeTime(info)}
	var sx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &sx); err == nil && sx.Mask&unix.STATX_BTIME != 0 {
		o.birth, o.birthKnown = time.Unix(sx.Btime.Sec, int64(sx.Btime.Nsec)), true
	}
	return o
}

// ChangeTime is the ctime from stat.
func ChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Unix())
	}
	return time.Time{}
}
