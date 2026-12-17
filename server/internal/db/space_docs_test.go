package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSpaceDocCAS(t *testing.T) {
	d, ctx := open(t), t.Context()
	v, err := d.InitSpaceDoc(ctx, SpaceDoc{Slug: "qa-plain", Source: "template", Digest: strings.Repeat("a", 64), Provisional: true})
	if err != nil || len(v.Epoch) != 32 || v.Revision != 1 {
		t.Fatal(v, err)
	}
	if _, err = d.ChangeSpaceDoc(ctx, v, v, "human", ""); !errors.Is(err, ErrSpaceDocProvisional) {
		t.Fatal(err)
	}
	if p, err := d.ProvisionalSpaces(ctx); err != nil || len(p) != 1 {
		t.Fatal(p, err)
	}
	v, err = d.ChangeSpaceDoc(ctx, v, v, "adopt", "")
	if err != nil || v.Provisional {
		t.Fatal(v, err)
	}
	base := v
	for i := 1; i <= 23; i++ {
		next := v
		next.Content, next.Digest, next.Source = fmt.Sprint(i), fmt.Sprintf("%064x", i), "human_edit"
		v, err = d.ChangeSpaceDoc(ctx, v, next, "human", "")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = d.ChangeSpaceDoc(ctx, base, v, "human", ""); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
	h, err := d.SpaceDocHistory(ctx, v.Slug)
	if err != nil || len(h) != 20 || h[19].Revision != 4 {
		t.Fatal(h, err)
	}
	if err = d.RotateSpaceEpoch(ctx, v.Slug, v.Epoch); err != nil {
		t.Fatal(err)
	}
	if err = d.RotateSpaceEpoch(ctx, v.Slug, v.Epoch); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
}
func TestSpaceNodeSync(t *testing.T) {
	d, ctx := open(t), t.Context()
	v, err := d.InitSpaceDoc(ctx, SpaceDoc{Slug: "qa-plain", Source: "imported_node", Machine: "node-a", Digest: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	next := v
	next.Content, next.Digest = "new", strings.Repeat("b", 64)
	next, err = d.ChangeSpaceDoc(ctx, v, next, "human", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.MarkSpaceSynced(ctx, v, "node-a"); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
	if err = d.MarkSpaceSynced(ctx, next, "node-b"); err != nil {
		t.Fatal(err)
	}
	for m, want := range map[string]string{"node-a": v.Digest, "node-b": next.Digest, "node-c": ""} {
		if got, err := d.SpaceNodeSync(ctx, v.Slug, m); err != nil || got != want {
			t.Fatal(m, got, err)
		}
	}
}
