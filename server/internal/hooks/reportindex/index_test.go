package reportindex

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestManifestRanges(t *testing.T) {
	var m manifest
	b := Build("## Data\n42% unverified\n### Gap\n## End\n~~~\n## ignored\n~~~\nok")
	if json.Unmarshal(b, &m) != nil || len(m.Sections) != 3 || m.Sections[0].End != 2 || m.Sections[1].Start != 3 || !m.Sections[1].Empty || !m.Sections[0].Unverified || m.Numbers[0].Line != 2 || m.Numbers[0].Value != "42%" {
		t.Fatal(string(b))
	}
	b = Build(strings.Repeat("## "+strings.Repeat("🌐<&", 100)+"\n12345678901234567890\n", 500) + "TODO")
	if len(b) > 1024 || !json.Valid(b) || json.Unmarshal(b, &m) != nil || !m.Truncated || !m.Unverified {
		t.Fatal(len(b), string(b))
	}
}
