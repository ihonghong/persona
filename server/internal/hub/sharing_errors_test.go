package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sharingErrorMemStore struct {
	*adminOwnerMemStore
	routes        map[string]db.ShareRoute
	binding       db.OwnerBinding
	tokHash       string
	unenrolledHsh string
}

var _ shareRoutingStore = (*sharingErrorMemStore)(nil)

func (s *sharingErrorMemStore) TouchDeviceToken(context.Context, string) error { return nil }
func (s *sharingErrorMemStore) DeviceTokenByHash(_ context.Context, hash string) (*db.DeviceToken, error) {
	switch hash {
	case s.tokHash:
		return &db.DeviceToken{ID: "dev-1", Name: "Synthetic Phone", Role: roleFull, Kind: "phone"}, nil
	case s.unenrolledHsh:
		return &db.DeviceToken{ID: "dev-unenrolled", Name: "Unenrolled Phone", Role: roleFull, Kind: "phone"}, nil
	default:
		return nil, nil
	}
}

func (s *sharingErrorMemStore) ShareRouting(_ context.Context, issuer, machine, manager string) (db.ShareRoute, error) {
	route, ok := s.routes[machine]
	if !ok || route.Authority.Issuer != issuer || route.Authority.Machine != machine || route.Manager != manager {
		return db.ShareRoute{}, errors.New("no route")
	}
	return route, nil
}
func (s *sharingErrorMemStore) EnsureManagerShareHandle(_ context.Context, manager string) ([]byte, error) {
	for _, route := range s.routes {
		if route.Manager == manager {
			return route.Handle, nil
		}
	}
	return nil, errors.New("unknown manager")
}
func (s *sharingErrorMemStore) RetireShareMachine(context.Context, string, string) error { return nil }
func (s *sharingErrorMemStore) ShareManagerByHandle(_ context.Context, handle []byte) (string, error) {
	for _, route := range s.routes {
		if string(handle) == string(route.Handle) {
			return route.Manager, nil
		}
	}
	return "", errors.New("unknown handle")
}
func (s *sharingErrorMemStore) VerifyShareAuthority(_ context.Context, manager string, a devicewire.ShareAuthority) error {
	route, ok := s.routes[a.Machine]
	if !ok || manager != route.Manager || a != route.Authority {
		return errors.New("stale authority")
	}
	return nil
}
func (s *sharingErrorMemStore) AdmitOwner(_ context.Context, issuer, tokenHash string) (db.OwnerBinding, func(), error) {
	if issuer != s.binding.Issuer || tokenHash != s.tokHash || s.binding.Subject == nil || *s.binding.Subject == "" {
		return db.OwnerBinding{}, nil, errors.New("not enrolled")
	}
	return s.binding, func() {}, nil
}

func TestHubSharingErrorClassificationAndLocalization(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h, _, mux := adminTestHub(t)
	h.public.id = "00000000-0000-4000-8000-000000000041"
	const (
		mid          = "synthetic-box"
		meshMid      = "synthetic-mesh-box"
		sid          = "synthetic-session"
		assistantSid = "synthetic-assistant-session"
		deviceToken  = "synthetic-device-token"
		subject      = "00000000-0000-4000-8000-000000000401"
	)
	subCopy := subject
	handle := []byte("0123456789abcdef")
	route := db.ShareRoute{
		Manager: devicesOwner,
		Handle:  handle,
		Authority: devicewire.ShareAuthority{
			Issuer:     h.public.id,
			Machine:    mid,
			Generation: "gen-1",
		},
	}
	meshRoute := db.ShareRoute{
		Manager: devicesOwner,
		Handle:  handle,
		Authority: devicewire.ShareAuthority{
			Issuer:     h.public.id,
			Machine:    meshMid,
			Generation: "gen-mesh",
		},
	}
	adminStore := newAdminOwnerMemStore()
	adminStore.subjects[h.public.id] = []db.OwnerSubject{{Subject: subject, Label: "Primary Owner", Revision: 1}}
	store := &sharingErrorMemStore{
		adminOwnerMemStore: adminStore,
		routes: map[string]db.ShareRoute{
			mid:     route,
			meshMid: meshRoute,
		},
		tokHash:       hashToken(deviceToken),
		unenrolledHsh: hashToken("unenrolled-token"),
		binding: db.OwnerBinding{
			CredentialID: "dev-1",
			Issuer:       h.public.id,
			Subject:      &subCopy,
			Revision:     1,
		},
	}
	h.store = store
	m := &Machine{
		hub: h,
		cfg: MachineConfig{ID: mid, Name: "Synthetic Box", Kind: "local"},
		sessions: []proto.Session{
			{MachineID: mid, SessionID: sid, Title: "Agent session", Agent: "claude"},
			{MachineID: mid, SessionID: assistantSid, Title: "Main Assistant", Assistant: true},
		},
	}
	meshM := &Machine{
		hub:     h,
		cfg:     MachineConfig{ID: meshMid, Name: "Mesh Carried Box", Kind: viaHub},
		derived: true,
		online:  true,
		sessions: []proto.Session{
			{MachineID: meshMid, SessionID: sid, Title: "Remote session"},
		},
	}
	h.cfg.Machines = []MachineConfig{m.cfg} // only direct machine is in hub.json/knownEntries
	h.machines = []*Machine{m, meshM}
	h.byID[mid] = m
	h.byID[meshMid] = meshM

	// Verify the root cause: devicesConfigFor issues ShareAuthorities only for direct known entries, not derived mesh-carried machines.
	cfgFor := h.devicesConfigFor(devicesOwner)
	if _, ok := cfgFor.ShareAuthorities[mid]; !ok {
		t.Fatalf("direct machine %q missing from devicesConfigFor ShareAuthorities", mid)
	}
	if _, ok := cfgFor.ShareAuthorities[meshMid]; ok {
		t.Fatalf("derived mesh machine %q unexpectedly received ShareAuthority without trust-model approval", meshMid)
	}

	hubIn, managerOut := io.Pipe()
	managerIn, hubOut := io.Pipe()
	hp, mp := rpc.New("test-hub", hubOut), rpc.New("test-manager", managerOut)
	var mu sync.Mutex
	var replyStatus int
	var replyBody []byte
	var managerCalls int
	var lastReq assistantwire.HTTPRequest
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected method")
		}
		mu.Lock()
		managerCalls++
		lastReq = req
		st := replyStatus
		body := append([]byte(nil), replyBody...)
		mu.Unlock()
		return assistantwire.HTTPResponse{Status: st, Body: body}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, managerIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		hubIn.Close()
		managerIn.Close()
		hubOut.Close()
		managerOut.Close()
	})
	h.bus.current = map[string]*busConn{
		devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}},
	}

	lanAddr := ip4(192, 168, 1, 20) + ":1"
	admin := signedIn(t, mux, lanAddr)

	adminCall := func(method, path, lang, body string) (int, map[string]any, string) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		r := httptest.NewRequest(method, path, reader)
		r.RemoteAddr = lanAddr
		r.Header.Set("Accept-Language", lang)
		if method != http.MethodGet {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Persona-CSRF", admin.csrf)
		}
		if admin.cookie != nil {
			r.AddCookie(admin.cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("admin %s %s invalid JSON: %d %q", method, path, w.Code, w.Body.String())
		}
		return w.Code, out, w.Body.String()
	}

	adminInspect := func(lang string) (int, map[string]any, string) {
		t.Helper()
		return adminCall(http.MethodGet, "/api/v1/admin/sessions/"+mid+"/"+sid+"/ownership-inspection", lang, "")
	}

	deviceCall := func(path, lang, token string) (int, map[string]any, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = lanAddr
		r.Header.Set(ManagerHeader, devicesOwner)
		r.Header.Set("Accept-Language", lang)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-Persona-Client-Protocol", "2")
			r.Header.Set("X-Persona-Min-Hub-Protocol", "1")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("device call %s invalid JSON: %d %q", path, w.Code, w.Body.String())
		}
		return w.Code, out, w.Body.String()
	}

	// 1. Admin ownership-inspection preserves all four classes + localizes error text in en, zh-Hans, ja without echoing raw upstream errors.
	cases := []struct {
		name       string
		status     int
		code       string
		wantStatus int
		wantCode   string
		wantEn     string
		wantZh     string
		wantJa     string
	}{
		{
			name:       "source_unsupported",
			status:     http.StatusConflict,
			code:       "source_unsupported",
			wantStatus: http.StatusConflict,
			wantCode:   "source_unsupported",
			wantEn:     "This kind of conversation can't be shared",
			wantZh:     "这类会话不支持分享",
			wantJa:     "この種類の会話は共有できません",
		},
		{
			name:       "source_incomplete",
			status:     http.StatusConflict,
			code:       "source_incomplete",
			wantStatus: http.StatusConflict,
			wantCode:   "source_incomplete",
			wantEn:     "This kind of conversation can't be shared",
			wantZh:     "这类会话不支持分享",
			wantJa:     "この種類の会話は共有できません",
		},
		{
			name:       "node_outdated",
			status:     http.StatusConflict,
			code:       proto.CodeNodeOutdated,
			wantStatus: http.StatusConflict,
			wantCode:   proto.CodeNodeOutdated,
			wantEn:     "Persona on this computer needs an update",
			wantZh:     "这台电脑上的 Persona 需要更新",
			wantJa:     "このコンピューターの Persona の更新が必要です",
		},
		{
			name:       "machine_offline",
			status:     http.StatusServiceUnavailable,
			code:       devicewire.CodeMachineOffline,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   devicewire.CodeMachineOffline,
			wantEn:     "This computer is currently unavailable",
			wantZh:     "电脑当前不可用",
			wantJa:     "コンピューターは現在利用できません",
		},
		{
			name:       "mesh_machine_unsupported",
			status:     http.StatusConflict,
			code:       "mesh_machine_unsupported",
			wantStatus: http.StatusConflict,
			wantCode:   "mesh_machine_unsupported",
			wantEn:     "connected through another Persona server",
			wantZh:     "通过其他 Persona 服务器连接的电脑暂不支持分享",
			wantJa:     "別の Persona サーバー経由で接続されたコンピューター",
		},
		{
			name:       "manager_unsupported",
			status:     http.StatusConflict,
			code:       "manager_unsupported",
			wantStatus: http.StatusConflict,
			wantCode:   "manager_unsupported",
		},
		{
			name:       "unknown_code_fails_closed",
			status:     http.StatusConflict,
			code:       "secret_internal_code",
			wantStatus: http.StatusConflict,
			wantCode:   "authority_unavailable",
		},
	}

	for _, tc := range cases {
		t.Run("admin_"+tc.name, func(t *testing.T) {
			mu.Lock()
			replyStatus = tc.status
			replyBody = []byte(`{"code":"` + tc.code + `","error":"PRIVATE_UPSTREAM_LEAK"}`)
			mu.Unlock()

			for _, langCase := range []struct {
				lang string
				want string
			}{
				{"en", tc.wantEn},
				{"zh-Hans", tc.wantZh},
				{"ja", tc.wantJa},
			} {
				code, out, raw := adminInspect(langCase.lang)
				if code != tc.wantStatus || out["code"] != tc.wantCode {
					t.Fatalf("lang=%s got %d %v, want %d %s", langCase.lang, code, out, tc.wantStatus, tc.wantCode)
				}
				if strings.Contains(raw, "PRIVATE_UPSTREAM_LEAK") {
					t.Fatalf("raw upstream error leaked in %s", raw)
				}
				if langCase.want != "" {
					msg, _ := out["error"].(string)
					if !strings.Contains(msg, langCase.want) {
						t.Fatalf("lang=%s error=%q does not contain %q", langCase.lang, msg, langCase.want)
					}
				}
			}
		})
	}

	// 2. Mesh-member-carried (derived) machine on admin inspection and attribution -> 409 mesh_machine_unsupported without hitting manager.
	t.Run("admin_mesh_carried_machine_refused", func(t *testing.T) {
		mu.Lock()
		managerCalls = 0
		mu.Unlock()
		for _, langCase := range []struct{ lang, want string }{
			{"en", "connected through another Persona server"},
			{"zh-Hans", "通过其他 Persona 服务器连接的电脑暂不支持分享"},
			{"ja", "別の Persona サーバー経由で接続されたコンピューター"},
		} {
			code, out, _ := adminCall(http.MethodGet, "/api/v1/admin/sessions/"+meshMid+"/"+sid+"/ownership-inspection", langCase.lang, "")
			if code != http.StatusConflict || out["code"] != "mesh_machine_unsupported" {
				t.Fatalf("mesh inspect lang=%s got %d %v, want 409 mesh_machine_unsupported", langCase.lang, code, out)
			}
			if msg, _ := out["error"].(string); !strings.Contains(msg, langCase.want) {
				t.Fatalf("mesh inspect lang=%s error=%q want %q", langCase.lang, msg, langCase.want)
			}
		}
		code, out, _ := adminCall(http.MethodPost, "/api/v1/admin/sessions/"+meshMid+"/"+sid+"/owner", "en",
			`{"verification_id":"v","verification_version":"v","owner_subject":"`+subject+`","expected_owner_revision":0,"confirmed":true,"reason":"test"}`)
		if code != http.StatusConflict || out["code"] != "mesh_machine_unsupported" {
			t.Fatalf("mesh attribute got %d %v, want 409 mesh_machine_unsupported", code, out)
		}
		mu.Lock()
		calls := managerCalls
		mu.Unlock()
		if calls != 0 {
			t.Fatalf("mesh-carried admin route called manager %d times, want 0", calls)
		}
	})

	// 3. Assistant session on admin inspection and attribution -> 409 source_unsupported without hitting manager.
	t.Run("admin_assistant_session_refused", func(t *testing.T) {
		mu.Lock()
		managerCalls = 0
		mu.Unlock()
		code, out, _ := adminCall(http.MethodGet, "/api/v1/admin/sessions/"+mid+"/"+assistantSid+"/ownership-inspection", "zh-Hans", "")
		if code != http.StatusConflict || out["code"] != "source_unsupported" {
			t.Fatalf("assistant inspect got %d %v, want 409 source_unsupported", code, out)
		}
		if msg, _ := out["error"].(string); !strings.Contains(msg, "这类会话不支持分享") {
			t.Fatalf("assistant inspect error=%q want plain-language zh-Hans", msg)
		}
		code, out, _ = adminCall(http.MethodPost, "/api/v1/admin/sessions/"+mid+"/"+assistantSid+"/owner", "en",
			`{"verification_id":"v","verification_version":"v","owner_subject":"`+subject+`","expected_owner_revision":0,"confirmed":true,"reason":"test"}`)
		if code != http.StatusConflict || out["code"] != "source_unsupported" {
			t.Fatalf("assistant attribute got %d %v, want 409 source_unsupported", code, out)
		}
		mu.Lock()
		calls := managerCalls
		mu.Unlock()
		if calls != 0 {
			t.Fatalf("assistant admin route called manager %d times, want 0", calls)
		}
	})

	// 4. Device routes on derived mesh-carried machine relay with ShareAuthority=nil (no spurious routing issued) and preserve mesh_machine_unsupported.
	t.Run("device_mesh_carried_machine_no_authority_issued", func(t *testing.T) {
		mu.Lock()
		replyStatus = http.StatusOK
		replyBody = []byte(`{"can_share":false,"reason":"mesh_machine_unsupported","can_include_future":false,"messages":[]}`)
		mu.Unlock()
		status, out, _ := deviceCall("/api/v1/sessions/"+meshMid+"/"+sid+"/share-catalog", "en", deviceToken)
		if status != http.StatusOK || out["reason"] != "mesh_machine_unsupported" {
			t.Fatalf("device mesh catalog got %d %v, want 200 mesh_machine_unsupported", status, out)
		}
		mu.Lock()
		auth := lastReq.ShareAuthority
		mu.Unlock()
		if auth != nil {
			t.Fatalf("device route issued ShareAuthority %+v for derived mesh machine", auth)
		}
	})

	// 5. Device ownership-claim and share-catalog preserve node_outdated, machine_offline, mesh_machine_unsupported, and source_unsupported.
	for _, tc := range []struct {
		status int
		code   string
	}{
		{http.StatusConflict, proto.CodeNodeOutdated},
		{http.StatusServiceUnavailable, devicewire.CodeMachineOffline},
		{http.StatusConflict, "mesh_machine_unsupported"},
		{http.StatusConflict, "source_unsupported"},
		{http.StatusConflict, "source_incomplete"},
	} {
		mu.Lock()
		replyStatus = tc.status
		replyBody = []byte(`{"code":"` + tc.code + `","error":"raw"}`)
		mu.Unlock()
		status, out, _ := deviceCall("/api/v1/sessions/"+mid+"/"+sid+"/ownership-claim", "en", deviceToken)
		if status != tc.status || out["code"] != tc.code {
			t.Fatalf("device ownership-claim %s: got %d %v, want %d %s", tc.code, status, out, tc.status, tc.code)
		}
	}

	// Denied share-catalog passes through reason intact.
	for _, reason := range []string{"source_unsupported", "source_incomplete", proto.CodeNodeOutdated, devicewire.CodeMachineOffline, "mesh_machine_unsupported"} {
		mu.Lock()
		replyStatus = http.StatusOK
		replyBody = []byte(`{"can_share":false,"reason":"` + reason + `","can_include_future":false,"messages":[]}`)
		mu.Unlock()
		status, out, _ := deviceCall("/api/v1/sessions/"+mid+"/"+sid+"/share-catalog", "en", deviceToken)
		if status != http.StatusOK || out["reason"] != reason {
			t.Fatalf("device share-catalog %s: got %d %v", reason, status, out)
		}
	}

	// 6. Connected manager without agent_sharing.v1 -> 409 manager_unsupported on BOTH admin and device routes;
	// disconnected manager -> 503 authority_unavailable on BOTH admin and device routes.
	h.bus.current[devicesOwner] = &busConn{peer: hp, presence: busPresence{Capabilities: []string{}}}
	code, out, _ := adminInspect("en")
	if code != http.StatusConflict || out["code"] != "manager_unsupported" {
		t.Fatalf("admin old manager = %d %v, want 409 manager_unsupported", code, out)
	}
	code, out, _ = deviceCall("/api/v1/sessions/"+mid+"/"+sid+"/share-catalog", "en", deviceToken)
	if code != http.StatusConflict || out["code"] != "manager_unsupported" {
		t.Fatalf("device old manager = %d %v, want 409 manager_unsupported", code, out)
	}

	delete(h.bus.current, devicesOwner)
	code, out, _ = adminInspect("en")
	if code != http.StatusServiceUnavailable || out["code"] != "authority_unavailable" {
		t.Fatalf("admin disconnected manager = %d %v, want 503 authority_unavailable", code, out)
	}
	code, out, _ = deviceCall("/api/v1/sessions/"+mid+"/"+sid+"/share-catalog", "en", deviceToken)
	if code != http.StatusServiceUnavailable || out["code"] != "authority_unavailable" {
		t.Fatalf("device disconnected manager = %d %v, want 503 authority_unavailable", code, out)
	}

	// 7. Security: unenrolled device never reaches manager or learns node/source state.
	h.bus.current[devicesOwner] = &busConn{peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}}
	mu.Lock()
	managerCalls = 0
	mu.Unlock()
	code, out, _ = deviceCall("/api/v1/sessions/"+mid+"/"+sid+"/share-catalog", "en", "unenrolled-token")
	if code != http.StatusForbidden || out["code"] != "owner_enrollment_required" {
		t.Fatalf("unenrolled device = %d %v, want 403 owner_enrollment_required", code, out)
	}
	mu.Lock()
	calls := managerCalls
	mu.Unlock()
	if calls != 0 {
		t.Fatalf("unenrolled device reached manager %d times", calls)
	}
}
