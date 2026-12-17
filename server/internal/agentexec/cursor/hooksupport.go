package cursor

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/osproc"
)

func shellQuote(s string) string { return osproc.ShellQuote(s) }

func sameGroups(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		var x, y bytes.Buffer
		if json.Compact(&x, a[i]) != nil || json.Compact(&y, b[i]) != nil || !bytes.Equal(x.Bytes(), y.Bytes()) {
			return false
		}
	}
	return true
}

var StableHookBinIn func(bin, dir, home string) string

func stableAgyHookBinIn(bin, dir, home string) string {
	if StableHookBinIn != nil {
		return StableHookBinIn(bin, dir, home)
	}
	return bin
}
