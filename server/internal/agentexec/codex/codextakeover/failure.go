package codextakeover

import "strings"

// EncryptedFailure reports whether text is a Codex decryption/key failure that
// makes a resumed thread impossible: the takeover must degrade to continuation
// only and remember the failure for the thread.
func EncryptedFailure(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "invalid_encrypted_content") ||
		strings.Contains(text, "failed to decrypt") ||
		strings.Contains(text, "could not decrypt") ||
		strings.Contains(text, "could not be decrypted") ||
		strings.Contains(text, "unable to decrypt") ||
		strings.Contains(text, "encryption key is no longer available")
}
