//go:build !darwin && !linux && !windows

package fileinfo

import (
	"os"
	"time"
)

// Sys returns nothing beyond FileInfo on other systems.
func Sys(os.FileInfo, string) Owner { return Owner{} }

// ChangeTime is unavailable on other systems.
func ChangeTime(os.FileInfo) time.Time { return time.Time{} }
