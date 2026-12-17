package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

type sshSetupTestManager struct {
	assistant.Devices
	probe func(devicewire.SSHProbeRequest) devicewire.SSHProbeOutcome
}

func (d sshSetupTestManager) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodSSHProbe {
		return d.Devices.Request(ctx, method, params)
	}
	var in devicewire.SSHProbeRequest
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, true, err
	}
	return devicewire.SSHProbeReply{Outcome: d.probe(in)}, true, nil
}

type sshSetupAuditStore struct {
	*memPairTrustStore
	audits []db.MachineAudit
}

func (s *sshSetupAuditStore) AddMachineAudit(_ context.Context, machine, action, actor string, detail json.RawMessage) error {
	s.audits = append(s.audits, db.MachineAudit{MachineID: machine, Action: action, Actor: actor, Detail: detail})
	return nil
}

func sshSetupRequest(mux http.Handler, path, body, token string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Persona-Client-Protocol", "2")
	r.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestSSHSetupProbesBeforePublishing(t *testing.T) {
	for _, location := range []string{"hub config", "kept machines"} {
		t.Run(location, func(t *testing.T) {
			ctx := context.Background()
			h := newTestHub(t)
			store := &sshSetupAuditStore{memPairTrustStore: newMemPairTrustStore()}
			h.store = store
			h.bus.idents = &memIdents{}
			const token = "signed-in-web"
			if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: "web-device", Kind: "web", Role: roleFull}, hashToken(token)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(h.cfg.dir, "hub.json")
			original := []byte(`{"machines":[]}`)
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			h.startDevices(ctx)
			srv := newHubServer(t, h)
			file := ""
			if location == "kept machines" {
				file = filepath.Join(t.TempDir(), managerconf.File)
			}
			const alias = "Build_Box"
			const id = "build-box"
			node := newMeshNode("uid-build-box", id, "s1")
			node.resident = true
			var probes atomic.Int32
			var authenticates atomic.Bool
			startTestManagerDialing(t, h, srv, func(mid string) func(context.Context) (net.Conn, error) {
				if mid == id {
					return node.dialer(h)
				}
				return nil
			}, file, func(d assistant.Devices) assistant.Devices {
				return sshSetupTestManager{Devices: d, probe: func(in devicewire.SSHProbeRequest) devicewire.SSHProbeOutcome {
					probes.Add(1)
					if in.Host != alias {
						t.Errorf("carrier got alias %q, want %q", in.Host, alias)
					}
					if authenticates.Load() {
						return devicewire.SSHProbeOK
					}
					return devicewire.SSHProbeAuthentication
				}}
			})
			if file != "" {
				eventually(t, 5*time.Second, "carrier holds its own list", func() bool { return h.keepsList(devicesOwner) })
			}
			unchanged := func() {
				t.Helper()
				if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, original) {
					t.Fatalf("hub config changed: %s (%v)", b, err)
				}
				if h.knownEntry(id) != nil || h.keptBy(id) != "" || len(h.machineList()) != 0 || (file != "" && len(ownListIDs(t, file)) != 0) {
					t.Fatal("the probe changed a machine list")
				}
			}
			const testPath = "/api/v1/machines/ssh/test"
			const addPath = "/api/v1/machines/ssh"
			const body = `{"ssh_host":"Build_Box"}`
			for _, at := range []string{testPath, addPath} {
				requireCode(t, sshSetupRequest(srv.Config.Handler, at, `{"ssh_host":"-option"}`, token, nil), 400, "invalid_ssh_host")
				w := sshSetupRequest(srv.Config.Handler, at, body, token, map[string]string{"Accept-Language": "en"})
				requireCode(t, w, 502, "ssh_authentication")
				if !strings.Contains(w.Body.String(), "refused SSH authentication") {
					t.Fatalf("missing actionable error: %s", w.Body.String())
				}
				unchanged()
			}
			if probes.Load() != 2 {
				t.Fatalf("invalid host reached the carrier: %d calls", probes.Load())
			}
			authenticates.Store(true)
			requireCode(t, sshSetupRequest(srv.Config.Handler, testPath, body, token, nil), 200, "")
			unchanged()
			w := sshSetupRequest(srv.Config.Handler, addPath, body, token, nil)
			requireCode(t, w, 200, "")
			if !strings.Contains(w.Body.String(), `"machine":"build-box"`) || probes.Load() != 4 {
				t.Fatalf("add did not re-test or return the computer's ID: %s, probes %d", w.Body.String(), probes.Load())
			}
			eventually(t, 5*time.Second, "SSH computer online through the built-in manager", func() bool {
				m := h.machineByID(id)
				return m != nil && m.snapshot().Online
			})
			mc := h.knownEntry(id)
			if mc == nil || mc.Kind != kindSSH || mc.SSHHost != alias || mc.Name != alias || h.machinePending(id) {
				t.Fatalf("registered computer: %+v", mc)
			}
			if file != "" {
				if h.keptBy(id) != devicesOwner || !slices.Equal(ownListIDs(t, file), []string{id}) || len(hubJSONMachines(t, h.cfg.dir)) != 0 {
					t.Fatal("computer was not registered in the manager's own list")
				}
			} else if !slices.Equal(hubJSONMachines(t, h.cfg.dir), []string{id}) {
				t.Fatal("computer was not written to hub.json")
			}
			if h.pendingRestart("en").Required {
				t.Fatal("hot registration requires no restart")
			}
			wantActions := []string{"ssh_test", "ssh_test", "ssh_test", "ssh_test", "ssh_add"}
			var actions []string
			for _, a := range store.audits {
				actions = append(actions, a.Action)
				if a.MachineID != id || a.Actor != "web-device" {
					t.Fatalf("audit subject: %+v", a)
				}
			}
			if !slices.Equal(actions, wantActions) || string(store.audits[0].Detail) != `{"result":"ssh_authentication"}` {
				t.Fatalf("audits: %+v", store.audits)
			}
			requireCode(t, sshSetupRequest(srv.Config.Handler, addPath, body, token, nil), 409, "exists")
		})
	}
}

func TestSSHSetupRequiresFullDeviceAndSameOriginBearer(t *testing.T) {
	h := newTestHub(t)
	store := newMemPairTrustStore()
	h.store = store
	const full, watch, pairing = "web-full", "watch", "jp_for-testing"
	for tok, role := range map[string]string{full: roleFull, watch: roleAnswer} {
		if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{ID: tok, Role: role}, hashToken(tok)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreatePairToken(context.Background(), hashToken(pairing), time.Now().Add(time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	const body = `{"ssh_host":"linux-dev"}`
	for _, path := range []string{"/api/v1/machines/ssh", "/api/v1/machines/ssh/test"} {
		requireCode(t, sshSetupRequest(mux, path, body, "", nil), 401, "")
		requireCode(t, sshSetupRequest(mux, path, body, watch, nil), 403, "")
		requireCode(t, sshSetupRequest(mux, path, body, pairing, nil), 403, "forbidden")
		requireCode(t, sshSetupRequest(mux, path+"?token="+full, body, "", nil), 403, "forbidden")
		requireCode(t, sshSetupRequest(mux, path, body, full, map[string]string{"Origin": "https://other.example.com"}), 403, "csrf")
		requireCode(t, sshSetupRequest(mux, path, body, full, map[string]string{"Content-Type": "text/plain"}), 403, "csrf")
		requireCode(t, sshSetupRequest(mux, path, body, full, nil), 503, "ssh_unavailable")
	}
}

func TestAdminSSHSetupRequiresSessionAndCSRF(t *testing.T) {
	h, _, mux := adminTestHub(t)
	const body = `{"kind":"ssh","ssh_host":"linux-dev"}`
	addr := ip4(192, 168, 1, 20) + ":1"
	anonymous := &adminClient{t: t, h: mux, remote: addr}
	admin := signedIn(t, mux, addr)
	csrf := admin.csrf
	for _, path := range []string{"/api/v1/admin/machines", "/api/v1/admin/machines/ssh/test"} {
		_, _, w := anonymous.do("POST", path, body)
		requireCode(t, w, 401, "login_required")
		admin.csrf = ""
		_, _, w = admin.do("POST", path, body)
		requireCode(t, w, 403, "csrf")
		admin.csrf = csrf
		_, _, w = admin.do("POST", path, body)
		requireCode(t, w, 503, "ssh_unavailable")
	}
	if h.knownEntry("linux-dev") != nil {
		t.Fatal("an unauthenticated request or a failed probe registered the machine")
	}
}
