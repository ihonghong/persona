package transcript

import (
	"strings"
	"testing"
)

func TestMaskSecretsMasksCredentialShapes(t *testing.T) {
	for _, tc := range []struct{ in, gone string }{
		{"use sk-abcdefghijklmnopqrstuvwx to call it", "sk-abcdefghijklmnopqrstuvwx"},
		{"token ghp_0123456789abcdefABCDEF0123 in the env", "ghp_0123456789abcdefABCDEF0123"},
		{"export API_KEY=supersecretvalue123", "supersecretvalue123"},
		{"curl -H 'Authorization: Bearer abc.def.ghi' https://example.com", "abc.def.ghi"},
		{"clone https://me:hunter2@git.example.com/repo.git", "hunter2"},
		{"open https://example.com/cb?token=abc123&page=2", "abc123"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----\nafter", "AAAA"},
	} {
		out := MaskSecrets(tc.in)
		if strings.Contains(out, tc.gone) || out == tc.in {
			t.Errorf("MaskSecrets(%q) = %q, still has %q", tc.in, out, tc.gone)
		}
	}
}

func TestMaskSecretsPreservesCredentialNamedURLSchemes(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{
			name: "credential_named_scheme_preserved",
			in:   "see token://example.org/path for details",
			want: "see token://example.org/path for details",
		},
		{
			name: "credential_named_scheme_still_redacts_userinfo_query_and_later_assignment",
			in:   "open token://alice:synthetic-pw@example.org/path?page=2&token=synthetic-tok and password=synthetic-pw-2",
			want: "open token://[REDACTED]@example.org/path?page=2&token=[REDACTED] and password=[REDACTED]",
		},
		{
			name: "hyphenated_credential_scheme_with_ordinary_param",
			in:   "visit api-key://example.org/run?page=2&sig=synthetic-sig and API_KEY=synthetic-key",
			want: "visit api-key://example.org/run?page=2&sig=[REDACTED] and API_KEY=[REDACTED]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskSecrets(tc.in); got != tc.want {
				t.Errorf("MaskSecrets(%q) = %q, want %q", tc.in, got, tc.want)
			}
			got, err := SanitizeShareText(tc.in)
			if err != nil {
				t.Fatalf("SanitizeShareText(%q) error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("SanitizeShareText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMaskSecretsLeavesOrdinaryWordsAlone(t *testing.T) {
	for _, in := range []string{
		"修一下 iPhone 日历的叠放卡片，PR 合了报 SHA",
		"see https://github.com/example/repo/issues/12 and https://example.com/a?b=c&d=e",
		"max_tokens=4096 and the token count is fine",
		"ＡＢＣ full-width stays full-width",
	} {
		if out := MaskSecrets(in); out != in {
			t.Errorf("MaskSecrets(%q) = %q, want it unchanged", in, out)
		}
	}
}
