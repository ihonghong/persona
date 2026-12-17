package codex

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReadModelsPagingAndParse(t *testing.T) {
	var params []any
	call := func(_ context.Context, method string, p any, out any) error {
		if method != "model/list" {
			t.Fatalf("method %q", method)
		}
		params = append(params, p)
		if len(params) == 1 {
			payload := `{"data":[{"model":"gpt-x","id":"gpt-x-id","defaultReasoningEffort":"medium",` +
				`"supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"low"}]}],` +
				`"nextCursor":"next"}`
			return json.Unmarshal([]byte(payload), out)
		}
		return nil
	}
	models, err := ReadModels(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	if len(params) != 2 {
		t.Fatalf("expected paging call, got %d", len(params))
	}
	first := models["gpt-x"]
	if len(first.levels) != 2 || first.def != "medium" {
		t.Fatalf("parsed model wrong: %+v", first)
	}
	if _, ok := models["gpt-x-id"]; !ok {
		t.Fatal("model id alias missing")
	}
	raw, _ := json.Marshal(params[1])
	if string(raw) != `{"cursor":"next","includeHidden":true}` {
		t.Fatalf("paging params wire bytes changed: %s", raw)
	}
	firstPage, _ := json.Marshal(params[0])
	if string(firstPage) != `{"includeHidden":true}` {
		t.Fatalf("first-page params wire bytes changed: %s", firstPage)
	}
}

func TestReadModelsCallError(t *testing.T) {
	want := errors.New("boom")
	_, err := ReadModels(context.Background(), func(context.Context, string, any, any) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}
