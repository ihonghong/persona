package spacedocadapt

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/spacedoc"
)

// Record exposes a complete validated document or a refusal to the RPC and database boundaries.
type Record struct {
	Content, State, Digest, Refused string
	Valid                           bool
}

func Read(s string) Record {
	sum := sha256.Sum256([]byte(s))
	return Record{Content: s, Digest: hex.EncodeToString(sum[:]), State: spacedoc.ParseStateBlock(s).Wire(), Valid: spacedoc.ParseText(s).Valid()}
}

func Managed(s string) spacedoc.Text { return spacedoc.ExtractManagedParts(spacedoc.ParseText(s)) }

type reason struct {
	fail.FailVisitor
	code string
}

func (r *reason) VisitRefused(c fail.Code) { r.code = c.Wire() }
func result(o outcome.Of[spacedoc.Text, spacedoc.Fail]) Record {
	v, f := outcome.Unpack(o)
	if f == nil {
		return Read(v.Wire())
	}
	var r reason
	f.Accept(&r)
	return Record{Refused: r.code}
}
func ApplyHumanEdit(a, b string) Record {
	return result(spacedoc.EditHuman(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
func ApplyStateUpdate(a, b string) Record {
	return result(spacedoc.ReplaceState(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
func MergeHumanAndState(a, b string) Record {
	return result(spacedoc.MergeHumanAndState(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
