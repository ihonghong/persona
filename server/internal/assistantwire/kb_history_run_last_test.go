package assistantwire

import (
	"encoding/json"
	"slices"
	"testing"
)

// run_last decodes as given (the driver trims, drops empty entries and dedupes); anything but a list of strings is
// refused, and leaving it out keeps the ordinary order.
func TestHistoryRunLast(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []string
		valid  bool
	}{
		{`{}`, nil, true},
		{`{"run_last":null}`, nil, true},
		{`{"run_last":[]}`, []string{}, true},
		{`{"run_last":["a"," b ","","a"]}`, []string{"a", " b ", "", "a"}, true},
		{`{"run_last":"a"}`, nil, false},
		{`{"run_last":[1]}`, nil, false},
		{`{"run_last":{"a":true}}`, nil, false},
	} {
		var cfg KBHistory
		err := json.Unmarshal([]byte(`{"sources":{"example":`+tc.source+`}}`), &cfg)
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.source, err)
			continue
		}
		if tc.valid && (len(cfg.Sources) != 1 || !slices.Equal(cfg.Sources[0].RunLast, tc.want)) {
			t.Errorf("%s: %+v", tc.source, cfg.Sources)
		}
	}
}
