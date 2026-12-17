//go:build windows

package agy

import "os"

// FileStamp is the size/mtime of a token file at one read.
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
	return FileStamp{
		exists: true,
		size:   info.Size(),
		mtime:  info.ModTime().UnixNano(),
	}
}
