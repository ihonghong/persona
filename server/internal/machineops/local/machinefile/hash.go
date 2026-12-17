package machinefile

import (
	"crypto/sha256"
	"encoding/hex"
)

// SHA256HexBytes returns the lowercase hex SHA-256 digest of b.
func SHA256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
