package codexhome

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// GoalUpdate is the latest thread_goal_updated/cleared event a rollout holds.
// Fields are unexported; the node reads them through accessors when recording
// the guard's pause digest and confirming a transition.
type GoalUpdate struct {
	status    string
	updatedAt int64
	digest    string
}

// NewGoalUpdate builds a goal update snapshot.
func NewGoalUpdate(status string, updatedAt int64, digest string) GoalUpdate {
	return GoalUpdate{status: status, updatedAt: updatedAt, digest: digest}
}

// Status is the goal status the event named ("" for a cleared goal).
func (g GoalUpdate) Status() string { return g.status }

// UpdatedAt is the event's unix-seconds timestamp.
func (g GoalUpdate) UpdatedAt() int64 { return g.updatedAt }

// Digest is the sha256 of the raw event line, used as the ledger proof.
func (g GoalUpdate) Digest() string { return g.digest }

// LatestGoalUpdate scans a rollout from offset and returns its last
// thread_goal_updated/thread_goal_cleared event. A cleared goal resets the
// snapshot to the zero value. The file is read directly so a scan the
// background index has not caught up with still counts.
func LatestGoalUpdate(path string, offset int64) (GoalUpdate, error) {
	var latest GoalUpdate
	f, err := os.Open(path)
	if err != nil {
		return latest, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return latest, err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"thread_goal_updated"`) && !strings.Contains(string(line), `"thread_goal_cleared"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Goal *struct {
					UpdatedAt int64  `json:"updatedAt"`
					Status    string `json:"status"`
				} `json:"goal"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || (l.Payload.Type != "thread_goal_updated" && l.Payload.Type != "thread_goal_cleared") {
			continue
		}
		latest = GoalUpdate{}
		if goal := l.Payload.Goal; goal != nil && l.Payload.Type == "thread_goal_updated" {
			digest := sha256.Sum256(line)
			latest = GoalUpdate{status: goal.Status, updatedAt: goal.UpdatedAt, digest: hex.EncodeToString(digest[:])}
		}
	}
	return latest, sc.Err()
}

// GoalSet reports whether the rollout has a non-null goal updated at or after
// since (a second of clock tolerance).
func GoalSet(path string, since time.Time) bool {
	event, _ := LatestGoalUpdate(path, 0)
	return event.status != "" && event.updatedAt >= since.Add(-time.Second).Unix()
}

// UserMessage reports whether the rollout has a user message carrying text
// recorded at or after since (a second of clock tolerance). The task's own
// first user message never counts: a goal may equal the prompt and the first
// message is often written inside the tolerance.
func UserMessage(path, text string, since time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	want := strings.Join(strings.Fields(text), " ")
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	first := true // the first user message is the task's prompt, never the goal's delivery
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"UserMessage"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Item struct {
					Type    string `json:"type"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Payload.Type != "item_completed" || l.Payload.Item.Type != "UserMessage" {
			continue
		}
		if first {
			first = false
			continue
		}
		if at := lineTimestamp(line); at.Before(since.Add(-time.Second)) {
			continue
		}
		var b strings.Builder
		for _, c := range l.Payload.Item.Content {
			b.WriteString(c.Text)
		}
		if got := strings.Join(strings.Fields(b.String()), " "); got == want || strings.Contains(got, want) {
			return true
		}
	}
	return false
}

// lineTimestamp reads a transcript line's own "timestamp" without decoding it.
func lineTimestamp(line []byte) time.Time {
	key := []byte(`"timestamp":"`)
	i := bytes.LastIndex(line, key)
	if i < 0 {
		return time.Time{}
	}
	rest := line[i+len(key):]
	j := bytes.IndexByte(rest, '"')
	if j < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, string(rest[:j]))
	return t
}

// RolloutVersion reads the Codex version a rollout's session_meta names from
// the already-opened (possibly decompressed) reader; "" when it names none. Only
// the first five lines are inspected: session_meta carries the base
// instructions.
func RolloutVersion(r io.Reader) string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for lines := 0; sc.Scan() && lines < 5; lines++ {
		if !strings.Contains(sc.Text(), `"session_meta"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				CLIVersion string `json:"cli_version"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Type == "session_meta" {
			return l.Payload.CLIVersion
		}
	}
	return ""
}

// VersionAtLeast says whether version v ("2.1.318", "2.1.0-beta") is min or
// later; false when it is not a parseable three-part version.
func VersionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.SplitN(v, "-", 2)[0], ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}
