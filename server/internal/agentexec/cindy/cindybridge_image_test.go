package cindy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Cindy has no image-input contract. Sending or starting with pictures must refuse explicitly, never answer ok after
// dropping them (#11084).
func TestCindyImageInputIsExplicitlyUnsupported(t *testing.T) {
	b := &cindyBridge{}
	for _, method := range []string{"session.send", "session.start"} {
		params, _ := json.Marshal(map[string]any{
			"session_id": "s1", "text": "read this", "prompt": "read this",
			"images": []map[string]any{{"mime": "image/png", "data": "aW1hZ2U="}},
		})
		_, err := b.request(context.Background(), method, params)
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "image_input_unsupported" || !strings.Contains(rpcErr.Message, "does not support image input") {
			t.Fatalf("%s: %v, want image_input_unsupported", method, err)
		}
	}
}
