package spacedoc_test

import (
	"strings"
	"testing"

	a "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func TestSpaceDocument(t *testing.T) {
	b, e := "<!-- persona:managed:state:begin -->", "<!-- persona:managed:state:end -->"
	old := "notes" + b + "\nold\n" + e + "after"
	if got := a.MergeHumanAndState(old, b+"\nnew\n"+e); got.Refused != "" || got.Content != "notes"+b+"\nnew\n"+e+"after" {
		t.Fatal(got)
	}
	if a.Managed(old) == a.Managed(b+"old"+e) || a.Managed(old) != a.Managed("more"+old) {
		t.Fatal("raw bytes")
	}
	x := strings.ReplaceAll(old, ":state:", ":other:")
	if a.Managed(old+x) == a.Managed(x+old) || a.Managed(old) == a.Managed(old+b) {
		t.Fatal("block order")
	}
	for _, s := range []string{"", old + old, e + b} {
		if why := a.ApplyStateUpdate(s, "x").Refused; why != "no_state_block" {
			t.Fatal(why)
		}
	}
	if why := a.ApplyStateUpdate(old, strings.Repeat("x", 2049)).Refused; why != "too_large" {
		t.Fatal(why)
	}
	if !a.Read(strings.Repeat("x", 65536)).Valid || a.Read(strings.Repeat("x", 65537)).Valid || a.Read("\xff").Valid {
		t.Fatal("invalid length or encoding")
	}
}
