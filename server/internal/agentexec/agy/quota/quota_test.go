package quota

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestMinutes(t *testing.T) {
	for window, minutes := range map[string]int{"daily": 1440, "30m": 30, "1w": 10080, "7d": 10080, "1.5h": 90, "90s": 0, "5 h": 0, "99999999999999999999h": 0} {
		if got := Minutes(window, ""); got != minutes {
			t.Errorf("%q = %d minutes, want %d", window, got, minutes)
		}
	}
	for id, minutes := range map[string]int{"gemini-5h": 300, "five_hour": 300, "3p-weekly": 10080, "x-7d": 10080, "other": 0} {
		if got := Minutes("", id); got != minutes {
			t.Errorf("bucket %q = %d minutes, want %d", id, got, minutes)
		}
	}
}

// usageObjects are the candidates that decode as an object naming the usage command.
func usageObjects(out string) []string {
	var found []string
	for c := range Candidates([]byte(out)) {
		var v struct{ Command *struct{ Name string } }
		if json.Unmarshal(c, &v) == nil && v.Command != nil && v.Command.Name == "usage" {
			found = append(found, string(c))
		}
	}
	return found
}

func TestCandidates(t *testing.T) {
	usage := `{"command":{"name":"usage","data":{"buckets":[]}}}`
	// A trailing status line of agy's own is a candidate of its own; the usage line before it is still found.
	if got := usageObjects(usage + "\n" + `{"status":"ERROR","event":"telemetry"}` + "\n"); !slices.Equal(got, []string{usage}) {
		t.Fatalf("trailing line: %q", got)
	}
	// Shell startup output before pretty-printed multi-line JSON, and output after it on its own line.
	pretty := "{\n  \"status\": \"SUCCESS\",\n  \"command\": {\n    \"name\": \"usage\",\n    \"data\": {\"buckets\": []}\n  }\n}"
	if got := usageObjects("welcome to zsh\n" + pretty + "\ngoodbye\n"); len(got) != 1 {
		t.Fatalf("banner: %q", got)
	}
	// Output on the same line as the closing brace rejects that object.
	if got := usageObjects("welcome to zsh\n" + pretty + "garbage\n"); len(got) != 0 {
		t.Fatalf("trailing garbage: %q", got)
	}
	if got := usageObjects("  \n"); len(got) != 0 {
		t.Fatalf("empty: %q", got)
	}
}
