//go:build darwin

package fileinfo

import (
	"os"
	"syscall"
	"time"
)

// Sys reads the owner, status change time and the creation time macOS keeps for every file.
func Sys(info os.FileInfo, _ string) Owner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Owner{}
	}
	return Owner{uid: int(st.Uid), gid: int(st.Gid), ok: true,
		changeTime: ChangeTime(info), birth: time.Unix(st.Birthtimespec.Unix()), birthKnown: true}
}

// ChangeTime is the ctime from stat.
func ChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctimespec.Unix())
	}
	return time.Time{}
}
