package spacework

import (
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// NormalizeCwd expands a leading home marker on the target computer and turns a Windows node path into the slash
// form the hub's Space profile classifier understands.
func NormalizeCwd(cwd, home string) string {
	return identity.NodePath(proto.ExpandHome(cwd, home))
}

// SpaceDir is the Space directory on a computer, using its reported data directory or the default state directory.
func SpaceDir(dataDir, home, dirName string) string {
	base := dataDir
	if base == "" && home != "" {
		base = home + "/.persona"
	}
	if base == "" || dirName == "" {
		return ""
	}
	return NormalizeCwd(proto.NodeClean(base+"/"+dirName), home)
}

// SpaceWorkdir resolves a Space's configured agent work root below its prepared directory. defaultRoot comes from the
// caller's shared space-profile default and is used when the track has no override.
func SpaceWorkdir(spaceDir, configuredRoot, defaultRoot string) string {
	if spaceDir == "" {
		return ""
	}
	if configuredRoot == "" {
		configuredRoot = defaultRoot
	}
	return path.Join(spaceDir, configuredRoot)
}

// PathWithin reports whether p equals dir or lies below it, comparing node paths without platform separators.
func PathWithin(p, dir string) bool {
	if dir == "" {
		return false
	}
	p, dir = strings.ReplaceAll(proto.NodeKey(p), `\`, "/"), strings.TrimRight(strings.ReplaceAll(proto.NodeKey(dir), `\`, "/"), "/")
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// UnknownWorkspacePrepare reports a node that does not implement managed scratch or Space workspace preparation.
func UnknownWorkspacePrepare(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown method "+nodeproto.MethodWorkspaceScratchPrepare) ||
		strings.Contains(msg, "unknown method "+nodeproto.MethodWorkspaceSpacePrepare) ||
		strings.Contains(msg, "unknown method: "+nodeproto.MethodWorkspaceSpacePrepare) ||
		strings.Contains(msg, "method not found")
}
