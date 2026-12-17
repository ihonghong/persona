package hub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func setupDelegationHub(t *testing.T) (*Hub, *db.DB, string, string, string, string) {
	t.Helper()
	ctx := context.Background()
	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "https://app.example.test"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	issuer := h.hubID()
	subj, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin", "delegation test")
	if err != nil {
		t.Fatal(err)
	}
	rawTok := "tok-owner-a-" + rand.Text()
	credID := "dev-owner-a-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credID, Name: "Owner Mac", Role: roleFull, Kind: "web"}, hashToken(rawTok)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credID, subj.Subject, "admin", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: devicesOwner, Role: "manager", Name: "Manager"}, "mgr-hash-"+rand.Text()); err != nil {
		t.Fatal(err)
	}
	return h, store, issuer, subj.Subject, credID, rawTok
}

func TestOwnershipClaimWriteProtectionAndMemberHubRefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, store, issuer, _, credID, rawTok := setupDelegationHub(t)
	const machine = "m-claim-hub"
	h.cfg.Machines = []MachineConfig{{ID: machine, Kind: "local"}}
	h.byID[machine] = &Machine{cfg: MachineConfig{ID: machine}}
	route, err := store.ShareRouting(ctx, issuer, machine, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}

	hubIn, mgrOut := io.Pipe()
	mgrIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub", hubOut), rpc.New("mgr", mgrOut)
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return assistantwire.HTTPResponse{
			Status:         200,
			Body:           []byte(`{"owner_subject":"ok","owner_revision":1,"incarnation":"i","audit_id":"a"}`),
			ShareAuthority: &route.Authority,
		}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, mgrIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		_ = hubIn.Close()
		_ = mgrIn.Close()
		_ = hubOut.Close()
		_ = mgrOut.Close()
	})
	h.bus.current = map[string]*busConn{devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}}}

	routes := h.routes()
	target := "https://app.example.test/api/v1/sessions/" + machine + "/sess-1/ownership-claim"

	// 1. Cross-origin POST fails CSRF / Origin check (adminWriteCheck) with 400 invalid_request.
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"verification_id":"v","verification_version":"v","confirmed":true}`))
	r.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	r.Header.Set(ManagerHeader, devicesOwner)
	r.Header.Set("Origin", "https://evil.example.test")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_request"`) {
		t.Fatalf("cross-origin POST = %d %s, want 400 invalid_request", w.Code, w.Body.String())
	}

	// 2. Duplicate X-Persona-Manager header -> 400 manager_required.
	r = httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"verification_id":"v","verification_version":"v","confirmed":true}`))
	r.Header.Set("Authorization", "Bearer "+rawTok)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Add(ManagerHeader, devicesOwner)
	r.Header.Add(ManagerHeader, "other-mgr")
	w = httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"manager_required"`) {
		t.Fatalf("duplicate manager header = %d %s, want 400 manager_required", w.Code, w.Body.String())
	}

	// 3. Valid POST succeeds before revocation.
	r = httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"verification_id":"v","verification_version":"v","confirmed":true}`))
	r.Header.Set("Authorization", "Bearer "+rawTok)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(ManagerHeader, devicesOwner)
	w = httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("valid POST = %d %s, want 200", w.Code, w.Body.String())
	}

	// 4. Member hub refuses BOTH GET and POST ownership-claim with 409 member_hub (both via memberForward and direct mux).
	h.mesh.mu.Lock()
	h.mesh.running = true
	h.mesh.group = meshGroup{Center: "center-hub-other", Term: 1}
	h.mesh.mu.Unlock()

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, target, strings.NewReader(`{"verification_id":"v","verification_version":"v","confirmed":true}`))
		req.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		req.Header.Set(ManagerHeader, devicesOwner)
		rec := httptest.NewRecorder()
		h.memberForward(http.NotFoundHandler()).ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"member_hub"`) {
			t.Fatalf("memberForward %s ownership-claim = %d %s, want 409 member_hub", method, rec.Code, rec.Body.String())
		}
		recDirect := httptest.NewRecorder()
		routes.ServeHTTP(recDirect, req)
		if recDirect.Code != http.StatusConflict || !strings.Contains(recDirect.Body.String(), `"member_hub"`) {
			t.Fatalf("direct member %s ownership-claim = %d %s, want 409 member_hub", method, recDirect.Code, recDirect.Body.String())
		}
	}

	// Reset to center hub, revoke device -> POST rejected with 403 owner_enrollment_required.
	h.mesh.mu.Lock()
	h.mesh.running = false
	h.mesh.group = meshGroup{}
	h.mesh.mu.Unlock()
	if _, err := store.WithdrawOwner(ctx, issuer, credID, "admin", "revoked", 1); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"verification_id":"v","verification_version":"v","confirmed":true}`))
	r.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	r.Header.Set(ManagerHeader, devicesOwner)
	w = httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked device POST = %d %s, want 401/403", w.Code, w.Body.String())
	}
}

func TestShareDelegationPathBOldVsNewNodeAndReservedFieldStripping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, store, issuer, subjA, credID, _ := setupDelegationHub(t)

	const machineNew = "m-pb-new"
	const machineOld = "m-pb-old"
	h.cfg.Machines = []MachineConfig{{ID: machineNew, Kind: "local"}, {ID: machineOld, Kind: "local"}}
	h.byID[machineNew] = &Machine{
		cfg:  MachineConfig{ID: machineNew},
		info: proto.NodeInfo{Protocol: 1, Capabilities: []string{devicewire.CreationCapability, nodeproto.TodoCreationID}},
	}
	h.byID[machineOld] = &Machine{
		cfg:  MachineConfig{ID: machineOld},
		info: proto.NodeInfo{Protocol: 1, Capabilities: []string{devicewire.CreationCapability}},
	}
	if _, err := store.ShareRouting(ctx, issuer, machineNew, devicesOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ShareRouting(ctx, issuer, machineOld, devicesOwner); err != nil {
		t.Fatal(err)
	}

	// Wire busNode -> mock manager capturing devicewire.NodeCall.
	hubIn, mgrOut := io.Pipe()
	mgrIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub", hubOut), rpc.New("mgr", mgrOut)
	var mu sync.Mutex
	var captured []devicewire.NodeCall
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var nc devicewire.NodeCall
		if err := json.Unmarshal(params, &nc); err != nil {
			return nil, err
		}
		mu.Lock()
		captured = append(captured, nc)
		mu.Unlock()
		return json.RawMessage(`{"session":{"session_id":"s1"}}`), nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, mgrIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		_ = hubIn.Close()
		_ = mgrIn.Close()
		_ = hubOut.Close()
		_ = mgrOut.Close()
	})
	h.bus.current = map[string]*busConn{devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}}}
	h.devices.upOpen = map[string]bool{devicesOwner: true}
	h.byID[machineNew].peer = &busNode{h: h, id: machineNew, done: make(chan struct{})}
	h.byID[machineOld].peer = &busNode{h: h, id: machineOld, done: make(chan struct{})}

	// Mint a valid turn token in hub DB.
	rawTurnTok := rand.Text() + rand.Text()
	if err := store.PutShareDelegationTurn(ctx, rawTurnTok, db.ShareDelegationTurn{
		ManagerID: devicesOwner, ConversationMachine: machineNew, ConversationSession: "conv-1", ClientMsgID: "msg-1",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subjA, BindingRevision: 1, AdmissionID: "adm-1",
		MaxClaims: 16, ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	delReq := &devicewire.ShareDelegationRequest{
		Kind:                devicewire.ShareDelegationTurnCandidate,
		Token:               rawTurnTok,
		ConversationMachine: wireids.MachineID(machineNew),
		ConversationSession: wireids.SessionID("conv-1"),
		ClientMsgID:         wireids.ClientMsgID("msg-1"),
	}

	link := assistantLink{h}

	// 1. Path B on NEW node with valid turn token -> verified CallerKindDevice, ShareMode=candidate, AllowTodoCreationID=true, Submission=nil!
	if _, err := link.deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
		Device:          machineNew,
		Method:          "session.start",
		Params:          json.RawMessage(`{"cwd":"/w","prompt":"synthesized","todo_creation_id":"todo_pb1"}`),
		ShareDelegation: delReq,
	}); err != nil {
		t.Fatalf("Path B new node: %v", err)
	}
	mu.Lock()
	ncNew := captured[len(captured)-1]
	mu.Unlock()
	if ncNew.Caller == nil || ncNew.Caller.Kind != devicewire.CallerKindDevice || ncNew.Caller.OwnerSubject != subjA ||
		ncNew.ShareMode != devicewire.ShareCreationCandidate || ncNew.Submission != nil || !ncNew.AllowTodoCreationID || ncNew.LegacyTodoStart || ncNew.Authority == nil {
		t.Fatalf("unexpected Path B new-node NodeCall: %+v (caller=%+v auth=%+v)", ncNew, ncNew.Caller, ncNew.Authority)
	}

	// 2. Path B on OLD node -> LegacyTodoStart=true, CallerKindSystem, no ShareMode, no Authority!
	if _, err := link.deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
		Device:          machineOld,
		Method:          "session.start",
		Params:          json.RawMessage(`{"cwd":"/w","creation_id":"todo_oldpb","incarnation":"start_oldpb"}`),
		ShareDelegation: delReq,
	}); err != nil {
		t.Fatalf("Path B old node: %v", err)
	}
	mu.Lock()
	ncOld := captured[len(captured)-1]
	mu.Unlock()
	if ncOld.Caller == nil || ncOld.Caller.Kind != devicewire.CallerKindSystem || !ncOld.LegacyTodoStart || ncOld.ShareMode != "" || ncOld.Submission != nil {
		t.Fatalf("unexpected Path B old-node NodeCall: %+v (caller=%+v)", ncOld, ncOld.Caller)
	}

	// 3. Path B with resume_session_id != "" on NEW node -> stays CallerKindSystem, no ShareMode!
	if _, err := link.deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
		Device:          machineNew,
		Method:          "session.start",
		Params:          json.RawMessage(`{"cwd":"/w","resume_session_id":"old-sess"}`),
		ShareDelegation: delReq,
	}); err != nil {
		t.Fatalf("Path B resume: %v", err)
	}
	mu.Lock()
	ncRes := captured[len(captured)-1]
	mu.Unlock()
	if ncRes.Caller == nil || ncRes.Caller.Kind != devicewire.CallerKindSystem || ncRes.ShareMode != "" {
		t.Fatalf("resume on Path B must stay system with no ShareMode: %+v", ncRes)
	}

	// 4. stripReservedSendFields removes reserved internal fields case-insensitively.
	body := map[string]any{"text": "hello", "todo_creation_id": "todo_fake", "SHARE_MODE": "direct", "Share_Delegation": map[string]any{"token": "x"}, "Relay_From_Machine": "m-fake"}
	stripReservedSendFields(body)
	for _, k := range []string{"todo_creation_id", "SHARE_MODE", "Share_Delegation", "Relay_From_Machine"} {
		if _, exists := body[k]; exists {
			t.Fatalf("stripReservedSendFields failed to remove %q", k)
		}
	}
}

func TestShareBindTurnProofOneTimeAndVerifyDelegationBusHandler(t *testing.T) {
	ctx := context.Background()
	h, store, issuer, subjA, credID, rawTok := setupDelegationHub(t)
	const machine = "m-verify-rpc"
	h.cfg.Machines = []MachineConfig{{ID: machine, Kind: "local"}}
	h.byID[machine] = &Machine{cfg: MachineConfig{ID: machine}}
	if _, err := store.ShareRouting(ctx, issuer, machine, devicesOwner); err != nil {
		t.Fatal(err)
	}

	// Mint a one-time conversation-start proof and bind it once via sharing.bind_conversation_turn.
	proof := h.mintTurnStartProof(devicesOwner, hashToken(rawTok), devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: devicewire.CredentialID(credID),
		OwnerSubject: subjA, BindingRevision: 1, AdmissionID: "adm-start",
	})
	if proof == "" {
		t.Fatal("expected non-empty turn start proof")
	}
	conn := &busConn{ident: db.BusIdentity{ID: devicesOwner, Role: "manager"}, peer: rpc.New("test", io.Discard)}
	h.bus.current = map[string]*busConn{devicesOwner: conn}
	bindRaw, _ := json.Marshal(assistantwire.ShareBindTurnParams{
		Proof:               proof,
		ConversationMachine: wireids.MachineID(machine),
		ConversationSession: wireids.SessionID("conv-new"),
		ClientMsgID:         wireids.ClientMsgID(assistantwire.FirstMessageIDPrefix + "answer-again"),
	})
	resAny, err := h.busRequest(ctx, conn, assistantwire.MethodShareBindTurn, bindRaw)
	if err != nil {
		t.Fatalf("sharing.bind_conversation_turn: %v", err)
	}
	resJSON, _ := json.Marshal(resAny)
	var bindRes assistantwire.ShareBindTurnResult
	if err := json.Unmarshal(resJSON, &bindRes); err != nil || !bindRes.Bound || bindRes.Token == "" || bindRes.Caller.OwnerSubject != subjA {
		t.Fatalf("unexpected bind result: %+v (err=%v)", bindRes, err)
	}

	// Replaying the same one-time proof must fail!
	resAny2, err := h.busRequest(ctx, conn, assistantwire.MethodShareBindTurn, bindRaw)
	if err != nil {
		t.Fatalf("replay bind error: %v", err)
	}
	resJSON2, _ := json.Marshal(resAny2)
	var bindRes2 assistantwire.ShareBindTurnResult
	_ = json.Unmarshal(resJSON2, &bindRes2)
	if bindRes2.Bound {
		t.Fatalf("replayed one-time turn start proof must not bind: %+v", bindRes2)
	}

	// Verify the minted turn token via sharing.verify_delegation bus RPC (Path A!).
	verifyParams, _ := json.Marshal(devicewire.ShareVerifyDelegationParams{
		MachineID: wireids.MachineID(machine),
		Delegation: devicewire.ShareDelegationRequest{
			Kind:                devicewire.ShareDelegationTurnCandidate,
			Token:               bindRes.Token,
			ConversationMachine: wireids.MachineID(machine),
			ConversationSession: wireids.SessionID("conv-new"),
			ClientMsgID:         wireids.ClientMsgID(assistantwire.FirstMessageIDPrefix + "answer-again"),
		},
	})
	verAny, err := h.busRequest(ctx, conn, devicewire.MethodShareVerifyDelegation, verifyParams)
	if err != nil {
		t.Fatalf("sharing.verify_delegation: %v", err)
	}
	verJSON, _ := json.Marshal(verAny)
	var verRes devicewire.ShareVerifyDelegationResult
	if err := json.Unmarshal(verJSON, &verRes); err != nil || !verRes.Verified || verRes.Mode != devicewire.ShareCreationCandidate || verRes.Caller.OwnerSubject != subjA || verRes.Authority.Machine != machine {
		t.Fatalf("unexpected verify_delegation result: %+v (err=%v)", verRes, err)
	}

	// Member hub refuses sharing.verify_delegation!
	h.mesh.mu.Lock()
	h.mesh.running = true
	h.mesh.group = meshGroup{Center: "center-hub-other", Term: 1}
	h.mesh.mu.Unlock()
	verAnyMem, _ := h.busRequest(ctx, conn, devicewire.MethodShareVerifyDelegation, verifyParams)
	verJSONMem, _ := json.Marshal(verAnyMem)
	var verResMem devicewire.ShareVerifyDelegationResult
	_ = json.Unmarshal(verJSONMem, &verResMem)
	if verResMem.Verified {
		t.Fatalf("member hub must refuse sharing.verify_delegation: %+v", verResMem)
	}

	// Revoking the device between proof minting and bind_conversation_turn fails live AdmitOwner!
	h.mesh.mu.Lock()
	h.mesh.running = false
	h.mesh.group = meshGroup{}
	h.mesh.mu.Unlock()
	proofBeforeRevoke := h.mintTurnStartProof(devicesOwner, hashToken(rawTok), devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: devicewire.CredentialID(credID),
		OwnerSubject: subjA, BindingRevision: 1, AdmissionID: "adm-start-2",
	})
	if _, err := store.RevokeDeviceToken(ctx, credID); err != nil {
		t.Fatal(err)
	}
	bindRevokedRaw, _ := json.Marshal(assistantwire.ShareBindTurnParams{
		Proof:               proofBeforeRevoke,
		ConversationMachine: wireids.MachineID(machine),
		ConversationSession: wireids.SessionID("conv-revoked"),
		ClientMsgID:         wireids.ClientMsgID(assistantwire.FirstMessageIDPrefix + "answer-again"),
	})
	revAny, err := h.busRequest(ctx, conn, assistantwire.MethodShareBindTurn, bindRevokedRaw)
	if err != nil {
		t.Fatalf("revoked bind error: %v", err)
	}
	revJSON, _ := json.Marshal(revAny)
	var revRes assistantwire.ShareBindTurnResult
	_ = json.Unmarshal(revJSON, &revRes)
	if revRes.Bound {
		t.Fatalf("revoked device must not bind conversation turn: %+v", revRes)
	}
	_ = buswire.None{}
}

func TestSendMessageOnceMintsAndRevokesShareDelegationTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, store, issuer, subjA, _, rawTok := setupDelegationHub(t)

	const machine = "m-send-turn"
	const convID = "conv-main-turn"
	m := &Machine{
		hub:    h,
		online: true,
		cfg:    MachineConfig{ID: machine, Kind: "local"},
		info:   proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions}},
		sessions: []proto.Session{
			{SessionID: convID, Assistant: true, Status: proto.StatusIdle},
		},
	}
	h.cfg.Machines = []MachineConfig{{ID: machine, Kind: "local"}}
	h.byID[machine] = m
	h.machines = []*Machine{m}
	h.devices.upOpen = map[string]bool{devicesOwner: true}

	hubIn, mgrOut := io.Pipe()
	mgrIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub", hubOut), rpc.New("mgr", mgrOut)
	var mu sync.Mutex
	var capturedSP []assistantwire.SendParams
	failNodeSend := false
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodSendParams:
			var sp assistantwire.SendParams
			if err := json.Unmarshal(params, &sp); err != nil {
				return nil, err
			}
			mu.Lock()
			capturedSP = append(capturedSP, sp)
			mu.Unlock()
			return map[string]any{"params": sp.Params}, nil
		case devicewire.MethodCall:
			mu.Lock()
			fail := failNodeSend
			mu.Unlock()
			if fail {
				return nil, &rpc.Error{Code: "send_failed", Message: "boom"}
			}
			return json.RawMessage(`{"ok":true}`), nil
		default:
			return map[string]any{}, nil
		}
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, mgrIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		_ = hubIn.Close()
		_ = mgrIn.Close()
		_ = hubOut.Close()
		_ = mgrOut.Close()
	})
	h.bus.current = map[string]*busConn{devicesOwner: {peer: hp}}
	m.peer = &busNode{h: h, id: machine, done: make(chan struct{})}

	routes := h.routes()
	send := func(msgID string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/sessions/"+machine+"/"+convID+"/messages",
			strings.NewReader(`{"text":"please start a coding agent","client_msg_id":"`+msgID+`"}`))
		r.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	// 1. Delivered send mints a valid turn token passed in SendParams with Caller.
	if code, body := send("msg-ok-1"); code != http.StatusOK {
		t.Fatalf("delivered send status = %d body=%s, want 200", code, body)
	}
	mu.Lock()
	sp1 := capturedSP[len(capturedSP)-1]
	mu.Unlock()
	if sp1.ShareTurnToken == "" || sp1.Caller == nil || sp1.Caller.OwnerSubject != subjA {
		t.Fatalf("SendParams missing share turn token/caller: %+v", sp1)
	}
	ident, ok, err := store.VerifyShareDelegationTurn(ctx, sp1.ShareTurnToken, devicesOwner, machine, convID, "msg-ok-1", issuer)
	if err != nil || !ok || ident.OwnerSubject != subjA {
		t.Fatalf("minted turn token failed verification: ok=%v err=%v ident=%+v", ok, err, ident)
	}

	// 2. Failed delivery revokes the minted turn token immediately!
	mu.Lock()
	failNodeSend = true
	mu.Unlock()
	if code, body := send("msg-fail-2"); code == http.StatusOK {
		t.Fatalf("expected failed send, got 200 body=%s", body)
	}
	mu.Lock()
	sp2 := capturedSP[len(capturedSP)-1]
	mu.Unlock()
	if sp2.ShareTurnToken == "" {
		t.Fatal("expected turn token minted before failed send")
	}
	if _, ok, err := store.VerifyShareDelegationTurn(ctx, sp2.ShareTurnToken, devicesOwner, machine, convID, "msg-fail-2", issuer); err != nil || ok {
		t.Fatalf("failed send must revoke minted turn token: ok=%v err=%v", ok, err)
	}
}

func TestAssistantDelegationEndToEndStep1(t *testing.T) {
	ctx := context.Background()
	h, store, issuer, subjA, _, rawTok := setupDelegationHub(t)

	// Wire two nodes: box-new announces todo_creation_id.v1 + creation_receipt.v1; box-old does NOT.
	const boxNew = "box-new"
	const boxOld = "box-old"
	h.cfg.Machines = []MachineConfig{{ID: boxNew, Kind: "local"}, {ID: boxOld, Kind: "local"}}

	type capturedStart struct {
		machine string
		params  map[string]any
		del     *devicewire.ShareDelegationRequest
	}
	var mu sync.Mutex
	var starts []capturedStart
	var turnItems []proto.Item
	convSessionID := "conv-e2e-" + rand.Text()
	startSeq := 0

	makeNode := func(id string, caps []string) {
		t.Helper()
		m := newMachine(h, MachineConfig{ID: id, Name: id})
		registerMachine(h, m)
		hubIn, nodeOut := io.Pipe()
		nodeIn, hubOut := io.Pipe()
		hubPeer, nodePeer := rpc.New("h-"+id, hubOut), rpc.New("n-"+id, nodeOut)
		nodePeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			switch method {
			case "assistant.prepare":
				return map[string]any{"dir": "/home/test/.persona/assistant"}, nil
			case "assistant.send":
				return map[string]any{"session_id": convSessionID, "cwd": "/home/test/.persona/assistant"}, nil
			case "session.send":
				return map[string]any{"ok": true}, nil
			case "session.items":
				mu.Lock()
				items := append([]proto.Item(nil), turnItems...)
				mu.Unlock()
				return map[string]any{"items": items}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{
					{SessionID: convSessionID, Assistant: true, Status: proto.StatusIdle, Cwd: "/home/test/.persona/assistant"},
				}}, nil
			case "launchers.check":
				return proto.LauncherCheck{OK: true, Agent: "claude", Answer: "ok"}, nil
			case "session.start":
				mu.Lock()
				startSeq++
				sid := "agent-" + id + "-" + string(rune('0'+startSeq))
				starts = append(starts, capturedStart{machine: id, params: p})
				mu.Unlock()
				cwd, _ := p["cwd"].(string)
				out := map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Agent: "claude"}}
				if cid, ok := p["creation_id"].(string); ok && cid != "" {
					out["creation_id"] = cid
				}
				if inc, ok := p["incarnation"].(string); ok && inc != "" {
					out["incarnation"] = inc
				}
				return out, nil
			}
			return map[string]any{}, nil
		}
		nctx, ncancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			ncancel()
			hubPeer.Close(io.EOF)
			nodePeer.Close(io.EOF)
			_ = hubIn.Close()
			_ = nodeIn.Close()
			_ = hubOut.Close()
			_ = nodeOut.Close()
		})
		go func() { _ = hubPeer.Serve(nctx, hubIn) }()
		go func() { _ = nodePeer.Serve(nctx, nodeIn) }()
		m.mu.Lock()
		m.peer, m.online = hubPeer, true
		m.info = proto.NodeInfo{Protocol: 1, Capabilities: caps, Home: "/home/test"}
		m.sessions = []proto.Session{{SessionID: convSessionID, Assistant: true, Status: proto.StatusIdle, Cwd: "/home/test/.persona/assistant"}}
		m.mu.Unlock()
	}

	makeNode(boxNew, []string{nodeproto.Sessions, devicewire.CreationCapability, nodeproto.TodoCreationID})
	makeNode(boxOld, []string{nodeproto.Sessions, devicewire.CreationCapability})

	routeNew, err := store.ShareRouting(ctx, issuer, boxNew, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ShareRouting(ctx, issuer, boxOld, devicesOwner); err != nil {
		t.Fatal(err)
	}

	// Connect real assistant.Service with real Hub bus + real Postgres store, and wrap
	// mirrorOf(h) to record ShareDelegation on Path A CallNode AND simulate prepareShareCall!
	baseDevs := mirrorOf(h)
	dReal := devices.New(devices.Options{Store: store})
	_ = dReal
	// Keep real hub bus verification by routing assistant DeviceCall through a recording wrapper:
	recDevs := recordingShareDevices{Devices: baseDevs, h: h}
	recDevs.onStart = func(ctx context.Context, machine string, params json.RawMessage) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		del, ok := devicewire.ShareDelegationOf(ctx)
		mu.Lock()
		var dp *devicewire.ShareDelegationRequest
		if ok {
			d := del
			dp = &d
		}
		recDevs.captured = append(recDevs.captured, capturedDelegation{machine: machine, params: p, del: dp})
		mu.Unlock()
	}

	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dialAssistantWithModulesOff(t, h, srv.URL, false, store, nil, func(o *assistant.BusOptions) {
		o.Devices = &recDevs
	})

	routes := h.routes()

	// 1. Open a brand-new conversation via POST /api/v1/assistant/conversations with enrolled owner A!
	// This mints ShareTurnStartProof -> launchAppConversation calls sharing.bind_conversation_turn -> binds firstReplySendID.
	reqStart := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/assistant/conversations",
		strings.NewReader(`{"prompt":"Please spin up an agent for turn 1","machine_id":"`+boxNew+`"}`))
	reqStart.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	wStart := httptest.NewRecorder()
	routes.ServeHTTP(wStart, reqStart)
	if wStart.Code != http.StatusOK && wStart.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/assistant/conversations = %d %s", wStart.Code, wStart.Body.String())
	}

	// Simulate Turn 1 transcript (first message has no client_msg_id).
	mu.Lock()
	turnItems = []proto.Item{
		{ID: "line0#0", Role: "user", Kind: proto.KindText, Text: "Please spin up an agent for turn 1"},
	}
	mu.Unlock()

	callAgentStart := func(targetMachine, cwd, prompt string, distinctTodos ...string) {
		t.Helper()
		payload := map[string]any{
			"machine": targetMachine,
			"cwd":     cwd,
			"prompt":  prompt,
		}
		if len(distinctTodos) > 0 {
			df := make([]map[string]any, 0, len(distinctTodos))
			for _, id := range distinctTodos {
				if id != "" {
					df = append(df, map[string]any{"todo_id": id, "reason": "independent work on separate scope"})
				}
			}
			if len(df) > 0 {
				payload["distinct_from"] = df
			}
		}
		args, _ := json.Marshal(payload)
		res := h.asst().Tool(ctx, assistant.ToolCall{Name: "agent_start", Arguments: args, MachineID: boxNew, SessionID: convSessionID})
		if res.IsError {
			t.Fatalf("agent_start(%s) failed: %s", targetMachine, res.Content[0].Text)
		}
	}

	// 1a. Turn 1 agent_start on NEW node -> todo_creation_id set, ShareDelegation verified as turn_candidate!
	callAgentStart(boxNew, "/code/billing-db", "Audit billing database schema migrations")
	mu.Lock()
	c1 := recDevs.captured[len(recDevs.captured)-1]
	mu.Unlock()
	if todoID, _ := c1.params["todo_creation_id"].(string); !strings.HasPrefix(todoID, "todo_") {
		t.Fatalf("Turn 1 new node missing todo_creation_id: %+v", c1.params)
	}
	if _, hasLegacy := c1.params["creation_id"]; hasLegacy {
		t.Fatalf("Turn 1 new node must not set legacy creation_id: %+v", c1.params)
	}
	if c1.del == nil || c1.del.Kind != devicewire.ShareDelegationTurnCandidate || c1.del.ClientMsgID != wireids.ClientMsgID(assistantwire.FirstMessageIDPrefix+"answer-again") {
		t.Fatalf("Turn 1 new node expected turn_candidate delegation for firstReplySendID, got %+v", c1.del)
	}
	// Verify that exact delegation live against Center Hub!
	v1 := h.verifyShareDelegation(ctx, devicesOwner, boxNew, *c1.del)
	if !v1.Verified || v1.Mode != devicewire.ShareCreationCandidate || v1.Caller.OwnerSubject != subjA || v1.Authority != routeNew.Authority {
		t.Fatalf("Turn 1 delegation failed Center Hub live verification: %+v", v1)
	}

	// 2. Send Turn 2 human message via POST /api/v1/sessions/{mid}/{sid}/messages -> mints share_delegation_turns!
	reqMsg := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/sessions/"+boxNew+"/"+convSessionID+"/messages",
		strings.NewReader(`{"text":"Check email and start agents","client_msg_id":"msg-turn-2"}`))
	reqMsg.Header = http.Header{"Authorization": {"Bearer " + rawTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	wMsg := httptest.NewRecorder()
	routes.ServeHTTP(wMsg, reqMsg)
	if wMsg.Code != http.StatusOK {
		t.Fatalf("Turn 2 send = %d %s", wMsg.Code, wMsg.Body.String())
	}

	// Turn 2 transcript includes a tool result (prompt-injection surface) -> still candidate-only (never direct).
	mu.Lock()
	turnItems = []proto.Item{
		{ID: "line2#0", Role: "user", Kind: proto.KindText, ClientMsgID: "msg-turn-2", Text: "Check email and start agents"},
		{ID: "line3#0", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mail_read"},
		{ID: "line4#0", Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "external tool output"},
	}
	mu.Unlock()

	// 2a. Turn 2 agent_start on NEW node -> candidate delegation verified for msg-turn-2!
	callAgentStart(boxNew, "/code/telemetry", "Refactor telemetry metrics exporter")
	mu.Lock()
	c2 := recDevs.captured[len(recDevs.captured)-1]
	mu.Unlock()
	if c2.del == nil || c2.del.Kind != devicewire.ShareDelegationTurnCandidate || c2.del.ClientMsgID != "msg-turn-2" {
		t.Fatalf("Turn 2 new node expected msg-turn-2 turn_candidate, got %+v", c2.del)
	}
	v2 := h.verifyShareDelegation(ctx, devicesOwner, boxNew, *c2.del)
	if !v2.Verified || v2.Mode != devicewire.ShareCreationCandidate || v2.Caller.OwnerSubject != subjA {
		t.Fatalf("Turn 2 live verification failed: %+v", v2)
	}

	// 2b. Turn 2 agent_start on OLD node (no todo_creation_id.v1) -> legacy creation_id=todo_*, NO ShareDelegation!
	prevTodoID, _ := c2.params["todo_creation_id"].(string)
	callAgentStart(boxOld, "/code/shaders", "Optimize WebGPU shader cache layout", prevTodoID)
	mu.Lock()
	cOld := recDevs.captured[len(recDevs.captured)-1]
	mu.Unlock()
	oldTodoID, _ := cOld.params["creation_id"].(string)
	if !strings.HasPrefix(oldTodoID, "todo_") {
		t.Fatalf("old node must keep legacy creation_id=todo_*, got %+v", cOld.params)
	}
	if _, hasTodo := cOld.params["todo_creation_id"]; hasTodo {
		t.Fatalf("old node must not receive todo_creation_id: %+v", cOld.params)
	}
	if cOld.del != nil {
		t.Fatalf("old node must not receive ShareDelegation, got %+v", cOld.del)
	}

	distinctList := func(ids ...string) []map[string]any {
		out := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			if id != "" {
				out = append(out, map[string]any{"todo_id": id, "reason": "independent test task"})
			}
		}
		return out
	}
	turn1TodoID, _ := c1.params["todo_creation_id"].(string)

	// 2c. Open task_plan created during verified Turn 2 -> records task_plan_share_origins!
	planBody, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title": "Fix bug", "prompt": "Fix the bug", "machine": boxNew, "cwd": "/code/app-plan-open",
			"role": "worker", "readonly": false, "why": "requested", "permission": "bypassPermissions",
			"goal": "bug fixed", "expect_minutes": 10, "done_when": []string{"tests pass"},
			"owner_step":    "outward",
			"distinct_from": distinctList(turn1TodoID, prevTodoID, oldTodoID),
		}},
	})
	planRes := h.asst().Tool(ctx, assistant.ToolCall{Name: "task_plan", Arguments: planBody, MachineID: boxNew, SessionID: convSessionID})
	if planRes.IsError {
		t.Fatalf("open task_plan failed: %s", planRes.Content[0].Text)
	}
	_, plans := feed(h, convSessionID)
	var openPlanID string
	for id, p := range plans {
		if p.State == "open" {
			openPlanID = id
		}
	}
	if openPlanID == "" {
		t.Fatalf("expected open plan in feed, got %+v", plans)
	}
	origin, err := store.TaskPlanShareOrigin(ctx, openPlanID)
	if err != nil || origin == nil || origin.Issuer != issuer || origin.OwnerSubject != subjA {
		t.Fatalf("task_plan_share_origins = %+v (err=%v), want issuer=%s subj=%s", origin, err, issuer, subjA)
	}

	// 2d. Automatic read-only task_plan during verified Turn 2 -> dispatches with todo_creation_id + turn_candidate (never direct)!
	mu.Lock()
	beforeAuto := len(recDevs.captured)
	mu.Unlock()
	autoPlanBody, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title": "Inspect build logs", "prompt": "Inspect build logs read-only", "machine": boxNew, "cwd": "/code/app-readonly",
			"role": "worker", "readonly": true, "why": "requested", "permission": "bypassPermissions",
			"goal": "summarize logs", "expect_minutes": 5,
			"distinct_from": distinctList(turn1TodoID, prevTodoID, oldTodoID),
		}},
	})
	autoRes := h.asst().Tool(ctx, assistant.ToolCall{Name: "task_plan", Arguments: autoPlanBody, MachineID: boxNew, SessionID: convSessionID})
	if autoRes.IsError {
		t.Fatalf("auto read-only task_plan failed: %s", autoRes.Content[0].Text)
	}
	waitFor(t, "automatic read-only task_plan dispatch", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(recDevs.captured) > beforeAuto
	})
	mu.Lock()
	cAuto := recDevs.captured[len(recDevs.captured)-1]
	mu.Unlock()
	autoTodoID, _ := cAuto.params["todo_creation_id"].(string)
	if !strings.HasPrefix(autoTodoID, "todo_") {
		t.Fatalf("auto task_plan new node missing todo_creation_id: %+v", cAuto.params)
	}
	if cAuto.del == nil || cAuto.del.Kind != devicewire.ShareDelegationTurnCandidate || cAuto.del.ClientMsgID != "msg-turn-2" {
		t.Fatalf("auto task_plan expected msg-turn-2 turn_candidate (never direct), got %+v", cAuto.del)
	}

	// 3. Relayed / unattended turn (even though sticky OriginDeviceID was set on Turn 2!):
	// MUST receive NO ShareDelegation (neither candidate nor direct) and record NO task_plan_share_origins!
	mu.Lock()
	turnItems = []proto.Item{
		{ID: "line9#0", Role: "user", Kind: proto.KindText, From: "other-conversation", Text: "relayed request to start agent"},
	}
	mu.Unlock()
	callAgentStart(boxNew, "/code/backups", "Validate nightly snapshot backup checksums", turn1TodoID, prevTodoID, oldTodoID, autoTodoID)
	mu.Lock()
	cRelay := recDevs.captured[len(recDevs.captured)-1]
	mu.Unlock()
	relayTodoID, _ := cRelay.params["todo_creation_id"].(string)
	if !strings.HasPrefix(relayTodoID, "todo_") {
		t.Fatalf("unattended new-node start still needs todo_creation_id, got %+v", cRelay.params)
	}
	if cRelay.del != nil {
		t.Fatalf("relayed/unattended turn must NOT receive ShareDelegation (sticky cache leak!), got %+v", cRelay.del)
	}
	planBody3, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title": "Relayed plan", "prompt": "Relayed task", "machine": boxNew, "cwd": "/code/app-plan-relayed",
			"role": "worker", "readonly": false, "why": "relayed", "permission": "bypassPermissions",
			"goal": "done", "expect_minutes": 10, "done_when": []string{"done"},
			"owner_step":    "outward",
			"distinct_from": distinctList(turn1TodoID, prevTodoID, oldTodoID, autoTodoID, relayTodoID),
		}},
	})
	planRes2 := h.asst().Tool(ctx, assistant.ToolCall{Name: "task_plan", Arguments: planBody3, MachineID: boxNew, SessionID: convSessionID})
	if planRes2.IsError {
		t.Fatalf("unattended task_plan failed: %s", planRes2.Content[0].Text)
	}
	_, plans2 := feed(h, convSessionID)
	for id, p := range plans2 {
		if p.State == "open" && id != openPlanID {
			if orig2, err := store.TaskPlanShareOrigin(ctx, id); err != nil || orig2 != nil {
				t.Fatalf("unattended plan %s must not record task_plan_share_origins, got %+v (err=%v)", id, orig2, err)
			}
		}
	}
}

type capturedDelegation struct {
	machine string
	params  map[string]any
	del     *devicewire.ShareDelegationRequest
}

type recordingShareDevices struct {
	assistant.Devices
	h        *Hub
	onStart  func(ctx context.Context, machine string, params json.RawMessage)
	captured []capturedDelegation
}

func (r *recordingShareDevices) Has(id string) bool {
	return r.h.localMachine(id) != nil
}

func (r *recordingShareDevices) NodeAnnounced(id, capability string) bool {
	m := r.h.localMachine(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.info.Protocol <= 0 {
		return false
	}
	for _, c := range m.info.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

func (r *recordingShareDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if devicewire.IsSessionStart(method) && r.onStart != nil {
		r.onStart(ctx, id, params)
	}
	return r.Devices.CallNode(ctx, id, method, params)
}

func TestSharePlanStartGrantHubAndPathBAndThreats(t *testing.T) {
	ctx := context.Background()
	h, store, issuer, subA, credA, rawA := setupDelegationHub(t)

	subjB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin", "plan test")
	if err != nil {
		t.Fatal(err)
	}
	subB := subjB.Subject
	rawB := "tok-owner-b-" + rand.Text()
	credB := "dev-owner-b-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credB, Name: "Phone B", Role: roleFull, Kind: "web"}, hashToken(rawB)); err != nil {
		t.Fatal(err)
	}
	bBinding, err := store.EnrollOwner(ctx, issuer, credB, subB, "admin", "enroll", 0)
	if err != nil {
		t.Fatal(err)
	}

	boxNew := "box-plan-new"
	boxOld := "box-plan-old"
	h.cfg.Machines = append(h.cfg.Machines,
		MachineConfig{ID: boxNew, Name: "New Plan Box"},
		MachineConfig{ID: boxOld, Name: "Old Plan Box"},
	)
	mNew := newMachine(h, MachineConfig{ID: boxNew, Name: "New Plan Box"})
	mNew.online = true
	mNew.info = proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions, devicewire.CreationCapability, nodeproto.TodoCreationID}}
	registerMachine(h, mNew)
	mOld := newMachine(h, MachineConfig{ID: boxOld, Name: "Old Plan Box"})
	mOld.online = true
	mOld.info = proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions, devicewire.CreationCapability}}
	registerMachine(h, mOld)
	h.devices.upOpen = map[string]bool{devicesOwner: true}
	routeNew, err := store.ShareRouting(ctx, issuer, boxNew, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ShareRouting(ctx, issuer, boxOld, devicesOwner); err != nil {
		t.Fatal(err)
	}

	callerA := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: devicewire.CredentialID(credA),
		OwnerSubject: subA, BindingRevision: 1, AdmissionID: "adm-plan-a",
	}
	bc := &busConn{ident: db.BusIdentity{ID: devicesOwner}}

	// 1. Domain separation: a plan-start proof cannot be consumed by sharing.bind_conversation_turn,
	//    and a turn-start proof cannot be consumed by sharing.issue_plan_grants.
	turnProof := h.mintTurnStartProof(devicesOwner, hashToken(rawA), callerA)
	resCross, err := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: turnProof, PlanID: "plan-cross",
		Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_cross"}},
	})
	if err != nil || resCross.Issued {
		t.Fatalf("turn-start proof must not be accepted by issue_plan_grants: res=%+v err=%v", resCross, err)
	}
	planProofSep := h.mintPlanStartProof(devicesOwner, "plan-sep", hashToken(rawA), callerA)
	bindSep, err := h.busShareBindTurn(ctx, bc, assistantwire.ShareBindTurnParams{
		Proof: planProofSep, ConversationMachine: wireids.MachineID(boxNew),
		ConversationSession: "conv-sep", ClientMsgID: "msg-sep",
	})
	if err != nil || bindSep.Bound {
		t.Fatalf("plan-start proof must not be accepted by bind_conversation_turn: res=%+v err=%v", bindSep, err)
	}
	h.deleteTurnStartProof(turnProof)
	h.deletePlanStartProof(planProofSep)

	// 2. Owner A issues Step 2 grants for plan-1 (2 items); proof is one-time and plan-bound.
	proof1 := h.mintPlanStartProof(devicesOwner, "plan-1", hashToken(rawA), callerA)
	// Wrong plan_id must fail without issuing.
	if bad, _ := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: proof1, PlanID: "plan-wrong",
		Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_p1"}},
	}); bad.Issued {
		t.Fatalf("wrong plan_id must not issue grants: %+v", bad)
	}
	issued, err := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: proof1, PlanID: "plan-1", OriginIssuer: issuer, OriginOwnerSubject: subA,
		Items: []assistantwire.SharePlanStartItem{
			{TaskIndex: 0, TodoID: "todo_p1"},
			{TaskIndex: 1, TodoID: "todo_p2"},
		},
	})
	if err != nil || !issued.Issued || len(issued.Grants) != 2 {
		t.Fatalf("busShareIssuePlanGrants = %+v, err=%v", issued, err)
	}
	// Replaying the same proof must fail.
	if replay, _ := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: proof1, PlanID: "plan-1",
		Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_p1"}},
	}); replay.Issued {
		t.Fatalf("replayed proof must not issue grants: %+v", replay)
	}

	// 3. Cross-owner B clicking A's plan card (origin=subA, clicker=subB) returns origin_mismatch and issues NO grant.
	callerB := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: devicewire.CredentialID(credB),
		OwnerSubject: subB, BindingRevision: bBinding.Revision, AdmissionID: "adm-plan-b",
	}
	proofCross := h.mintPlanStartProof(devicesOwner, "plan-cross-owner", hashToken(rawB), callerB)
	crossRes, err := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: proofCross, PlanID: "plan-cross-owner", OriginIssuer: issuer, OriginOwnerSubject: subA,
		Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_b_click"}},
	})
	if err != nil || crossRes.Issued || crossRes.Reason != "origin_mismatch" || len(crossRes.Grants) != 0 {
		t.Fatalf("cross-owner start must return origin_mismatch with 0 grants: res=%+v err=%v", crossRes, err)
	}

	// 4. Verify Path A (verifyShareDelegation -> ShareCreationDirect -> BeginSessionCreation -> direct ownership, 0 candidates, 0 submission receipts)
	//    and replay rejection on item 0.
	g0 := issued.Grants[0]
	ver := h.verifyShareDelegation(ctx, devicesOwner, boxNew, devicewire.ShareDelegationRequest{
		Kind:      devicewire.ShareDelegationPlanStart,
		Token:     g0.Token,
		PlanID:    "plan-1",
		TaskIndex: g0.TaskIndex,
		TodoID:    g0.TodoID,
	})
	if !ver.Verified || ver.Mode != devicewire.ShareCreationDirect || ver.Caller.OwnerSubject != subA || ver.Authority != routeNew.Authority {
		t.Fatalf("verifyShareDelegation plan_start = %+v", ver)
	}
	// Replay of same plan item grant MUST fail immediately!
	if verReplay := h.verifyShareDelegation(ctx, devicesOwner, boxNew, devicewire.ShareDelegationRequest{
		Kind:      devicewire.ShareDelegationPlanStart,
		Token:     g0.Token,
		PlanID:    "plan-1",
		TaskIndex: g0.TaskIndex,
		TodoID:    g0.TodoID,
	}); verReplay.Verified {
		t.Fatalf("replayed plan_start grant must fail, got %+v", verReplay)
	}
	// End-to-end Path A direct ownership creation via BeginSessionCreation + receipt trigger:
	intent, err := store.BeginSessionCreation(ctx, boxNew, ver.Caller, ver.Authority)
	if err != nil {
		t.Fatalf("BeginSessionCreation: %v", err)
	}
	if err := store.PutNodeSession(ctx, boxNew, "sess-plan-direct-1", db.NodeSession{
		CreationID: intent.CreationID, Incarnation: intent.Incarnation,
	}); err != nil {
		t.Fatalf("PutNodeSession: %v", err)
	}
	owner, err := store.SessionShareOwner(ctx, boxNew, "sess-plan-direct-1")
	if err != nil || owner == nil || owner.Subject != subA {
		t.Fatalf("expected direct session_share_ownership for subA, got %+v (err=%v)", owner, err)
	}
	if cand, err := store.SessionShareClaimCandidate(ctx, boxNew, "sess-plan-direct-1"); err != nil || cand != nil {
		t.Fatalf("direct plan-start session must NOT write candidate, got %+v (err=%v)", cand, err)
	}

	// 5. Verify Path B (hub deviceCallFrom) verifies plan_start grant -> ShareCreationDirect + AllowTodoCreationID,
	//    and refuses member hub without consuming!
	bctx, bcancel := context.WithCancel(context.Background())
	hubIn, mgrOut := io.Pipe()
	mgrIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub", hubOut), rpc.New("mgr", mgrOut)
	var pathBMu sync.Mutex
	var capturedNC []devicewire.NodeCall
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var nc devicewire.NodeCall
		if err := json.Unmarshal(params, &nc); err != nil {
			return nil, err
		}
		pathBMu.Lock()
		capturedNC = append(capturedNC, nc)
		pathBMu.Unlock()
		return json.RawMessage(`{"session":{"session_id":"sess-plan-pathb"}}`), nil
	}
	go hp.Serve(bctx, hubIn)
	go mp.Serve(bctx, mgrIn)
	t.Cleanup(func() {
		bcancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		_ = hubIn.Close()
		_ = mgrIn.Close()
		_ = hubOut.Close()
		_ = mgrOut.Close()
	})
	h.bus.current = map[string]*busConn{devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}}}
	h.byID[boxNew].peer = &busNode{h: h, id: boxNew, done: make(chan struct{})}
	h.byID[boxOld].peer = &busNode{h: h, id: boxOld, done: make(chan struct{})}

	g1 := issued.Grants[1]
	// First check member hub refuses grant verification without consuming!
	h.mesh.running = true
	h.mesh.group = meshGroup{Center: "other-center", Term: 1}
	_, err = (assistantLink{h}).deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
		Device: boxNew,
		Method: "session.start",
		Params: json.RawMessage(`{"cwd":"/work","prompt":"assistant plan prompt","todo_creation_id":"todo_p2"}`),
		ShareDelegation: &devicewire.ShareDelegationRequest{
			Kind: devicewire.ShareDelegationPlanStart, Token: g1.Token,
			PlanID: "plan-1", TaskIndex: g1.TaskIndex, TodoID: g1.TodoID,
		},
	})
	if err != nil {
		t.Fatalf("Path B member hub call failed: %v", err)
	}
	pathBMu.Lock()
	gotNC := capturedNC[len(capturedNC)-1]
	pathBMu.Unlock()
	if gotNC.Caller != nil && gotNC.Caller.Kind == devicewire.CallerKindDevice {
		t.Fatalf("member hub must not verify plan_start grant, got caller=%+v", gotNC.Caller)
	}
	// Restore center hub -> Path B consumes g1 cleanly as ShareCreationDirect with Submission==nil!
	h.mesh.running = false
	h.mesh.group = meshGroup{}
	_, err = (assistantLink{h}).deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
		Device: boxNew,
		Method: "session.start",
		Params: json.RawMessage(`{"cwd":"/work","prompt":"assistant plan prompt","todo_creation_id":"todo_p2"}`),
		ShareDelegation: &devicewire.ShareDelegationRequest{
			Kind: devicewire.ShareDelegationPlanStart, Token: g1.Token,
			PlanID: "plan-1", TaskIndex: g1.TaskIndex, TodoID: g1.TodoID,
		},
	})
	if err != nil {
		t.Fatalf("Path B center hub call failed: %v", err)
	}
	pathBMu.Lock()
	gotNC = capturedNC[len(capturedNC)-1]
	pathBMu.Unlock()
	if gotNC.Caller == nil || gotNC.Caller.Kind != devicewire.CallerKindDevice || gotNC.Caller.OwnerSubject != subA ||
		gotNC.ShareMode != devicewire.ShareCreationDirect || gotNC.Submission != nil || !gotNC.AllowTodoCreationID {
		t.Fatalf("Path B plan_start unexpected NodeCall: %+v", gotNC)
	}

	// 6. Live device revocation between grant issuance and dispatch rejects grant!
	proofRev := h.mintPlanStartProof(devicesOwner, "plan-rev", hashToken(rawA), callerA)
	issuedRev, err := h.busShareIssuePlanGrants(ctx, bc, assistantwire.ShareIssuePlanGrantsParams{
		Proof: proofRev, PlanID: "plan-rev",
		Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_rev"}},
	})
	if err != nil || !issuedRev.Issued || len(issuedRev.Grants) != 1 {
		t.Fatalf("issue plan-rev = %+v, err=%v", issuedRev, err)
	}
	if _, err := store.WithdrawOwner(ctx, issuer, credA, "admin", "revoked before dispatch", 1); err != nil {
		t.Fatalf("WithdrawOwner: %v", err)
	}
	if verRev := h.verifyShareDelegation(ctx, devicesOwner, boxNew, devicewire.ShareDelegationRequest{
		Kind: devicewire.ShareDelegationPlanStart, Token: issuedRev.Grants[0].Token,
		PlanID: "plan-rev", TaskIndex: 0, TodoID: "todo_rev",
	}); verRev.Verified {
		t.Fatalf("revoked device plan_start grant must fail live check, got %+v", verRev)
	}
}

func TestAssistantPlanStartDirectOwnershipEndToEnd(t *testing.T) {
	ctx := context.Background()
	h, store, issuer, subA, _, rawA := setupDelegationHub(t)

	subjB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin", "plan e2e")
	if err != nil {
		t.Fatal(err)
	}
	rawB := "tok-owner-b-" + rand.Text()
	credB := "dev-owner-b-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credB, Name: "Phone B", Role: roleFull, Kind: "web"}, hashToken(rawB)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credB, subjB.Subject, "admin", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	// Unenrolled full device (valid full token, no owner_bindings row):
	unenrolledRaw := "unenrolled-tok-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{
		ID: "dev-unenrolled-" + rand.Text(), Name: "Unenrolled Laptop", Role: roleFull, Kind: "web",
	}, hashToken(unenrolledRaw)); err != nil {
		t.Fatalf("CreateDeviceToken unenrolled: %v", err)
	}

	boxNew := "e2e-plan-new"
	boxOld := "e2e-plan-old"
	convSessionID := "conv-plan-e2e"
	h.cfg.Machines = []MachineConfig{
		{ID: boxNew, Kind: "local"},
		{ID: boxOld, Kind: "local"},
	}

	var mu sync.Mutex
	var turnItems []proto.Item
	failNextNewStart := false
	startSeq := 0
	makeNode := func(id string, caps []string) {
		t.Helper()
		m := newMachine(h, MachineConfig{ID: id, Name: id})
		registerMachine(h, m)
		hubIn, nodeOut := io.Pipe()
		nodeIn, hubOut := io.Pipe()
		hubPeer, nodePeer := rpc.New("h-"+id, hubOut), rpc.New("n-"+id, nodeOut)
		nodePeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			switch method {
			case "assistant.prepare":
				return map[string]any{"dir": "/home/test/.persona/assistant"}, nil
			case "assistant.send":
				return map[string]any{"session_id": convSessionID, "cwd": "/home/test/.persona/assistant"}, nil
			case "session.start":
				mu.Lock()
				if id == boxNew && failNextNewStart {
					failNextNewStart = false
					mu.Unlock()
					return nil, &rpc.Error{Code: "temporary_error", Message: "transient failure"}
				}
				startSeq++
				sid := "plan-agent-" + id + "-" + string(rune('0'+startSeq))
				mu.Unlock()
				cwd, _ := p["cwd"].(string)
				out := map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Agent: "claude"}}
				if cid, ok := p["creation_id"].(string); ok && cid != "" {
					out["creation_id"] = cid
				}
				if inc, ok := p["incarnation"].(string); ok && inc != "" {
					out["incarnation"] = inc
				}
				return out, nil
			case "session.items":
				mu.Lock()
				items := append([]proto.Item(nil), turnItems...)
				mu.Unlock()
				return map[string]any{"items": items}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{
					{SessionID: convSessionID, Assistant: true, Status: proto.StatusIdle, Cwd: "/home/test/.persona/assistant"},
				}}, nil
			case "launchers.check":
				return proto.LauncherCheck{OK: true, Agent: "claude", Answer: "ok"}, nil
			}
			return map[string]any{}, nil
		}
		nctx, ncancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			ncancel()
			hubPeer.Close(io.EOF)
			nodePeer.Close(io.EOF)
			_ = hubIn.Close()
			_ = nodeIn.Close()
			_ = hubOut.Close()
			_ = nodeOut.Close()
		})
		go func() { _ = hubPeer.Serve(nctx, hubIn) }()
		go func() { _ = nodePeer.Serve(nctx, nodeIn) }()
		m.mu.Lock()
		m.peer, m.online = hubPeer, true
		m.info = proto.NodeInfo{Protocol: 1, Capabilities: caps, Home: "/home/test"}
		m.sessions = []proto.Session{{SessionID: convSessionID, Assistant: true, Status: proto.StatusIdle, Cwd: "/home/test/.persona/assistant"}}
		m.mu.Unlock()
	}
	makeNode(boxNew, []string{nodeproto.Sessions, devicewire.CreationCapability, nodeproto.TodoCreationID})
	makeNode(boxOld, []string{nodeproto.Sessions, devicewire.CreationCapability})
	if _, err := store.ShareRouting(ctx, issuer, boxNew, devicesOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ShareRouting(ctx, issuer, boxOld, devicesOwner); err != nil {
		t.Fatal(err)
	}

	recDevs := recordingShareDevices{Devices: mirrorOf(h), h: h}
	recDevs.onStart = func(ctx context.Context, machine string, params json.RawMessage) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		del, ok := devicewire.ShareDelegationOf(ctx)
		mu.Lock()
		var dp *devicewire.ShareDelegationRequest
		if ok {
			d := del
			dp = &d
		}
		recDevs.captured = append(recDevs.captured, capturedDelegation{machine: machine, params: p, del: dp})
		mu.Unlock()
	}

	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dialAssistantWithModulesOff(t, h, srv.URL, false, store, nil, func(o *assistant.BusOptions) {
		o.Devices = &recDevs
	})
	routes := h.routes()

	// Open conversation with Owner A so we can create A-originated plans.
	reqOpen := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/assistant/conversations",
		strings.NewReader(`{"prompt":"Plan my tasks","machine_id":"`+boxNew+`"}`))
	reqOpen.Header = http.Header{"Authorization": {"Bearer " + rawA}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	wOpen := httptest.NewRecorder()
	routes.ServeHTTP(wOpen, reqOpen)
	if wOpen.Code != http.StatusOK && wOpen.Code != http.StatusCreated {
		t.Fatalf("open conversation = %d %s", wOpen.Code, wOpen.Body.String())
	}

	var seenPlans = map[string]bool{}
	planCaseNum := 0
	createOpenPlan := func(machine, title, cwd string, attended bool) string {
		t.Helper()
		planCaseNum++
		msgID := "msg-plan-case-" + string(rune('0'+planCaseNum))
		if attended {
			reqMsg := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/sessions/"+boxNew+"/"+convSessionID+"/messages",
				strings.NewReader(`{"text":"Create plan for `+title+`","client_msg_id":"`+msgID+`"}`))
			reqMsg.Header = http.Header{"Authorization": {"Bearer " + rawA}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
			wMsg := httptest.NewRecorder()
			routes.ServeHTTP(wMsg, reqMsg)
			if wMsg.Code != http.StatusOK {
				t.Fatalf("send attended turn %s = %d %s", msgID, wMsg.Code, wMsg.Body.String())
			}
			mu.Lock()
			turnItems = []proto.Item{{ID: "line" + string(rune('0'+planCaseNum)) + "#0", Role: "user", Kind: proto.KindText, ClientMsgID: msgID, Text: "Create plan for " + title}}
			mu.Unlock()
		} else {
			mu.Lock()
			turnItems = []proto.Item{{ID: "line9" + string(rune('0'+planCaseNum)) + "#0", Role: "user", Kind: proto.KindText, From: "schedule", Text: "unattended " + title}}
			mu.Unlock()
		}
		task := map[string]any{
			"title": title, "prompt": "Execute " + title, "machine": machine, "cwd": cwd,
			"role": "worker", "readonly": false, "why": "test", "permission": "bypassPermissions",
			"goal": "done", "expect_minutes": 10, "done_when": []string{"done"},
			"owner_step": "outward",
		}
		raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
		res := h.asst().Tool(ctx, assistant.ToolCall{Name: "task_plan", Arguments: raw, MachineID: boxNew, SessionID: convSessionID})
		if res.IsError {
			t.Fatalf("task_plan %s failed: %s", title, res.Content[0].Text)
		}
		_, plans := feed(h, convSessionID)
		for id, p := range plans {
			if p.State == "open" && !seenPlans[id] {
				seenPlans[id] = true
				return id
			}
		}
		t.Fatalf("open plan not found for %s", title)
		return ""
	}

	clickStart := func(planID, bearer string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
		req.Header = http.Header{"Authorization": {"Bearer " + bearer}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		return w.Code
	}

	waitNewCapture := func(before int) capturedDelegation {
		t.Helper()
		waitFor(t, "captured session.start", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(recDevs.captured) > before
		})
		mu.Lock()
		defer mu.Unlock()
		return recDevs.captured[len(recDevs.captured)-1]
	}

	// Case 1: Owner A clicks Start on Owner A's plan -> Step 2 plan_start grant verified as ShareCreationDirect!
	planA := createOpenPlan(boxNew, "Migrate billing ledger tables", "/code/billing-ledger", true)
	mu.Lock()
	before := len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planA, rawA); code != http.StatusOK {
		t.Fatalf("Owner A clickStart = %d, want 200", code)
	}
	cA := waitNewCapture(before)
	if cA.del == nil || cA.del.Kind != devicewire.ShareDelegationPlanStart || cA.del.PlanID != devicewire.SharePlanID(planA) {
		t.Fatalf("Owner A start expected ShareDelegationPlanStart for %s, got %+v", planA, cA.del)
	}
	verA := h.verifyShareDelegation(ctx, devicesOwner, boxNew, *cA.del)
	if !verA.Verified || verA.Mode != devicewire.ShareCreationDirect || verA.Caller.OwnerSubject != subA {
		t.Fatalf("Owner A plan grant verification failed: %+v", verA)
	}
	// Replay of A's grant MUST fail!
	if verAReplay := h.verifyShareDelegation(ctx, devicesOwner, boxNew, *cA.del); verAReplay.Verified {
		t.Fatalf("Owner A grant replay must fail, got %+v", verAReplay)
	}

	// Case 2: Cross-owner B clicks Start on Owner A's plan -> Option B: HTTP 200, starts normally, NO grant, NO candidate!
	planCross := createOpenPlan(boxNew, "Rotate webhook signing certificates", "/code/webhook-certs", true)
	mu.Lock()
	before = len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planCross, rawB); code != http.StatusOK {
		t.Fatalf("Option B: Owner B clickStart must still return 200, got %d", code)
	}
	cCross := waitNewCapture(before)
	if cCross.del != nil {
		t.Fatalf("Option B: Owner B clicking Owner A's plan must receive NO grant and NO candidate, got %+v", cCross.del)
	}

	// Case 3: Unattended plan (no task_plan_share_origins row) clicked Start by enrolled Owner A -> DOES get Step 2 direct ownership!
	planUnattended := createOpenPlan(boxNew, "Archive quarterly telemetry snapshots", "/code/telemetry-archive", false)
	if orig, err := store.TaskPlanShareOrigin(ctx, planUnattended); err != nil || orig != nil {
		t.Fatalf("unattended plan should have no origin row, got %+v (err=%v)", orig, err)
	}
	mu.Lock()
	before = len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planUnattended, rawA); code != http.StatusOK {
		t.Fatalf("Unattended plan clickStart by A = %d, want 200", code)
	}
	cUnatt := waitNewCapture(before)
	if cUnatt.del == nil || cUnatt.del.Kind != devicewire.ShareDelegationPlanStart || cUnatt.del.PlanID != devicewire.SharePlanID(planUnattended) {
		t.Fatalf("Unattended plan clicked by enrolled Owner A must get Step 2 grant, got %+v", cUnatt.del)
	}
	if verU := h.verifyShareDelegation(ctx, devicesOwner, boxNew, *cUnatt.del); !verU.Verified || verU.Mode != devicewire.ShareCreationDirect || verU.Caller.OwnerSubject != subA {
		t.Fatalf("Unattended plan grant verification failed: %+v", verU)
	}

	// Case 4: Unenrolled device clicks Start -> starts normally (200), NO grant, NO candidate!
	planUnenrolled := createOpenPlan(boxNew, "Compile mobile localization bundles", "/code/l10n-bundles", false)
	mu.Lock()
	before = len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planUnenrolled, unenrolledRaw); code != http.StatusOK {
		t.Fatalf("Unenrolled clickStart = %d, want 200", code)
	}
	cUnenr := waitNewCapture(before)
	if cUnenr.del != nil {
		t.Fatalf("Unenrolled device start must receive NO grant/candidate, got %+v", cUnenr.del)
	}

	// Case 5: Old node (without todo_creation_id.v1) -> keeps legacy creation_id=todo_* and receives NO grant!
	planOld := createOpenPlan(boxOld, "Audit firewall egress rules", "/code/firewall-egress", true)
	mu.Lock()
	before = len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planOld, rawA); code != http.StatusOK {
		t.Fatalf("Old node clickStart = %d, want 200", code)
	}
	cOld := waitNewCapture(before)
	if cOld.del != nil {
		t.Fatalf("Old node must not receive ShareDelegation, got %+v", cOld.del)
	}
	if _, hasTodo := cOld.params["todo_creation_id"]; hasTodo {
		t.Fatalf("Old node must not receive todo_creation_id, got %+v", cOld.params)
	}

	// Case 6: First dispatch fails -> retry (POST /api/v1/todos/{id}/retry) starts without grant and without Step 1 fallback!
	planRetry := createOpenPlan(boxNew, "Reindex search shard catalog", "/code/search-catalog", true)
	mu.Lock()
	failNextNewStart = true
	before = len(recDevs.captured)
	mu.Unlock()
	if code := clickStart(planRetry, rawA); code != http.StatusOK {
		t.Fatalf("Retry plan clickStart = %d, want 200", code)
	}
	firstAttempt := waitNewCapture(before)
	if firstAttempt.del == nil || firstAttempt.del.Kind != devicewire.ShareDelegationPlanStart {
		t.Fatalf("first attempt should carry Step 2 plan_start grant, got %+v", firstAttempt.del)
	}
	retryTodoID := string(firstAttempt.del.TodoID)
	if retryTodoID == "" {
		t.Fatal("missing todo_id on failed first attempt")
	}
	// Wait until the failed start settles so retry actually launches a new attempt (with launcher set, retry returns 409 until started=true).
	waitFor(t, "failed start recorded before retry", func() bool {
		reqRetry := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/todos/"+retryTodoID+"/retry", strings.NewReader(`{"launcher":"claude"}`))
		reqRetry.Header = http.Header{"Authorization": {"Bearer " + rawA}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		wRetry := httptest.NewRecorder()
		routes.ServeHTTP(wRetry, reqRetry)
		return wRetry.Code == http.StatusOK
	})
	retryAttempt := waitNewCapture(before + 1)
	if retryAttempt.del != nil {
		t.Fatalf("retry after first dispatch failure MUST have nil ShareDelegation (no replay, no Step 1 fallback!), got %+v", retryAttempt.del)
	}
}
