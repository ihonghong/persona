package node

import (
	agy "github.com/nwverse/persona/server/internal/agentexec/agy"
)

// This file is a thin delegation shim for the AGY sign-in / account-source
// logic extracted into server/internal/agentexec/agy. The node package keeps
// the historical unexported names and the overridable test seams so the
// connection kernel and its integrated tests are unchanged; the implementation
// and its standalone unit tests live in the agy package.

// Legacy token file names and the file-token storage switch. These literals are
// part of the on-disk AGY account format and stay byte-identical.
const (
	agyFileSignInEnv      = agy.FileSignInEnv
	agyLegacyTokenFile    = agy.LegacyTokenFile
	agyUnifiedTokenFile   = agy.UnifiedTokenFile
	agyUnifiedSessionFile = agy.UnifiedSessionFile
	agyKeyringPrefix      = agy.KeyringPrefix
)

// agySignInFiles are the sign-in files a model.run's own agy folder links.
var agySignInFiles = []string{agyLegacyTokenFile, agyUnifiedTokenFile, agyUnifiedSessionFile}

// agyKeychainStampFn is replaced in tests. It delegates to the extracted
// keychain reader while keeping the node-level seam used by launcher checks.
var agyKeychainStampFn = agy.KeychainStamp

func agyActiveTokenPath(dataDir string) string { return agy.ActiveTokenPath(dataDir) }

func agyResolvedTokenPath(path string) string { return agy.ResolvedTokenPath(path) }

func agyKeepsFileSignIn(env []string, dataDir string) bool {
	return agy.KeepsFileSignIn(env, dataDir)
}

func agyFileSignInAssignment(dataDir string) string {
	return agy.FileSignInAssignment(dataDir)
}

func withAgyFileSignIn(env []string, dataDir string) []string {
	return agy.WithFileSignIn(env, dataDir)
}

func agyFileStorageMode(env []string) string { return agy.FileStorageMode(env) }

func canonicalAgyKeychainStamp(item string) string { return agy.CanonicalKeychainStamp(item) }

func readAgyTokenFileState(path string) (identity string, valid bool, exists bool) {
	return agy.ReadTokenFileState(path)
}

// agyEffectiveSignInStamp injects the node package's overridable GOOS and
// keychain seams (agyRuntimeGOOS lives in launchercheck.go and is overridden by
// native-login tests).
func agyEffectiveSignInStamp(tokenPath string, env []string) string {
	return agy.EffectiveSignInStampWith(tokenPath, env, agyRuntimeGOOS, agyKeychainStampFn)
}

func parseAgyToken(text string) (identity string, valid bool) { return agy.ParseToken(text) }

func agySignInIdentity(text string) string { return agy.SignInIdentity(text) }

func agySignInDigest(s string) string { return agy.SignInDigest(s) }

func agyAccountTrouble(text string) bool { return agy.AccountTrouble(text) }
