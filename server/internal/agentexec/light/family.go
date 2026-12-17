package light

// The agents Persona reads as pi (pi.go in the node): pi itself, and omp (Oh My Pi), a pi fork whose extension API,
// session files and conversation model are pi's (docs/integrations/omp.md). A pane and its keys are the host's; the
// conversation and the control (send, interrupt, cards, live text) are the Persona extension in that same process.
// Both start in herdr and resume there, with their own command.

// AgentPi and AgentOmp are the family's canonical agent identifiers.
const (
	AgentPi  = "pi"
	AgentOmp = "omp"
)

// PiNoExtension is the notice a running pi without Persona's extension carries.
const PiNoExtension = "这个 pi 没有装 Persona 的扩展：手机上只能看终端。装上（pi install <Persona>/integrations/pi）再重开 pi，就能看对话、发消息"

// OmpNoExtension is the notice a running omp without Persona's extension carries.
const OmpNoExtension = "这个 omp 没有装 Persona 的扩展：手机上只能看终端。装上（omp install <Persona>/integrations/omp）再重开 omp，就能看对话、发消息"

// IsPiFamily says whether agent is one Persona reads as pi.
func IsPiFamily(agent string) bool { return agent == AgentPi || agent == AgentOmp }

// NoExtensionNotice is what a running agent of the family says without Persona's extension: its terminal only, and
// how to install the extension.
func NoExtensionNotice(agent string) string {
	if agent == AgentOmp {
		return OmpNoExtension
	}
	return PiNoExtension
}

// NoExtensionCode is the code a refused send to a running agent of the family carries without its extension (pi's own
// code is pi_no_extension, unchanged).
func NoExtensionCode(agent string) string { return agent + "_no_extension" }
