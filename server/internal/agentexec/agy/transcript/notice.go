package transcript

import "strings"

// BackgroundTaskPrefix is the companion marker introducing a background task.
const BackgroundTaskPrefix = "Tool is running as a background task with task id:"

// BackgroundNotice extracts the background-task notice text from a GENERIC
// step's content, dropping a leading timestamp header when present.
func BackgroundNotice(content string) string {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "Created At:") {
		_, content, _ = strings.Cut(content, "\n")
	}
	if content, ok := strings.CutPrefix(strings.TrimSpace(content), BackgroundTaskPrefix); ok {
		return content
	}
	return ""
}
