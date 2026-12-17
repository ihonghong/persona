package codexdaemon

// Route kinds of a live Codex pane (proto.Session.CodexRoute).
const (
	RouteAppServer = "app_server"
	RouteTerminal  = "terminal"
)

// RouteFacts are the node-read facts RouteDecision classifies. Fields are
// unexported; NewRouteFacts builds the bundle.
type RouteFacts struct {
	joined      bool
	parent      string
	joinNote    string
	noOwner     bool
	launcher    string
	ownFlag     string // non-empty when the launcher argv keeps Codex in its own process
	ownerErrMsg string // fallback for an unexpected owner error
}

// NewRouteFacts builds the route facts.
func NewRouteFacts(joined bool, parent, joinNote string, noOwner bool, launcher, ownFlag, ownerErrMsg string) RouteFacts {
	return RouteFacts{
		joined: joined, parent: parent, joinNote: joinNote, noOwner: noOwner,
		launcher: launcher, ownFlag: ownFlag, ownerErrMsg: ownerErrMsg,
	}
}

const (
	routeJoiningNote = "正在接入它所在的 app-server"
	routeChildNote   = "子 Agent 由父 Agent 驱动"
	routeNoDaemon    = "不在共享的 app-server 上（带 -c 的启动器、在自己进程里跑的会话、还没有共享 app-server 的 Codex 0.153）"
)

// RouteDecision chooses how Persona reaches a live Codex pane now and explains
// why when it is the terminal route.
func RouteDecision(f RouteFacts) (route, note string) {
	switch {
	case f.joined:
		return RouteAppServer, ""
	case f.parent != "":
		return RouteTerminal, routeChildNote
	case f.noOwner:
		if f.launcher != "" && f.ownFlag != "" {
			return RouteTerminal, "用启动器「" + f.launcher + "」起的：它带了 " + f.ownFlag +
				"，Codex 这时在自己的进程里跑，不在共享的 app-server 上"
		}
		return RouteTerminal, routeNoDaemon
	default:
		if f.joinNote != "" {
			return RouteTerminal, f.joinNote
		}
		if f.ownerErrMsg != "" {
			return RouteTerminal, f.ownerErrMsg
		}
		return RouteTerminal, routeJoiningNote
	}
}
