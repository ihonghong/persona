package light

// Resuming a stopped omp (docs/integrations/omp.md): `omp --resume <session file>` in a new herdr tab, then the
// phone's message once the extension lists the session again. The file comes from omp's sessions on disk or from what
// herdr's omp integration reported while it ran; a file is never taken from the client, and one that is gone, has an
// apostrophe (herdr's resume command cannot be said) or lies outside the agent's sessions directory is refused rather
// than guessed at.

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeUnknownNote is the refusal text when no usable session file exists.
const ResumeUnknownNote = "这个 omp 会话找不到会话文件，请在电脑上恢复，这次没有发送。"

// ResumePath says whether path may be run as an omp resume: a .jsonl file under <agent dir>/sessions, without an
// apostrophe.
func ResumePath(home, path string) bool {
	if path == "" || !strings.HasSuffix(path, ".jsonl") || strings.Contains(path, "'") {
		return false
	}
	root := filepath.Join(AgentDir(home), "sessions")
	rel, err := filepath.Rel(root, filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ResumeSend is the message a resumed omp receives: the prompt plus images and the client message id, so it is the one
// the client sent and is deduplicated like any send.
type resumeSend struct {
	Images      []proto.Image
	ClientMsgID string
}

// ResumeParams is the session.send a session.start resuming id makes of its prompt: nil when it brought nothing to
// send (the session is started to be watched). It is a typed wire payload, never an untyped map.
type resumeParams struct {
	SessionID   string        `json:"session_id"`
	Text        string        `json:"text"`
	Images      []proto.Image `json:"images,omitempty"`
	ClientMsgID string        `json:"client_msg_id,omitempty"`
}

// BuildResumeParams encodes the resume send payload.
func BuildResumeParams(id, prompt string, extra ResumeSend) json.RawMessage {
	if prompt == "" && len(extra.Images) == 0 {
		return nil
	}
	b, _ := json.Marshal(ResumeParams{
		SessionID:   id,
		Text:        prompt,
		Images:      extra.Images,
		ClientMsgID: extra.ClientMsgID,
	})
	return b
}
