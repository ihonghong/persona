package orcahost

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func testComposer(t *testing.T) (*orcarttest.Fake, Composer) {
	t.Helper()
	fake := orcarttest.New(t)
	fake.SetStatus(map[string]any{"capabilities": []string{"worktree.open-existing-branch.v2-request.v1"}})
	fake.SetWorktrees(orcarttest.Worktree("repo1::/work", "/work", "dev"))
	host := testHost(fake)
	return fake, func(ctx context.Context, kind, id string) (*Host, Worktree, []Worktree, func(), error) {
		selected, trees, err := host.ComposerWorkspace(ctx, id)
		return host, selected, trees, nil, err
	}
}

func querySources(t *testing.T, composer Composer, query string) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"query": query})
	result, err := composer.Sources(t.Context(), "orca", "repo1::/work", raw)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	err = json.Unmarshal(data, &response)
	return response, err
}

func TestWorktreeComposerPresetValidationAndSave(t *testing.T) {
	fake, composer := testComposer(t)
	save := func(name, directories string) error {
		raw, _ := json.Marshal(map[string]string{"name": name, "directories": directories})
		_, err := composer.SavePreset(t.Context(), "orca", "repo1::/work", raw)
		return err
	}
	fake.Handle("repo.saveSparsePreset", func(p map[string]any) any { return map[string]any{"preset": p} })
	for _, directories := range []string{"../secret", "/outside", "web/../../secret", "web/../.git", "C:\\outside"} {
		if err := save("Frontend", directories); err == nil {
			t.Fatalf("accepted unsafe preset: %s", directories)
		}
	}
	if err := save(" Frontend ", "web\nshared/components"); err != nil {
		t.Fatal(err)
	}
	if fake.Count("repo.saveSparsePreset") != 1 {
		t.Fatal("invalid directories reached Orca")
	}
	p := fake.Params("repo.saveSparsePreset")[0]
	if p["repo"] != "id:repo1" || p["name"] != "Frontend" || len(p["directories"].([]any)) != 2 {
		t.Fatal(p)
	}
}

func TestWorktreeComposerSourceSearchPreservesColonQueries(t *testing.T) {
	fake, composer := testComposer(t)
	fake.Handle("github.listWorkItems", func(p map[string]any) any {
		return map[string]any{"items": []any{map[string]any{"type": "issue", "number": 42, "title": "Search result"}}}
	})
	for _, tc := range []struct{ query, want string }{
		{"bug: login", "bug: login"},
		{"feat: nested worktrees", "feat: nested worktrees"},
		{"is:open login", "is:open login"},
		{"docs: https://github.com/example/app/pull/42", "docs: https://github.com/example/app/pull/42"},
		{"  fix: startup  ", "fix: startup"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			before := fake.Count("github.listWorkItems")
			res, err := querySources(t, composer, tc.query)
			if err != nil || len(res["items"].([]any)) != 1 {
				t.Fatalf("source search %q: %v %v", tc.query, res, err)
			}
			calls := fake.Params("github.listWorkItems")
			if len(calls) != before+1 || calls[before]["query"] != tc.want || calls[before]["repo"] != "id:repo1" {
				t.Fatalf("source search changed query or project: %v", calls)
			}
		})
	}
	if fake.Count("github.workItem") != 0 {
		t.Fatal("keyword search must not resolve a numbered source")
	}
}

func TestWorktreeComposerSourceRejectsMalformedURLs(t *testing.T) {
	fake, composer := testComposer(t)
	fake.Handle("github.listWorkItems", func(p map[string]any) any {
		return map[string]any{"items": []any{}}
	})
	for _, query := range []string{"https://%zz", "https://github.com/example/app/wiki/42"} {
		if _, err := querySources(t, composer, query); err == nil {
			t.Fatalf("invalid source URL accepted: %q", query)
		}
	}
	if fake.Count("github.listWorkItems") != 0 || fake.Count("github.workItem") != 0 {
		t.Fatal("invalid source URL reached GitHub lookup")
	}
}

func TestWorktreeComposerSourcesAreRealAndRepositoryBound(t *testing.T) {
	fake, composer := testComposer(t)
	fake.Handle("github.workItem", func(p map[string]any) any {
		return map[string]any{"type": "pr", "number": 42, "title": "Review", "url": "https://github.com/example/app/pull/42"}
	})
	for _, query := range []string{"42", "#42", "https://github.com/example/app/pull/42", "HTTPS://github.com/example/app/pull/42"} {
		res, err := querySources(t, composer, query)
		if err != nil || len(res["items"].([]any)) != 1 {
			t.Fatalf("source query %s: %v %v", query, res, err)
		}
	}
	if _, err := querySources(t, composer, "https://github.com/example/other/pull/42"); err == nil {
		t.Fatal("foreign source URL accepted")
	}
	fake.Handle("github.listWorkItems", func(p map[string]any) any {
		return map[string]any{"items": []any{}, "errors": map[string]any{"prs": map[string]any{"message": "unavailable"}}}
	})
	res, err := querySources(t, composer, "review")
	if err != nil || res["warning"] == nil {
		t.Fatalf("provider failure hidden: %v %v", res, err)
	}
}
