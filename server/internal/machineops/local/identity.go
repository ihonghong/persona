package local

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// MachineUIDFile is the file name of the computer's stable identity under its data directory.
const MachineUIDFile = "machine-uid"

var uidPattern = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// MachineUIDPath is where the id lives, under dir (~/.persona).
func MachineUIDPath(dir string) string { return filepath.Join(dir, MachineUIDFile) }

// LoadMachineUID reads the id, making it the first time. A file that does not hold one (edited by hand, cut short) is
// replaced: an id nobody can match is worse than a new one.
func LoadMachineUID(dir string) (string, error) {
	b, err := os.ReadFile(MachineUIDPath(dir))
	if err == nil {
		if uid := strings.TrimSpace(string(b)); uidPattern.MatchString(uid) {
			return uid, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return ResetMachineUID(dir)
}

// ResetMachineUID writes a new id and returns it.
func ResetMachineUID(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	uid := newUUID()
	path := MachineUIDPath(dir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(uid+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return uid, nil
}

// newUUID returns a random version-4 UUID in the canonical 8-4-4-4-12 form.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
