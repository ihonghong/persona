package light

import (
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var paneIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// ValidPane reports whether a pane id is one a runtime may name (herdr's "w1:p1", a named session's
// "@<session>:w1:p1": herdr.QualifyID), nothing that could mean something else.
func ValidPane(p string) bool {
	_, bare := herdr.SplitID(p)
	return paneIDRe.MatchString(bare)
}
