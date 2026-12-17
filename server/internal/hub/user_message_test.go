package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionModesErrorsCarryMachineUserMessage(t *testing.T) {
	cases := []struct {
		name       string
		offline    bool
		rpcErr     error
		wantStatus int
		wantCode   string
		wantKey    string
	}{
		{
			name:       "uncoded 502 internal",
			rpcErr:     errors.New("unexpected failure"),
			wantStatus: http.StatusBadGateway,
			wantCode:   "internal",
			wantKey:    "apierr-apierr.computer_failed",
		},
		{
			name:       "machine offline 503",
			offline:    true,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "node_unreachable",
			wantKey:    "apierr-apierr.computer_offline",
		},
		{
			name:       "connection reconnecting 503",
			rpcErr:     deviceError("box", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: apierr.ErrReconnecting.Error()}),
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "node_reconnecting",
			wantKey:    "apierr-apierr.computer_reconnecting",
		},
		{
			name:       "connection dropped mid-call 502",
			rpcErr:     deviceError("box", &rpc.Error{Code: devicewire.CodeNodeClosed, Message: rpc.ErrClosed.Error()}),
			wantStatus: http.StatusBadGateway,
			wantCode:   "node_unreachable",
			wantKey:    "apierr-apierr.computer_unreachable",
		},
		{
			name:       "stopped agent 409",
			rpcErr:     &rpc.Error{Code: proto.CodeModesNotRunning, Message: "not running", Data: json.RawMessage(`{"delivered":"none"}`)},
			wantStatus: http.StatusConflict,
			wantCode:   proto.CodeModesNotRunning,
			wantKey:    "apierr-apierr.modes_not_running_machine",
		},
		{
			name:       "bypass unavailable 409",
			rpcErr:     &rpc.Error{Code: proto.CodeModesBypassUnavailable, Message: "bypass unavailable", Data: json.RawMessage(`{"delivered":"none"}`)},
			wantStatus: http.StatusConflict,
			wantCode:   proto.CodeModesBypassUnavailable,
			wantKey:    "apierr-apierr.modes_bypass_unavailable_machine",
		},
		{
			name:       "process unknown 409",
			rpcErr:     &rpc.Error{Code: proto.CodeModesProcessUnknown, Message: "process unknown", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
			wantStatus: http.StatusConflict,
			wantCode:   proto.CodeModesProcessUnknown,
			wantKey:    "apierr-apierr.modes_process_unknown_machine",
		},
	}

	for _, tc := range cases {
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
			t.Run(tc.name+"/"+string(lang), func(t *testing.T) {
				h := newTestHub(t)
				modelsNode(t, h, MachineConfig{ID: "box", Name: "Linux Box"}, func(method string, _ map[string]any) (any, error) {
					if method == "session.modes" {
						return nil, tc.rpcErr
					}
					return map[string]any{}, nil
				})
				if tc.offline {
					m := h.byID["box"]
					m.mu.Lock()
					m.peer = nil
					m.mu.Unlock()
				}

				req := httptest.NewRequest("POST", "/api/v1/sessions/box/s1/modes", strings.NewReader(`{"permission_mode":"bypassPermissions"}`))
				req.RemoteAddr = "127.0.0.1:12345"
				req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}, "Accept-Language": {string(lang)}}
				rec := httptest.NewRecorder()
				h.routes().ServeHTTP(rec, req)

				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
				}
				var out map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatalf("invalid JSON %q: %v", rec.Body.String(), err)
				}
				if out["code"] != tc.wantCode {
					t.Fatalf("code = %v, want %q; body = %v", out["code"], tc.wantCode, out)
				}
				if out["machine_name"] != "Linux Box" {
					t.Fatalf("machine_name = %v, want Linux Box; body = %v", out["machine_name"], out)
				}
				wantUM := i18n.T(lang, tc.wantKey, i18n.Args{"machine": "Linux Box"})
				if out["user_message"] != wantUM {
					t.Fatalf("user_message = %q, want %q", out["user_message"], wantUM)
				}
				if rec.Header().Get("X-Request-Id") == "" {
					t.Errorf("missing X-Request-Id header")
				}
			})
		}
	}
}
