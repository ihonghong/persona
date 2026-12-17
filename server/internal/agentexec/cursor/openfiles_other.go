//go:build !linux && !darwin

package cursor

import "context"

func agyOpenFiles(context.Context, int) ([]string, bool) { return nil, true }
