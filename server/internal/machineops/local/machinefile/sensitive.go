package machinefile

import (
	"path/filepath"
	"strings"
)

// KeyNames are private keys by their usual names, wherever they are.
var KeyNames = map[string]bool{
	"id_rsa": true, "id_dsa": true, "id_ecdsa": true, "id_ed25519": true,
	"id_ecdsa_sk": true, "id_ed25519_sk": true,
}

// ClassifySensitivePath reports whether any candidate path names a Persona configuration/secret,
// credential or private key location, together with the stable reason code used by the RPC layer.
func ClassifySensitivePath(paths ...string) (bool, string) {
	for _, p := range paths {
		if p == "" {
			continue
		}
		slashed := Fold(filepath.Clean(p))
		base := filepath.Base(slashed)

		// Hub / Persona configuration and keys.
		if base == "hub.json" || strings.HasPrefix(base, "hub.json.") ||
			base == "manager.json" || base == "link.json" ||
			base == "secret.key" || base == "hub.key" || base == "handles.key" {
			return true, "hub_config"
		}

		// Environment files (.env, .env.local, .env.production, etc.), excluding sample templates.
		if base == ".env" || (strings.HasPrefix(base, ".env.") &&
			!strings.HasSuffix(base, ".example") &&
			!strings.HasSuffix(base, ".sample") &&
			!strings.HasSuffix(base, ".template") &&
			!strings.HasSuffix(base, ".dist")) {
			return true, "env"
		}

		// Private keys and keystores.
		if KeyNames[base] ||
			strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
			strings.HasSuffix(base, ".p8") || strings.HasSuffix(base, ".p12") ||
			strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".jks") ||
			strings.HasSuffix(base, ".kdbx") ||
			strings.Contains(slashed, "/.ssh/") || strings.HasSuffix(slashed, "/.ssh") ||
			strings.Contains(slashed, "/.gnupg/") || strings.HasSuffix(slashed, "/.gnupg") {
			return true, "private_key"
		}

		// Common credential files and secret directories.
		if base == ".netrc" || base == ".git-credentials" || base == ".npmrc" ||
			base == ".pypirc" || base == ".pgpass" ||
			base == ".credentials.json" || base == "credentials.json" ||
			base == "auth.json" || base == "secrets.json" ||
			base == "secrets.yaml" || base == "secrets.yml" ||
			strings.HasSuffix(base, ".secret") ||
			strings.Contains(slashed, "/.aws/") || strings.HasSuffix(slashed, "/.aws") ||
			strings.Contains(slashed, "/.kube/") || strings.HasSuffix(slashed, "/.kube") ||
			strings.Contains(slashed, "/.docker/") || strings.HasSuffix(slashed, "/.docker") {
			return true, "credentials"
		}
	}
	return false, ""
}
