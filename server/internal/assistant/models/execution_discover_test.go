package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDiscoveryBoundsExpandedEffortMetadata(t *testing.T) {
	var raw discoveredModel
	body := fmt.Sprintf(`{"id":"model","effort":{"levels":["high","xhigh"],"via":"model_suffix","suffix_format":%q}}`, strings.Repeat("{id}", proto.MaxModelIDLen))
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	m := raw.Model()
	if m.EffortWire == nil || len(m.EffortWire.Map) != 0 {
		t.Fatal("expanded an oversized suffix template")
	}
	raw.Effort.Suffix = "{id}-{level}"
	raw.Effort.Levels = nil
	for i := 0; i < 100; i++ {
		raw.Effort.Levels = append(raw.Effort.Levels, fmt.Sprintf("level%d", i))
	}
	if got := raw.Model(); len(got.Efforts) != discoveryMaxEfforts || len(got.EffortWire.Map) != discoveryMaxEfforts {
		t.Fatal("effort metadata was not bounded")
	}
}

func TestDiscoveryPagesAndContract(t *testing.T) {
	calls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/models" || r.URL.Query().Get("limit") != "100" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected request")
		}
		if calls == 1 {
			fmt.Fprint(w, `{"data":[{"id":"gemini-test","display_name":"Recommended","family":"gemini","protocols":[{"protocol":"anthropic_messages","tier":"bridged"}],"max_input_tokens":128000,"max_tokens":8192,"capabilities":{"tools":true,"thinking":true,"images":true},"effort":{"levels":["high","xhigh"],"default":"high","via":"model_suffix","suffix_format":"{id}-{level}"}}],"has_more":true,"last_id":"gemini-test"}`)
		} else {
			if r.URL.Query().Get("after_id") != "gemini-test" {
				t.Error("missing cursor")
			}
			fmt.Fprint(w, `{"data":[{"id":"plain"}],"has_more":false}`)
		}
	}))
	defer gateway.Close()
	models, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL+"/v1/models", "test-key", "bearer", "")
	if err != nil || calls != 2 || len(models) != 2 {
		t.Fatalf("calls=%d models=%+v err=%v", calls, models, err)
	}
	m := models[0]
	if m.Name != "Recommended" || m.ContextWindow != 128000 || m.MaxOutputTokens != 8192 || m.Caps == nil || !m.Caps.Tools || m.Edges[0].Tier != proto.EdgeBridgedExperimental || m.EffortWire.WireModel(m.Canonical, "xhigh") != "gemini-test-xhigh" {
		t.Fatalf("contract: %+v", m)
	}
	if models[1].Canonical != "plain" || models[1].Caps != nil || len(models[1].Edges) != 0 {
		t.Fatalf("standard gateway: %+v", models[1])
	}
}

func TestDiscoveryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"status", `private upstream detail`, 503},
		{"json", `{`, 200},
		{"missing_data", `{}`, 200},
		{"no_cursor", `{"data":[{"id":"m"}],"has_more":true}`, 200},
		{"cycle", `{"data":[{"id":"m"}],"has_more":true,"last_id":"same"}`, 200},
		{"size", `{"data":[],"padding":"` + strings.Repeat("x", discoveryMaxBytes) + `"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer gateway.Close()
			if _, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "secret", "", ""); err != errModelDiscovery {
				t.Fatalf("got %v", err)
			}
		})
	}
	t.Run("total_size", func(t *testing.T) {
		var calls atomic.Int32
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("limit") == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			n := calls.Add(1)
			fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":%t,"last_id":"m%d","padding":"%s"}`, n, n == 1, n, strings.Repeat("x", discoveryMaxBytes/2))
		}))
		defer gateway.Close()
		client := gateway.Client()
		tr := client.Transport.(*http.Transport).Clone()
		tr.DisableKeepAlives = true
		client.Transport = tr
		if _, err := fetchDiscoveredModels(t.Context(), client, gateway.URL, "", "", ""); err != errModelDiscovery || calls.Load() != 2 {
			t.Fatalf("cumulative response budget: calls=%d err=%v", calls.Load(), err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		defer gateway.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if _, err := fetchDiscoveredModels(ctx, gateway.Client(), gateway.URL, "secret", "", ""); err != errModelDiscovery {
			t.Fatal(err)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		reached := false
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
		defer target.Close()
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
		defer gateway.Close()
		_, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "secret", "", "")
		if err == nil || reached {
			t.Fatal("followed redirect")
		}
	})
	t.Run("pages", func(t *testing.T) {
		calls := 0
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":true,"last_id":"m%d"}`, calls, calls)
		}))
		defer gateway.Close()
		_, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "", "", "")
		if err == nil || calls != discoveryMaxPages {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})
}

func TestDiscoveryManualFieldsWin(t *testing.T) {
	current := []proto.ChannelModel{{Canonical: "m", Name: "My name", Caps: &proto.ModelCaps{Tools: true}}}
	upstream := []proto.ChannelModel{{Canonical: "m", Name: "Gateway", ContextWindow: 100, Caps: &proto.ModelCaps{Tools: false, Images: true}}, {Canonical: "new"}}
	got, owned := mergeOwnedDiscovery(current, nil, upstream, nil)
	if len(got) != 2 || got[0].Name != "My name" || got[0].ContextWindow != 100 || !got[0].Caps.Tools || got[0].Caps.Images {
		t.Fatalf("first merge %+v", got)
	}
	got[0].ContextWindow = 200 // owner overrides discovered field
	got[0].Caps.Images = false // owner removes discovered field
	next := []proto.ChannelModel{{Canonical: "m", Name: "Renamed", ContextWindow: 300, MaxOutputTokens: 50, Caps: &proto.ModelCaps{Tools: false, Images: true}}}
	got, _ = mergeOwnedDiscovery(got, upstream, next, owned)
	if got[0].Name != "My name" || got[0].ContextWindow != 200 || got[0].MaxOutputTokens != 50 || got[0].Caps.Images {
		t.Fatalf("refresh overwrote owner: %+v %+v", got[0], got[0].Caps)
	}
}

func TestDiscoveryPreservesMatchingManualValue(t *testing.T) {
	first := []proto.ChannelModel{{Canonical: "m", Name: "Same"}}
	got, owned := mergeOwnedDiscovery(first, nil, first, nil)
	got, _ = mergeOwnedDiscovery(got, first, []proto.ChannelModel{{Canonical: "m", Name: "Changed"}}, owned)
	if got[0].Name != "Same" {
		t.Fatal("matching manual field lost ownership")
	}
}

func TestDiscoveryConfigurationValidation(t *testing.T) {
	endpoints := []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}}
	for _, d := range []*proto.ModelDiscover{
		{Path: "//other.example.com/v1/models"}, {Path: "https://other.example.com/v1/models"},
		{Path: "/v1/models", Refresh: "1h"}, {Path: "/v1/models", Protocol: proto.ProtocolAnthropicMessages},
	} {
		if validModelDiscover(d, endpoints) {
			t.Fatalf("accepted unsafe discovery: %+v", d)
		}
	}
	if !validModelDiscover(&proto.ModelDiscover{Refresh: "manual"}, endpoints) {
		t.Fatal("default path rejected")
	}
}

func TestDiscoveryEndpointDeepSeekOfficialMessagesBase(t *testing.T) {
	cases := []struct {
		name     string
		channel  StoredChannel
		expected string
	}{
		{
			name: "deepseek anthropic default path",
			channel: StoredChannel{
				BaseURL:   "https://api.deepseek.com/anthropic",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://api.deepseek.com/models",
		},
		{
			name: "deepseek anthropic v1 default path",
			channel: StoredChannel{
				BaseURL:   "https://api.deepseek.com/anthropic/v1",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://api.deepseek.com/models",
		},
		{
			name: "deepseek anthropic trailing slash with query",
			channel: StoredChannel{
				BaseURL:     "https://api.deepseek.com/anthropic/",
				Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
				ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/v1/models?limit=50"}},
			},
			expected: "https://api.deepseek.com/models?limit=50",
		},
		{
			name: "deepseek explicit custom path stays origin-relative",
			channel: StoredChannel{
				BaseURL:     "https://api.deepseek.com/anthropic",
				Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
				ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/custom/models"}},
			},
			expected: "https://api.deepseek.com/custom/models",
		},
		{
			name: "other gateway anthropic prefix stays untouched",
			channel: StoredChannel{
				BaseURL:   "https://gateway.example.com/anthropic",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://gateway.example.com/anthropic/v1/models",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := discoveryEndpoint(tc.channel)
			if err != nil {
				t.Fatalf("discoveryEndpoint(%s): %v", tc.name, err)
			}
			if got != tc.expected {
				t.Fatalf("discoveryEndpoint(%s) = %q, want %q", tc.name, got, tc.expected)
			}
		})
	}
}
