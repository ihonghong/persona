// Package agyquota reads what agy prints about quota: the JSON objects in a command's output and the length of a
// quota window.
//
//persona:layer library
package quota

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var durationRE = lazyre.New(`^(\d+(?:\.\d+)?)([smhdw])$`)

// Candidates yields the whole output, each line that starts an object from the last one up,
// and finally multi-line column-0 JSON objects (e.g. pretty-printed JSON preceded by shell startup output).
func Candidates(out []byte) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		out = bytes.TrimSpace(out)
		if len(out) == 0 || !yield(out) {
			return
		}
		lines := bytes.Split(out, []byte("\n"))
		for i := len(lines) - 1; i >= 0; i-- {
			if line := bytes.TrimSpace(lines[i]); bytes.HasPrefix(line, []byte("{")) && !yield(line) {
				return
			}
		}
		lineStarts := make([]int, len(lines))
		off := 0
		for i, l := range lines {
			lineStarts[i] = off
			off += len(l) + 1
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if !bytes.HasPrefix(lines[i], []byte("{")) || bytes.HasSuffix(bytes.TrimSpace(lines[i]), []byte("}")) {
				continue
			}
			start := lineStarts[i]
			var obj json.RawMessage
			dec := json.NewDecoder(bytes.NewReader(out[start:]))
			if dec.Decode(&obj) != nil {
				continue
			}
			end := start + int(dec.InputOffset())
			if end > len(out) {
				continue
			}
			rest := bytes.TrimLeft(out[end:], " \t\r")
			if len(rest) == 0 || rest[0] == '\n' {
				if !yield(obj) {
					return
				}
			}
		}
	}
}

// Minutes is a quota window's length in minutes: from its window (a name such as `weekly`, or a span such as `5h`
// or `18000s`), else from words in its bucket id (`…-5h`, `…-weekly`); 0 when neither says.
func Minutes(window, bucketID string) int {
	window = strings.ToLower(strings.TrimSpace(window))
	switch window {
	case "daily":
		return 1440
	case "weekly":
		return 10080
	}
	if parts := durationRE.FindStringSubmatch(window); parts != nil {
		value, err := strconv.ParseFloat(parts[1], 64)
		factors := map[string]float64{"s": 1.0 / 60, "m": 1, "h": 60, "d": 1440, "w": 10080}
		minutes := value * factors[parts[2]]
		if err == nil && minutes > 0 && minutes <= min(float64(math.MaxInt), 1<<53-1) && minutes == math.Trunc(minutes) {
			return int(minutes)
		}
	}
	id := strings.ReplaceAll(strings.ToLower(bucketID), "_", "-")
	compact := strings.ReplaceAll(id, "-", "")
	words := "-" + id + "-"
	switch {
	case strings.Contains(compact, "fivehour") || strings.Contains(words, "-5h-"):
		return 300
	case strings.Contains(compact, "weekly") || strings.Contains(words, "-week-") || strings.Contains(words, "-7d-"):
		return 10080
	default:
		return 0
	}
}
