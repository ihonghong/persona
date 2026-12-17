package codexstart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// NewChatHomeDir creates the folder a new App chat owns when no start
// directory was given: ~/Documents/Codex/<date>/<slug of the first message's
// first line>, made now, with a numeric suffix for each existing chat.
func NewChatHomeDir(home, first string) (string, error) {
	day := filepath.Join(home, "Documents", "Codex", time.Now().Format("2006-01-02"))
	line, _, _ := strings.Cut(strings.TrimSpace(first), "\n")
	base := Slug(line)
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		p := filepath.Join(day, name)
		if err := os.MkdirAll(day, 0o755); err != nil {
			return "", fmt.Errorf("建不了文件夹 %s：%v", day, err)
		}
		switch err := os.Mkdir(p, 0o755); {
		case err == nil:
			return p, nil
		case errors.Is(err, os.ErrExist) && i < 100:
			continue // another chat's: one of its own
		default:
			return "", fmt.Errorf("建不了文件夹 %s：%v", p, err)
		}
	}
}
