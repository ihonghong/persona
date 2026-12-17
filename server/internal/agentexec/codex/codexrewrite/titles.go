package codexrewrite

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

// ReadThreadTitleIndex parses Codex's session_index.jsonl, returning each
// thread's latest title and any earlier titles it had before being renamed.
func ReadThreadTitleIndex(path string, open func(string) (*os.File, error)) (map[string]string, map[string][]string) {
	titles, former := map[string]string{}, map[string][]string{}
	if open == nil {
		open = os.Open
	}
	f, err := open(path)
	if err != nil {
		return titles, former
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.ID != "" && strings.TrimSpace(e.Name) != "" {
			name := strings.TrimSpace(e.Name)
			if last, ok := titles[e.ID]; ok && last != name {
				former[e.ID] = append(former[e.ID], last)
			}
			titles[e.ID] = name
		}
	}
	return titles, former
}
