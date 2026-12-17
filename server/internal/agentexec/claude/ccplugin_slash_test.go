package claude

import (
	"os"
	"strings"
	"testing"
)

func TestCCPluginSlashPolicyParity(t *testing.T) {
	source, err := os.ReadFile("../../../../integrations/claude-code-plugin/hooks/slash-commands.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []struct{ name, words string }{
		{"safeSlashBuiltins", ccPluginSafeBuiltins},
		{"blockedSlashBuiltins", ccPluginBlockedBuiltins},
	} {
		if !strings.Contains(string(source), "export const "+policy.name+" = '"+policy.words+"'") {
			t.Errorf("plugin %s differs from the node's policy", policy.name)
		}
	}
}

func TestCCPluginSafeSlash(t *testing.T) {
	for _, text := range []string{"/compact", "/clear", "/model sonnet", "/effort high", " /compact focus on tests ", "/my-skill", "/plugin:review tests", "/Skill_2\targument"} {
		if !CCPluginSafeSlash(text) {
			t.Errorf("safe command refused: %q", text)
		}
	}
	for _, text := range []string{"", "hello", "/", "//compact", "/tmp/file", "/skill.name", "/2skill", "/skill!", "/compact\n/exit", "/model\rsonnet", "/skill\x00arg"} {
		if CCPluginSafeSlash(text) {
			t.Errorf("invalid command admitted: %q", text)
		}
	}
	for _, text := range []string{"/RC", "/allowed-tools Bash", "/marketplace list"} {
		if CCPluginSafeSlash(text) {
			t.Errorf("blocked alias admitted: %q", text)
		}
	}
	for _, name := range strings.Fields(ccPluginBlockedBuiltins) {
		for _, text := range []string{"/" + name, " /" + strings.ToUpper(name) + " arg"} {
			if CCPluginSafeSlash(text) {
				t.Errorf("blocked built-in admitted: %q", text)
			}
		}
	}
}
