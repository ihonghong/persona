package taskworkspace

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EngineCannotPrepare reports that the selected engine cannot create the requested worktree.
func EngineCannotPrepare(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeWorktreeUnsupported
}

// RepositoryWithoutCommits reports that a checkout cannot be prepared because the repository has no commit yet.
func RepositoryWithoutCommits(err error) bool {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p.Code == "no_commits"
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeWorktreeNoCommits
}

// PathTaken returns the path in a worktree path-taken refusal.
func PathTaken(err error) (string, bool) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeWorktreePathTaken {
		return "", false
	}
	var data struct{ Path string }
	_ = json.Unmarshal(re.Data, &data)
	return data.Path, data.Path != ""
}
