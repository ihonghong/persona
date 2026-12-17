package outboundtext

import (
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSameWebURLAndFeishuDocLink(t *testing.T) {
	if !SameWebURL("HTTPS://Example.COM/todos/t1/", "https://example.com/todos/t1") {
		t.Fatal("expected normalized web URLs to match")
	}
	if SameWebURL("https://example.com/todos/t1", "https://example.com/todos/t2") {
		t.Fatal("expected distinct paths not to match")
	}
	if !FeishuDocLink("team.feishu.cn", "/docx/doxcn123") || !FeishuDocLink("org.larkoffice.com", "/wiki/wk123") {
		t.Fatal("expected Feishu/Lark doc links to match")
	}
	if FeishuDocLink("example.com", "/docx/doxcn123") {
		t.Fatal("expected non-Feishu host not to match")
	}
	namer := LinkNamer(i18n.En, "https://hub.example.com")
	u, _ := url.Parse("https://team.feishu.cn/docx/doxcn123")
	if got := namer(u); got == "" {
		t.Fatal("expected non-empty Feishu doc button label")
	}
}
