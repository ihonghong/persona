//go:build windows

package cursor

type cursorACPSessionLock struct{}

func acquireCursorACPSessionLock(_ string) (*cursorACPSessionLock, error) {
	return &cursorACPSessionLock{}, nil
}

func (l *cursorACPSessionLock) Release() {}

func defaultCursorACPExternalOpen(_ string, _ int) (int, bool) {
	return 0, false
}

func defaultCursorACPExternalOpenBatch(_ []string) map[string]int { return nil }
