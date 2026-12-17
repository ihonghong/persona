package codex

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// modelListParams is the typed model/list request. Field order matches the
// historical map encoding (encoding/json sorts map keys: cursor before
// includeHidden), so paged requests keep the identical wire bytes.
type modelListParams struct {
	Cursor        string `json:"cursor,omitempty"`
	IncludeHidden bool   `json:"includeHidden"`
}

type modelListReply struct {
	Data []struct {
		Model   string              `json:"model"`
		ID      string              `json:"id"`
		Default string              `json:"defaultReasoningEffort"`
		Tiers   []proto.ServiceTier `json:"serviceTiers"`
		Efforts []struct {
			Effort string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

// ModelCall invokes one app-server JSON-RPC method with an untyped result
// target. The node connection supplies the live wire call.
type ModelCall func(ctx context.Context, method string, params any, result any) error

// ReadModels reads model/list once per connection (hidden models too: a thread
// may run one) for the efforts each model takes. Best effort is left to the
// caller; a paging or call error is returned unchanged.
func ReadModels(ctx context.Context, call ModelCall) (map[string]ModelEfforts, error) {
	models := map[string]ModelEfforts{}
	cursor := ""
	for page := 0; page < 20; page++ {
		params := modelListParams{IncludeHidden: true}
		if cursor != "" {
			params.Cursor = cursor
		}
		var res modelListReply
		if err := call(ctx, "model/list", params, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Data {
			e := []string{}
			for _, x := range m.Efforts {
				if x.Effort != "" && !slices.Contains(e, x.Effort) {
					e = append(e, x.Effort)
				}
			}
			for _, k := range []string{m.Model, m.ID} {
				if k != "" {
					models[k] = NewModelEfforts(e, m.Default, m.Tiers)
				}
			}
		}
		if res.NextCursor == nil || *res.NextCursor == "" || *res.NextCursor == cursor {
			break
		}
		cursor = *res.NextCursor
	}
	return models, nil
}
