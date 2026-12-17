package archive

import (
	"fmt"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/filemime"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sniffBytes bounds the leading bytes read to identify an entry's type.
const sniffBytes = filemime.SniffBytes

// fileMime resolves an entry's preview type from its name and leading bytes.
func fileMime(name string, head []byte) string { return filemime.Mime(name, head) }

// trimPartialRune drops a trailing partial UTF-8 sequence so a chunk never ends mid-rune.
func trimPartialRune(b []byte) []byte {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return b
		}
		b = b[:len(b)-1]
	}
	return b
}

// errNotFound reports that an archive entry does not exist.
func errNotFound(path string) error {
	return &rpc.Error{Code: proto.CodeNotFound, Message: fmt.Sprintf("%s is not there", path)}
}
