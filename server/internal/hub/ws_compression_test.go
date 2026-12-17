package hub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestServeWSCompressionNegotiation(t *testing.T) {
	h := newPublicTestHub(t)
	server := httptest.NewServer(h.routes())
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/v1/ws?token=" + h.cfg.Token + "&client_protocol=2&min_hub_protocol=1"

	cases := []struct {
		name           string
		mode           websocket.CompressionMode
		wantCompressed bool
	}{
		{"no_context_takeover", websocket.CompressionNoContextTakeover, true},
		{"context_takeover", websocket.CompressionContextTakeover, true},
		{"disabled", websocket.CompressionDisabled, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{CompressionMode: tc.mode})
			if err != nil {
				t.Fatalf("dial %s: %v", tc.name, err)
			}
			defer conn.CloseNow()

			ext := resp.Header.Get("Sec-WebSocket-Extensions")
			if tc.wantCompressed {
				if !strings.Contains(ext, "permessage-deflate") ||
					!strings.Contains(ext, "client_no_context_takeover") ||
					!strings.Contains(ext, "server_no_context_takeover") {
					t.Fatalf("Sec-WebSocket-Extensions = %q, want permessage-deflate with no_context_takeover", ext)
				}
			} else if ext != "" {
				t.Fatalf("Sec-WebSocket-Extensions = %q, want empty when client disables compression", ext)
			}

			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read hello: %v", err)
			}
			var hello struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &hello); err != nil || hello.Type != "hello" {
				t.Fatalf("hello payload = %s, err = %v", data, err)
			}
		})
	}
}
