package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestVoiceOriginLiveCallVerification(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice", "talk"},
	})
	h.keepExtReport("m-relayed", &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice-pkg"},
	})

	wsReq := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Upgrade", "websocket")
		return r
	}
	pairedCtx := func(id string) context.Context {
		return context.WithValue(context.Background(), principalKey{}, principal{
			ID:               id,
			Role:             roleFull,
			registeredDevice: true,
		})
	}
	sendReq := func(p principal, hdrs ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", strings.NewReader(`{}`))
		for _, v := range hdrs {
			r.Header.Add(extwire.HeaderVoiceOriginDevice, v)
		}
		return r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
	}

	masterPrincipal := principal{Role: roleFull}
	voicePkgPrincipal := principal{ID: "extension:voice-pkg", Role: roleExtension, Extension: "voice-pkg", Manager: "m-relayed"}
	otherExtPrincipal := principal{ID: "extension:lark", Role: roleExtension, Extension: "lark", Manager: "m-relayed"}
	assistantOtherExt := principal{ID: "extension:lark", Role: roleExtension, Extension: "lark", Manager: assistantwire.AssistantID}

	// 1. Without an active voice WebSocket, both master token and voice extension fail closed.
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a")); got != "" {
		t.Fatalf("master without live call = %q, want empty", got)
	}
	if got := h.verifyVoiceOriginDevice(sendReq(voicePkgPrincipal, "dev_phone_a")); got != "" {
		t.Fatalf("voice extension without live call = %q, want empty", got)
	}

	// 2. Non-voice extension /ws is NEVER tracked even for a registered full device.
	doneNonVoice := h.trackLiveVoiceCall(pairedCtx("dev_phone_a"), wsReq("/api/v1/extensions/not-voice/ws"), assistantwire.AssistantID)
	defer doneNonVoice()
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a")); got != "" {
		t.Fatalf("non-voice /ws tracked unexpectedly: %q", got)
	}

	// 3. Pairing code opening voice /ws is NEVER tracked.
	pairCtx := context.WithValue(context.Background(), principalKey{}, principal{
		ID:       "pair_deadbeef",
		Role:     roleFull,
		PairHash: "hash",
	})
	donePair := h.trackLiveVoiceCall(pairCtx, wsReq("/api/v1/extensions/voice/ws"), assistantwire.AssistantID)
	defer donePair()
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "pair_deadbeef")); got != "" {
		t.Fatalf("pairing code voice /ws accepted: %q", got)
	}

	// 4. Built-in voice call on assistant manager -> master token succeeds ONLY for that paired device.
	doneBuiltin := h.trackLiveVoiceCall(pairedCtx("dev_phone_a"), wsReq("/api/v1/extensions/talk/ws"), assistantwire.AssistantID)
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a")); got != "dev_phone_a" {
		t.Fatalf("builtin voice with live call = %q, want dev_phone_a", got)
	}
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_other")); got != "" {
		t.Fatalf("builtin voice wrong device = %q, want empty", got)
	}
	// Non-voice extension on the SAME manager cannot piggyback on the active voice call.
	if got := h.verifyVoiceOriginDevice(sendReq(assistantOtherExt, "dev_phone_a")); got != "" {
		t.Fatalf("non-voice extension piggybacked on builtin voice call: %q", got)
	}
	// Forwarded local master call from a standby mesh member is rejected.
	fwdReq := sendReq(masterPrincipal, "dev_phone_a")
	fwdReq = fwdReq.WithContext(context.WithValue(fwdReq.Context(), forwardedLocalKey{}, true))
	if got := h.verifyVoiceOriginDevice(fwdReq); got != "" {
		t.Fatalf("forwardedLocal accepted voice origin: %q", got)
	}
	// Header smuggling (multiple values / comma-joined) is rejected.
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a", "dev_phone_b")); got != "" {
		t.Fatalf("multi-value header accepted: %q", got)
	}
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a,dev_phone_b")); got != "" {
		t.Fatalf("comma-joined header accepted: %q", got)
	}
	// Another paired device cannot override its own identity with the voice header.
	pairedOther := principal{ID: "dev_phone_b", Role: roleFull, registeredDevice: true}
	otherReq := h.withVerifiedVoiceOrigin(sendReq(pairedOther, "dev_phone_a"))
	if got := originDeviceID(otherReq.Context()); got != "dev_phone_b" {
		t.Fatalf("paired device identity overridden: got %q, want dev_phone_b", got)
	}
	// Once the voice WebSocket closes, attribution immediately stops.
	doneBuiltin()
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_a")); got != "" {
		t.Fatalf("ended voice call still accepted: %q", got)
	}

	// 5. Marketplace / relayed voice package on extension token -> ONLY exact (manager, extID, device) matches.
	donePkg := h.trackLiveVoiceCall(pairedCtx("dev_phone_pkg"), wsReq("/api/v1/extensions/voice-pkg/ws"), "m-relayed")
	defer donePkg()
	if got := h.verifyVoiceOriginDevice(sendReq(voicePkgPrincipal, "dev_phone_pkg")); got != "dev_phone_pkg" {
		t.Fatalf("voice package with live call = %q, want dev_phone_pkg", got)
	}
	if got := h.verifyVoiceOriginDevice(sendReq(otherExtPrincipal, "dev_phone_pkg")); got != "" {
		t.Fatalf("other extension on same manager piggybacked: %q", got)
	}
	if got := h.verifyVoiceOriginDevice(sendReq(masterPrincipal, "dev_phone_pkg")); got != "" {
		t.Fatalf("master token piggybacked on relayed manager voice call: %q", got)
	}

	// 6. Revoking the device immediately rejects attribution even while tracked.
	h.devtok.mu.Lock()
	if h.devtok.revokedIDs == nil {
		h.devtok.revokedIDs = map[string]time.Time{}
	}
	h.devtok.revokedIDs["dev_phone_pkg"] = time.Now()
	h.devtok.mu.Unlock()
	if got := h.verifyVoiceOriginDevice(sendReq(voicePkgPrincipal, "dev_phone_pkg")); got != "" {
		t.Fatalf("revoked device still accepted: %q", got)
	}
}

func TestVoiceDelegationSendAndStartMainEndToEnd(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice"},
	})

	hubIn, assistantOut := io.Pipe()
	assistantIn, hubOut := io.Pipe()
	hp, ap := rpc.New("h", hubOut), rpc.New("a", assistantOut)
	gotSend := make(chan assistantwire.SendParams, 8)
	gotHTTP := make(chan assistantwire.HTTPRequest, 8)
	gotKept := make(chan assistantwire.KeepUndeliveredParams, 4)
	busyAhead := false
	ap.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodSendParams:
			var p assistantwire.SendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			gotSend <- p
			if busyAhead {
				return nil, &rpc.Error{Code: assistantwire.CodeUndeliveredAhead, Message: "busy"}
			}
			return map[string]any{"params": p.Params}, nil
		case assistantwire.MethodKeepUndelivered:
			var p assistantwire.KeepUndeliveredParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			gotKept <- p
			return assistantwire.KeepUndeliveredResult{
				Undelivered: &proto.UndeliveredMessage{ID: "voice-kept", State: proto.UndeliveredWaiting},
			}, nil
		case assistantwire.MethodHTTP:
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			gotHTTP <- req
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"session":{"machine_id":"m1","session_id":"main1"}}`)}, nil
		default:
			return nil, errors.New("unexpected " + method)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go hp.Serve(ctx, hubIn)
	go ap.Serve(ctx, assistantIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		ap.Close(io.EOF)
		_ = hubIn.Close()
		_ = assistantIn.Close()
		_ = hubOut.Close()
		_ = assistantOut.Close()
	})
	h.bus.current = map[string]*busConn{busAssistant: {peer: hp}}
	h.assistant.mu.Lock()
	h.assistant.profile = &assistantwire.Profile{MachineID: "m1", Main: "main1", MainMachineID: "m1"}
	h.assistant.mu.Unlock()
	m := &Machine{cfg: MachineConfig{ID: "m1", Name: "m1"}}

	// Helper to invoke sendMessageOnce with hub master token.
	runSend := func(clientMsgID, voiceHeader string) {
		body := map[string]any{"text": "帮我给 Claude Duet 发消息", "client_msg_id": clientMsgID}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/main1/messages", nil)
		r.SetPathValue("sid", "main1")
		if voiceHeader != "" {
			r.Header.Set(extwire.HeaderVoiceOriginDevice, voiceHeader)
		}
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.sendMessageOnce(w, r, m, body)
	}

	// Open an active live voice /ws for dev_phone_live.
	wsReq := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/ws", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	pairedCtx := context.WithValue(context.Background(), principalKey{}, principal{
		ID:               "dev_phone_live",
		Role:             roleFull,
		registeredDevice: true,
	})
	doneVoice := h.trackLiveVoiceCall(pairedCtx, wsReq, assistantwire.AssistantID)

	// A. Voice delegation (client_msg_id: voice-...) gets OriginDeviceID=dev_phone_live while keeping Human=false.
	runSend("voice-0011223344556677", "dev_phone_live")
	sp := <-gotSend
	if sp.OriginDeviceID != "dev_phone_live" {
		t.Fatalf("voice send OriginDeviceID = %q, want dev_phone_live", sp.OriginDeviceID)
	}
	if sp.Human {
		t.Fatalf("voice send must not elevate Human=true")
	}

	// B. Non-voice client_msg_id does NOT get voice OriginDeviceID even while voice /ws is active.
	runSend("bg-0011223344556677", "dev_phone_live")
	sp = <-gotSend
	if sp.OriginDeviceID != "" {
		t.Fatalf("non-voice client_msg_id OriginDeviceID = %q, want empty", sp.OriginDeviceID)
	}

	// C. Queued voice delegation (keepUndelivered) preserves OriginDeviceID and CredentialID for revocation checks.
	busyAhead = true
	runSend("voice-kept11223344", "dev_phone_live")
	<-gotSend
	kp := <-gotKept
	if kp.OriginDeviceID != "dev_phone_live" || kp.CredentialID != "dev_phone_live" {
		t.Fatalf("keepUndelivered = (cred=%q, origin=%q), want (dev_phone_live, dev_phone_live)", kp.CredentialID, kp.OriginDeviceID)
	}
	if kp.Human {
		t.Fatalf("keepUndelivered for voice must not elevate Human=true")
	}
	busyAhead = false

	// D. startMain (POST /api/v1/assistant/conversations) gets X-Persona-Device-Id=dev_phone_live and strips the voice header.
	routes := h.routes()
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(`{"prompt":"voice start","main":true}`))
	startReq.RemoteAddr = "127.0.0.1:12345"
	startReq.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	startReq.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_phone_live")
	sw := httptest.NewRecorder()
	routes.ServeHTTP(sw, startReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("startMain status = %d body = %s", sw.Code, sw.Body.String())
	}
	fwd := <-gotHTTP
	hdr := http.Header(fwd.Header)
	if got := hdr.Get(assistantwire.DeviceIDHeader); got != "dev_phone_live" {
		t.Fatalf("startMain DeviceIDHeader = %q, want dev_phone_live", got)
	}
	if got := hdr.Get(extwire.HeaderVoiceOriginDevice); got != "" {
		t.Fatalf("startMain leaked %s = %q", extwire.HeaderVoiceOriginDevice, got)
	}
	if fwd.Human {
		t.Fatalf("startMain for voice must not elevate Human=true")
	}

	// E. After the voice /ws ends, both sendMessageOnce and startMain drop back to empty OriginDeviceID.
	doneVoice()
	runSend("voice-afterend1122", "dev_phone_live")
	sp = <-gotSend
	if sp.OriginDeviceID != "" {
		t.Fatalf("post-call voice send OriginDeviceID = %q, want empty", sp.OriginDeviceID)
	}

	afterStart := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(`{"prompt":"after call","main":true}`))
	afterStart.RemoteAddr = "127.0.0.1:12345"
	afterStart.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	afterStart.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_phone_live")
	aw := httptest.NewRecorder()
	routes.ServeHTTP(aw, afterStart)
	if aw.Code != http.StatusOK {
		t.Fatalf("post-call startMain status = %d body = %s", aw.Code, aw.Body.String())
	}
	fwdAfter := <-gotHTTP
	if got := http.Header(fwdAfter.Header).Get(assistantwire.DeviceIDHeader); got != "" {
		t.Fatalf("post-call startMain DeviceIDHeader = %q, want empty", got)
	}
}
