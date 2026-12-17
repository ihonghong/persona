package ai

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func captureProtocolBody(t *testing.T, api string) (<-chan map[string]any, string) {
	t.Helper()
	if api != "gemini" {
		return captureRequestBody(t, api)
	}
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		got <- m
		_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}]}`)
	}))
	t.Cleanup(srv.Close)
	return got, srv.URL
}

func floatPtr(v float64) *float64 { return &v }

func TestRequestTemperatureWire(t *testing.T) {
	t.Run("nil omits temperature across all four protocols", func(t *testing.T) {
		for _, tc := range []struct {
			api   string
			model string
		}{
			{"messages", "claude-haiku-5-5"},
			{"chat", "fast-chat-model"},
			{"responses", "fast-responses-model"},
			{"gemini", "gemini-2.5-flash"},
		} {
			t.Run(tc.api, func(t *testing.T) {
				got, base := captureProtocolBody(t, tc.api)
				c := New(Config{API: tc.api, BaseURL: base, APIKey: "k", Model: tc.model})
				req := shortRequest(true)
				if _, err := c.Chat(context.Background(), req); err != nil {
					t.Fatalf("Chat(%s): %v", tc.api, err)
				}
				body := <-got
				if tc.api == "gemini" {
					if cfg, ok := body["generationConfig"].(map[string]any); ok {
						if _, has := cfg["temperature"]; has {
							t.Fatalf("gemini emitted temperature when nil: %v", cfg)
						}
					}
					return
				}
				if _, has := body["temperature"]; has {
					t.Fatalf("%s emitted temperature when nil: %v", tc.api, body)
				}
			})
		}
	})

	t.Run("non-nil emits temperature across all four protocols including zero", func(t *testing.T) {
		for _, tempVal := range []float64{0.3, 0.0} {
			for _, tc := range []struct {
				api   string
				model string
			}{
				{"messages", "claude-haiku-5-5"},
				{"chat", "fast-chat-model"},
				{"responses", "fast-responses-model"},
				{"gemini", "gemini-2.5-flash"},
			} {
				got, base := captureProtocolBody(t, tc.api)
				c := New(Config{API: tc.api, BaseURL: base, APIKey: "k", Model: tc.model})
				req := shortRequest(true)
				req.Temperature = floatPtr(tempVal)
				if _, err := c.Chat(context.Background(), req); err != nil {
					t.Fatalf("Chat(%s, %.1f): %v", tc.api, tempVal, err)
				}
				body := <-got
				if tc.api == "gemini" {
					cfg, _ := body["generationConfig"].(map[string]any)
					if gotTemp, ok := cfg["temperature"].(float64); !ok || gotTemp != tempVal {
						t.Fatalf("gemini generationConfig.temperature = %#v, want %.1f (body=%v)", cfg["temperature"], tempVal, body)
					}
					continue
				}
				if gotTemp, ok := body["temperature"].(float64); !ok || gotTemp != tempVal {
					t.Fatalf("%s temperature = %#v, want %.1f (body=%v)", tc.api, body["temperature"], tempVal, body)
				}
			}
		}
	})

	t.Run("gemini emits generationConfig with temperature even when MaxTokens is zero", func(t *testing.T) {
		got, base := captureProtocolBody(t, "gemini")
		c := New(Config{API: "gemini", BaseURL: base, APIKey: "k", Model: "gemini-2.5-flash"})
		req := Request{
			System:      "rewrite",
			Messages:    []Message{{Role: RoleUser, Content: "hello"}},
			Temperature: floatPtr(0.25),
		}
		if _, err := c.Chat(context.Background(), req); err != nil {
			t.Fatalf("Chat(gemini): %v", err)
		}
		body := <-got
		cfg, _ := body["generationConfig"].(map[string]any)
		if gotTemp, ok := cfg["temperature"].(float64); !ok || gotTemp != 0.25 {
			t.Fatalf("gemini generationConfig = %#v, want temperature=0.25", cfg)
		}
		if _, hasMax := cfg["maxOutputTokens"]; hasMax {
			t.Fatalf("unexpected maxOutputTokens when MaxTokens=0: %v", cfg)
		}
	})

	t.Run("messages omits temperature when extended thinking is active or mandatory", func(t *testing.T) {
		cases := []struct {
			name            string
			model           string
			reasoningEffort string
			disableThinking bool
		}{
			{"explicit high effort", "claude-haiku-5-5", "high", false},
			{"mandatory thinking opus-5-5 with disable", "claude-opus-5-5", "", true},
			{"mandatory thinking sonnet-5-5 with disable", "claude-sonnet-5-5", "", true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, base := captureProtocolBody(t, "messages")
				c := New(Config{API: "messages", BaseURL: base, APIKey: "k", Model: tc.model, ReasoningEffort: tc.reasoningEffort})
				req := shortRequest(tc.disableThinking)
				req.Temperature = floatPtr(0.3)
				if _, err := c.Chat(context.Background(), req); err != nil {
					t.Fatalf("Chat: %v", err)
				}
				body := <-got
				if _, has := body["temperature"]; has {
					t.Fatalf("%s must omit temperature when thinking is active: %v", tc.name, body)
				}
			})
		}
	})

	t.Run("responses omits temperature when reasoning effort is active", func(t *testing.T) {
		got, base := captureProtocolBody(t, "responses")
		c := New(Config{API: "responses", BaseURL: base, APIKey: "k", Model: "reasoning-model", ReasoningEffort: "high"})
		req := shortRequest(false)
		req.Temperature = floatPtr(0.3)
		if _, err := c.Chat(context.Background(), req); err != nil {
			t.Fatalf("Chat(responses): %v", err)
		}
		body := <-got
		if _, has := body["temperature"]; has {
			t.Fatalf("responses must omit temperature when reasoning effort is high: %v", body)
		}
	})

	t.Run("non-finite and out-of-range temperatures are safely ignored per protocol", func(t *testing.T) {
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.1, 2.5} {
			for _, tc := range []struct {
				api   string
				model string
			}{
				{"messages", "claude-haiku-5-5"},
				{"chat", "fast-model"},
				{"responses", "fast-responses-model"},
				{"gemini", "gemini-2.5-flash"},
			} {
				got, base := captureProtocolBody(t, tc.api)
				c := New(Config{API: tc.api, BaseURL: base, APIKey: "k", Model: tc.model})
				req := shortRequest(true)
				req.Temperature = floatPtr(bad)
				if _, err := c.Chat(context.Background(), req); err != nil {
					t.Fatalf("Chat(%s, %v): %v", tc.api, bad, err)
				}
				body := <-got
				if tc.api == "gemini" {
					if cfg, ok := body["generationConfig"].(map[string]any); ok {
						if _, has := cfg["temperature"]; has {
							t.Fatalf("gemini emitted out-of-range temperature %v: %v", bad, cfg)
						}
					}
					continue
				}
				if _, has := body["temperature"]; has {
					t.Fatalf("%s emitted out-of-range temperature %v: %v", tc.api, bad, body)
				}
			}
		}

		// 1.5 is allowed on OpenAI Chat/Responses and Gemini (0..2), but omitted on Anthropic Messages (0..1).
		for _, tc := range []struct {
			api      string
			model    string
			wantEmit bool
		}{
			{"messages", "claude-haiku-5-5", false},
			{"chat", "fast-model", true},
			{"responses", "fast-responses-model", true},
			{"gemini", "gemini-2.5-flash", true},
		} {
			got, base := captureProtocolBody(t, tc.api)
			c := New(Config{API: tc.api, BaseURL: base, APIKey: "k", Model: tc.model})
			req := shortRequest(true)
			req.Temperature = floatPtr(1.5)
			if _, err := c.Chat(context.Background(), req); err != nil {
				t.Fatalf("Chat(%s, 1.5): %v", tc.api, err)
			}
			body := <-got
			var has bool
			if tc.api == "gemini" {
				cfg, _ := body["generationConfig"].(map[string]any)
				_, has = cfg["temperature"]
			} else {
				_, has = body["temperature"]
			}
			if has != tc.wantEmit {
				t.Fatalf("%s temperature=1.5 emitted=%v, want %v (body=%v)", tc.api, has, tc.wantEmit, body)
			}
		}
	})

	t.Run("chat completions omits temperature when reasoning effort is active", func(t *testing.T) {
		got, base := captureProtocolBody(t, "chat")
		c := New(Config{API: "chat", BaseURL: base, APIKey: "k", Model: "reasoning-model", ReasoningEffort: "high"})
		req := shortRequest(false)
		req.Temperature = floatPtr(0.3)
		if _, err := c.Chat(context.Background(), req); err != nil {
			t.Fatalf("Chat(chat): %v", err)
		}
		body := <-got
		if _, has := body["temperature"]; has {
			t.Fatalf("chat completions must omit temperature when reasoning effort is high: %v", body)
		}
	})

	t.Run("effort-drop 400 retry strips temperature across messages, responses, and chat completions", func(t *testing.T) {
		cases := []struct {
			name        string
			api         string
			model       string
			rejectBody  string
			successBody string
			contentType string
		}{
			{
				name:        "messages",
				api:         "messages",
				model:       "claude-haiku-5-5",
				rejectBody:  `{"type":"error","error":{"type":"invalid_request_error","message":"thinking: Extra inputs are not permitted"}}`,
				successBody: `{"id":"m1","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
				contentType: "application/json",
			},
			{
				name:        "responses",
				api:         "responses",
				model:       "gpt-5-mini",
				rejectBody:  `{"error":{"code":"unsupported_value","param":"reasoning.effort","message":"Unsupported value: 'none' is not supported for reasoning.effort"}}`,
				successBody: "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n",
				contentType: "text/event-stream",
			},
			{
				name:        "chat",
				api:         "chat",
				model:       "gpt-5-mini",
				rejectBody:  `{"error":{"message":"Unknown parameter: 'reasoning_effort'"}}`,
				successBody: "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
				contentType: "text/event-stream",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var bodies []map[string]any
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					var m map[string]any
					_ = json.Unmarshal(raw, &m)
					bodies = append(bodies, m)
					if len(bodies) == 1 {
						w.Header().Set("content-type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, tc.rejectBody)
						return
					}
					w.Header().Set("content-type", tc.contentType)
					_, _ = io.WriteString(w, tc.successBody)
				}))
				defer srv.Close()

				c := New(Config{API: tc.api, BaseURL: srv.URL, APIKey: "k-" + tc.name, Model: tc.model})
				req := shortRequest(true)
				req.Temperature = floatPtr(0.3)
				if _, err := c.Chat(context.Background(), req); err != nil {
					t.Fatalf("Chat(%s) retry failed: %v", tc.api, err)
				}
				if len(bodies) != 2 {
					t.Fatalf("%s expected 2 HTTP attempts (reject + retry), got %d", tc.api, len(bodies))
				}
				if _, hadFirst := bodies[0]["temperature"]; !hadFirst {
					t.Fatalf("%s expected temperature on first attempt: %v", tc.api, bodies[0])
				}
				if _, hasRetry := bodies[1]["temperature"]; hasRetry {
					t.Fatalf("%s retry after dropping effort must strip temperature: %v", tc.api, bodies[1])
				}
			})
		}
	})
}
