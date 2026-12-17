//go:build !windows

package agy

import (
	"os"
	"syscall"
)

// FileStamp is the size/mtime/identity of a token file at one read.
type FileStamp struct {
	exists bool
	size   int64
	mtime  int64
	dev    uint64
	ino    uint64
}

// StatFileStamp records the token file's stamp. A missing path yields the zero
// stamp with exists=false.
func StatFileStamp(path string) FileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return FileStamp{}
	}
	stamp := FileStamp{
		exists: true,
		size:   info.Size(),
		mtime:  info.ModTime().UnixNano(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		stamp.dev = uint64(st.Dev)
		stamp.ino = st.Ino
	}
	return stamp
}
