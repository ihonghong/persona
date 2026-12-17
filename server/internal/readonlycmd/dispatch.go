package readonlycmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

func isReadonlyPersonaTool(name string) bool {
	switch name {
	case "report_to_supervisor", "a2a_report", "a2a_get", "expand_event":
		return true
	default:
		return false
	}
}

// safeReadonlyPersonaTool allows CLI-form invocations of internal Persona reporting tools that
// capabilityadapt classifies as InteractionReport(), keeping CLI and MCP read-only rules aligned (#32217).
func (policy scope) safeReadonlyPersonaTool(args []string, cwd string) bool {
	if len(args) == 1 && args[0] == "version" || len(args) == 2 && args[0] == "node" && args[1] == "doctor" {
		return true
	}
	if len(args) < 2 || args[0] != "tool" {
		return false
	}
	rest := args[1:]
	if len(rest) == 2 && (rest[0] == "--schema" || rest[0] == "--example") {
		return isReadonlyPersonaTool(rest[1])
	}
	if !isReadonlyPersonaTool(rest[0]) {
		return false
	}
	toolArgs := rest[1:]
	switch len(toolArgs) {
	case 0:
		return true
	case 1:
		arg := toolArgs[0]
		if arg == "--schema" || arg == "--example" || arg == "-" {
			return true
		}
		if pathArg, ok := strings.CutPrefix(arg, "--json-file="); ok {
			return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd)
		}
		if strings.HasPrefix(arg, "-") {
			return false
		}
		var obj map[string]any
		return json.Unmarshal([]byte(arg), &obj) == nil && obj != nil
	case 2:
		if toolArgs[0] != "--json-file" {
			return false
		}
		pathArg := toolArgs[1]
		return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd)
	default:
		return false
	}
}

var (
	findOptLevelRe  = lazyre.New(`^-O[0-3]$`)
	findSignedNumRe = lazyre.New(`^[+-]?[0-9]+$`)
	findSizeRe      = lazyre.New(`^[+-]?[0-9]+[bcwkMGTP]?$`)
	findPermRe      = lazyre.New(`^[-/+]?(?:[0-7]{1,4}|[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+)(?:,[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+))*)$`)
)

// Parse a small common BSD/GNU find grammar. Unknown actions, output files,
// follow modes and execution predicates never become path operands.
func (policy scope) safeFind(args []string, cwd string) bool {
	// Reject -L / -H symlink-following flags; allow only -P (no-follow), -E (BSD extended regex), and -O[0-3].
	for len(args) > 0 && (args[0] == "-P" || args[0] == "-E" || findOptLevelRe.MatchString(args[0])) {
		args = args[1:]
	}
	hasPath := false
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "!" || args[0] == "(" || args[0] == "," {
			break
		}
		if args[0] == ")" || !policy.readPath(args[0], cwd, true) {
			return false
		}
		hasPath = true
		args = args[1:]
	}
	if !hasPath {
		if !policy.readPath(".", cwd, true) {
			return false
		}
	}
	depth := 0
	for len(args) > 0 {
		switch args[0] {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return false
			}
		case "-print", "-print0", "-ls", "-empty", "-a", "-and", "-o", "-or", "!", "-not", ",",
			"-prune", "-quit", "-depth", "-mount", "-xdev",
			"-readable", "-writable", "-executable", "-true", "-false",
			"-daystart", "-noleaf", "-nowarn", "-warn",
			"-ignore_readdir_race", "-noignore_readdir_race",
			"-nogroup", "-nouser":
		case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
			"-lname", "-ilname", "-regex", "-iregex", "-regextype",
			"-type", "-xtype", "-mindepth", "-maxdepth",
			"-user", "-group", "-fstype", "-printf":
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return false
			}
			args = args[1:]
		case "-newermt", "-newerat", "-newerct", "-newerBt":
			if len(args) < 2 || args[1] == "" {
				return false
			}
			args = args[1:]
		case "-mtime", "-mmin", "-atime", "-amin", "-ctime", "-cmin",
			"-links", "-inum", "-uid", "-gid", "-used":
			if len(args) < 2 || !findSignedNumRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-size":
			if len(args) < 2 || !findSizeRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-perm":
			if len(args) < 2 || !findPermRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-samefile", "-newer", "-anewer", "-cnewer":
			if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") || !policy.readPath(args[1], cwd, false) {
				return false
			}
			args = args[1:]
		default:
			return false
		}
		args = args[1:]
	}
	return depth == 0
}

// The zero scope is a permission card. Only the executing node can
// interpret symlinks, home and state directories on its own filesystem.
type scope struct {
	stdinOnly, strictWorkspace  bool
	root, home, space, rootHint string
	denied                      *bool
	state                       []string
}

func (policy scope) local() bool { return policy.root != "" }

// SafeForDispatch checks a read-only invocation against the node's local
// filesystem. Callers can supply additional runtime state directories.
func SafeForDispatch(raw json.RawMessage, cwd string, stateDirs ...string) bool {
	return EvaluateForDispatch(raw, cwd, nil, stateDirs...).Allowed
}

// Only the worktree ancestor of the actual root is exempt. Check every
// other component, including the worktree name and nested credential dirs.
func (policy scope) mask(name string) string {
	root := policy.root
	if root == "" {
		root = policy.rootHint
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(name) {
		return name
	}
	if state := managedState(root); state != "" && within(name, root) {
		// Mask only the owning state component. Nested state and credential
		// directories in the project remain protected.
		rel, _ := filepath.Rel(state, name)
		name = filepath.Join(filepath.Dir(state), "managed", rel)
		rel, _ = filepath.Rel(state, root)
		root = filepath.Join(filepath.Dir(state), "managed", rel)
	}
	rootPrefix, tail, ok := strings.Cut(filepath.ToSlash(filepath.Clean(root)), "/.claude/worktrees/")
	if !ok || tail == "" {
		return name
	}
	slash := filepath.ToSlash(name)
	if within(name, root) {
		return strings.Replace(slash, rootPrefix+"/.claude/worktrees/", rootPrefix+"/worktrees/", 1)
	}
	if !policy.local() {
		return name
	}
	// A lexical or aliased path (for example via /var -> /private/var on macOS or a
	// symlinked workspace mount) may reach the same physical worktree root under a
	// different prefix before symlink resolution.
	namePrefix, _, hasWT := strings.Cut(slash, "/.claude/worktrees/")
	if !hasWT {
		return name
	}
	candRoot := filepath.FromSlash(namePrefix + "/.claude/worktrees/" + tail)
	if !within(name, candRoot) {
		return name
	}
	if resolved, ok := physicalPath(candRoot); ok && resolved == policy.root {
		return strings.Replace(slash, namePrefix+"/.claude/worktrees/", namePrefix+"/worktrees/", 1)
	}
	return name
}
func EvaluateForDispatch(raw json.RawMessage, cwd string, external ExternalClassifier, stateDirs ...string) Verdict {
	policy, ok := localScope(cwd, stateDirs...)
	if !ok {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	return policy.evaluate(raw, policy.root, external)
}

// managedState identifies only the work subtree of a built-in space.
// A directory merely named work cannot create an exemption.
func managedState(root string) string {
	for d := filepath.Clean(root); filepath.Dir(d) != d; d = filepath.Dir(d) {
		if filepath.Base(d) != "work" {
			continue
		}
		space := filepath.Dir(d)
		if identity.SpaceOf(space) == "" {
			continue
		}
		parent := filepath.Dir(space)
		if identity.IsManagerDirName(filepath.Base(space), identity.SpaceHealth) {
			return parent
		}
		if identity.IsManagerDirName(filepath.Base(parent), "tracks") && identity.ValidTrackSlug(filepath.Base(space)) {
			return filepath.Dir(parent)
		}
	}
	return ""
}

func localScope(cwd string, stateDirs ...string) (scope, bool) {
	if !filepath.IsAbs(cwd) || protected(scope{root: cwd}.mask(cwd)) {
		return scope{}, false
	}
	root, ok := physicalPath(cwd)
	if !ok || protected(scope{root: root}.mask(root)) {
		return scope{}, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return scope{}, false
	}
	h, ok := physicalPath(home)
	if !ok {
		return scope{}, false
	}
	policy := scope{root: root, home: h, space: identity.SpaceAt(root)}
	if len(stateDirs) == 0 {
		stateDirs = []string{identity.DataDir(home)}
	}
	for _, dir := range stateDirs {
		if dir == "" {
			continue
		}
		resolved, ok := physicalPath(dir)
		if !ok || within(root, resolved) && managedState(root) != resolved {
			return scope{}, false
		}
		policy.state = append(policy.state, resolved)
	}
	return policy, true
}

// Resolve before cleaning: link/.. is relative to the link's destination.
// Peel only genuinely missing components, never a dangling link or a
// parent traversal. The suffix cannot escape the resolved ancestor.
func physicalPath(name string) (string, bool) {
	if !filepath.IsAbs(name) {
		return "", false
	}
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(name)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, true
		}
		if !os.IsNotExist(err) || len(missing) >= 128 {
			return "", false
		}
		name = strings.TrimRight(name, string(filepath.Separator))
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return "", false
		}
		parent, leaf := filepath.Split(name)
		if leaf == ".." || leaf == "" || parent == "" {
			return "", false
		}
		missing = append(missing, leaf)
		name = parent
	}
}

func within(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(rel)
}

func protected(name string) bool {
	if readonlyGuardedDir(name) {
		return true
	}
	p := strings.ToLower(filepath.ToSlash(filepath.Clean(name))) + "/"
	for _, prefix := range []string{"/proc/", "/sys/", "/dev/", "/etc/", "/private/etc/", "/run/", "/var/run/", "/private/var/run/", "/boot/", "/root/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	for _, part := range []string{"/.config/op/", "/library/keychains/", "/.zsh_history/", "/.bash_history/", "/.local/share/fish/fish_history/"} {
		if strings.Contains(p, part) {
			return true
		}
	}
	return false
}

func (policy scope) resolve(arg, cwd string) (string, bool) {
	if strings.ContainsRune(arg, '\\') {
		return "", false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		target = cwd + string(filepath.Separator) + arg
	}
	if protected(policy.mask(target)) {
		return "", false
	}
	physical, ok := physicalPath(target)
	if !ok || protected(policy.mask(physical)) {
		return "", false
	}
	if policy.strictWorkspace && !within(physical, policy.root) {
		return "", false
	}
	if sp := identity.SpaceAt(physical); sp != "" && sp != policy.space {
		return "", false
	}
	for _, dir := range policy.state {
		if within(physical, dir) && !(managedState(policy.root) == dir && within(physical, policy.root)) {
			return "", false
		}
	}
	if info, err := os.Stat(physical); err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
	} else if !info.IsDir() && !info.Mode().IsRegular() {
		return "", false
	}
	return physical, true
}

// Git revisions and file operands have different lexical grammars but share
// containment. Cards cannot resolve paths on another machine.
func (policy scope) inWorkspace(arg, cwd string) bool {
	if !policy.local() {
		return !filepath.IsAbs(arg) || filepath.IsAbs(cwd) && within(arg, cwd)
	}
	target, ok := policy.resolve(arg, cwd)
	return ok && within(target, cwd)
}

func (policy scope) protectedAncestor(target string) bool {
	if filepath.Dir(target) == target || within(policy.home, target) {
		return true
	}
	for _, dir := range policy.state {
		if within(dir, target) {
			return true
		}
	}
	return false
}

func (policy scope) readPath(arg, cwd string, recursive bool) (allowed bool) {
	defer func() {
		if !allowed && policy.denied != nil {
			*policy.denied = true
		}
	}()
	if !policy.local() {
		return policy.workspacePath(arg, cwd)
	}
	if !policy.validPathSyntax(arg, cwd, true) {
		return false
	}
	target, ok := policy.resolve(arg, cwd)
	if !ok || !recursive {
		return ok
	}
	if policy.protectedAncestor(target) || within(filepath.Join(policy.home, ".config", "gh"), target) || within(filepath.Join(policy.home, "Library", "Keychains"), target) {
		return false
	}
	if within(target, policy.root) {
		// A custom space may be nested under an otherwise ordinary workspace.
		for dir, sp := range identity.TrackDirs() {
			if sp != "" && sp != policy.space && within(dir, target) {
				return false
			}
		}
		return true
	}
	info, err := os.Stat(target)
	if err != nil {
		return false
	}
	if !info.IsDir() {
		return true
	}
	remaining := 100000
	return policy.inspectTree(target, target, &remaining, 0)
}

// Limit both directory fan-out and depth. Never treat a partial scan,
// a special file inside an external tree as proof of safety.
func (policy scope) inspectTree(dir, treeRoot string, remaining *int, depth int) bool {
	if depth > 64 {
		return false
	}
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(128)
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		*remaining -= len(entries)
		if *remaining < 0 {
			return false
		}
		for _, entry := range entries {
			name := filepath.Join(dir, entry.Name())
			if protected(name) {
				return false
			}
			if sp := identity.SpaceOf(name); sp != "" && sp != policy.space {
				return false
			}
			if entry.Type()&os.ModeSymlink != 0 {
				// A link is safe only if its resolved target is in this same
				// fully inspected tree and passes all normal node path checks.
				target, ok := policy.resolve(name, dir)
				if !ok || !within(target, treeRoot) {
					return false
				}
				continue
			}
			if entry.IsDir() {
				if !policy.inspectTree(name, treeRoot, remaining, depth+1) {
					return false
				}
			} else if !entry.Type().IsRegular() {
				return false
			}
		}
	}
}
