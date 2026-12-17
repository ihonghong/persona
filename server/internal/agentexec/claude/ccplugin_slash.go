package claude

import "strings"

// The plugin uses the same policy in hooks/slash-commands.ts; TestCCPluginSlashPolicyParity prevents list drift.
const ccPluginSafeBuiltins = "compact clear model effort"
const ccPluginBlockedBuiltins = "exit quit logout login config permissions allowed-tools terminal-setup vim doctor bug mcp plugin marketplace install uninstall upgrade resume rewind fork export status cost context help init memory add-dir ide hooks agents sandbox voice fast rate-limit-options release-notes privacy-settings security-review statusline theme usage plan output-style keybindings tasks todos rename copy debug feedback insights remote-control rc reload-plugins desktop mobile teleport branch btw"

// CCPluginSafeSlash admits a safe built-in or custom skill only for native plugin owner input, never the peer inbox.
func CCPluginSafeSlash(text string) bool {
	text = strings.TrimSpace(text)
	if strings.ContainsAny(text, "\r\n\x00") {
		return false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	word := runtimeCommandWord(fields[0])
	if word == "" {
		return false
	}
	name := strings.TrimPrefix(word, "/")
	return strings.Contains(" "+ccPluginSafeBuiltins+" ", " "+name+" ") ||
		!strings.Contains(" "+ccPluginBlockedBuiltins+" ", " "+name+" ")
}
