package hooks

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// QuestionInteraction reads the AskUserQuestion call shared by PreToolUse and PermissionRequest.
func QuestionInteraction(in hookwire.Input, ix *proto.Interaction) bool {
	var q struct {
		Questions []struct {
			Question    string                 `json:"question"`
			Header      string                 `json:"header"`
			MultiSelect bool                   `json:"multiSelect"`
			Options     []proto.QuestionOption `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(in.ToolInput, &q) != nil || len(q.Questions) == 0 {
		return false
	}
	ix.Kind, ix.CanCancel = proto.IxQuestion, true
	for _, qq := range q.Questions {
		ix.Questions = append(ix.Questions, proto.Question{Question: qq.Question, Header: qq.Header, MultiSelect: qq.MultiSelect, Options: qq.Options})
	}
	return true
}
