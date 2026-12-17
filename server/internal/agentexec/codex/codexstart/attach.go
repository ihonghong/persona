package codexstart

import (
	"os"
	"slices"
)

// AttachArgs builds the terminal argv that resumes a prepared app-server
// thread through its remote endpoint: the launcher binary, --remote, the
// preserved --no-alt-screen switch, then "resume <thread>".
func AttachArgs(argv []string, endpoint, threadID string) []string {
	args := []string{argv[0], "--remote", endpoint}
	if slices.Contains(argv, "--no-alt-screen") {
		args = append(args, "--no-alt-screen")
	}
	return append(args, "resume", threadID)
}

// RolloutExists reports whether path is a non-empty regular rollout file.
func RolloutExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
