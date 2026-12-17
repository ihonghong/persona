package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCardContextFromGateHTTP(t *testing.T) {
	var seenMu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		seenMu.Lock()
		seen = append(seen, r.URL.EscapedPath())
		seenMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/v1/conversations/7123456789":
			_, _ = w.Write([]byte(`{"item":{"id":"7123456789","name":"研发发布群"}}`))
		case "/agent/v1/conversations/chat[1]":
			_, _ = w.Write([]byte(`{"item":{"id":"chat[1]","name":"Bracket Chat"}}`))
		case "/agent/v1/messages/7999888777":
			// Real gateway GET /messages/:id schema: flat senderName + textPreview + threadMessageType.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888777","feedId":"7123456789","threadMessageType":"reply","senderName":"李四","textPreview":"发版前再确认一下单测"}}`))
		case "/agent/v1/messages/7999888778":
			// Real gateway GET /messages/:id schema with parts only.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888778","feedId":"7123456789","sender":{"name":"王五"},"parts":[{"kind":"mention","text":"@李四"},{"kind":"text","text":"帮忙看下 PR"}]}}`))
		case "/agent/v1/messages/7999888779":
			// Recalled message: preview must be skipped, chat name still resolved.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888779","feedId":"7123456789","isRecalled":true,"sender":{"name":"赵六"},"textPreview":"已撤回的敏感内容"}}`))
		case "/agent/v1/messages/7888000111":
			// Partial gateway message payload carrying only feedId (e.g. image/card message).
			_, _ = w.Write([]byte(`{"item":{"id":"7888000111","feedId":"7123456789","isMine":false,"localState":"synced"}}`))
		case "/agent/v1/messages/7777000111":
			// Cross-chat message: belongs to a different feedId than route chatID.
			_, _ = w.Write([]byte(`{"item":{"id":"7777000111","feedId":"9999999999","chatName":"Spoofed Group","sender":{"name":"Victim"},"textPreview":"spoofed original"}}`))
		case "/agent/v1/messages/7777000222":
			// Message omits feedId but supplies an unverified chatName.
			_, _ = w.Write([]byte(`{"item":{"id":"7777000222","chatName":"Unverified Name","sender":{"name":"李四"},"textPreview":"hello"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gate := proxiedGate(srv.URL + "/agent/v1")
	gate.Command = "ol"
	gate.Title = "飞书"
	gate.PathPrefix = "agent/v1" // intentionally missing leading slash to verify normalization
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
	n := &Node{}

	calls := []larkCall{
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"单测全绿","mentions":[{"userId":"2","name":"李四"}],"clientId":"c1"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888777/replies", Body: `{"text":"已经全绿了"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888778/replies", Body: `{"text":"看完了"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888779/replies", Body: `{"text":"收到"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7888000111/replies", Body: `{"text":"收到"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/chat[1]/messages", Body: `{"text":"no double encode"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages/7777000111/replies", Body: `{"text":"cross chat"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages/7777000222/replies", Body: `{"text":"no unverified chatName"}`},
	}
	got := n.larkCardContexts(context.Background(), cfg, calls)
	seenMu.Lock()
	gotPaths := append([]string(nil), seen...)
	seenMu.Unlock()
	wantPaths := []string{
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888777",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888778",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888779",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7888000111",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/conversations/chat%5B1%5D",
		"/agent/v1/messages/7777000111",
		"/agent/v1/messages/7777000222",
		"/agent/v1/conversations/7123456789",
	}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("gate lookup escaped paths = %v, want %v", gotPaths, wantPaths)
	}
	if !got[0].OK || got[0].Chat != "研发发布群" {
		t.Fatalf("send context = %+v, want Chat=研发发布群", got[0])
	}
	if !got[1].OK || got[1].Chat != "研发发布群" || got[1].ReplySender != "李四" || got[1].ReplyText != "发版前再确认一下单测" || !got[1].InTopic {
		t.Fatalf("textPreview reply context = %+v", got[1])
	}
	if !got[2].OK || got[2].Chat != "研发发布群" || got[2].ReplySender != "王五" || got[2].ReplyText != "@李四 帮忙看下 PR" {
		t.Fatalf("parts reply context = %+v", got[2])
	}
	if !got[3].OK || got[3].Chat != "研发发布群" || got[3].ReplyText != "" {
		t.Fatalf("recalled reply context leaked preview: %+v", got[3])
	}
	if !got[4].OK || got[4].Chat != "研发发布群" {
		t.Fatalf("partial reply context = %+v, want Chat=研发发布群", got[4])
	}
	if !got[5].OK || got[5].Chat != "Bracket Chat" {
		t.Fatalf("bracket ID context = %+v, want Chat=Bracket Chat", got[5])
	}
	if got[6].OK || got[6].Chat != "" || got[6].ReplySender != "" || got[6].ReplyText != "" {
		t.Fatalf("cross-chat reply unexpectedly adopted mismatched message: %+v", got[6])
	}
	if !got[7].OK || got[7].Chat != "研发发布群" {
		t.Fatalf("unverified chatName overwrote route chatID: %+v", got[7])
	}

	s := larkSummaryWithContext(cfg.Gates, calls[:2], got[:2], i18n.ZhHans)
	for _, want := range []string{
		"以你的身份在飞书上给「研发发布群」发消息",
		"@提及：@李四",
		"单测全绿",
		"以你的身份在飞书上回复「研发发布群」里 李四 的消息（话题回复）",
		"原消息：发版前再确认一下单测",
		"已经全绿了",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "POST /messages/", "clientId"} {
		if strings.Contains(s, unwanted) {
			t.Errorf("summary exposes %q:\n%s", unwanted, s)
		}
	}
}

func TestLarkCardContextFromGateRelay(t *testing.T) {
	var relayMu sync.Mutex
	var relayed []proto.GateRelayParams
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if method != proto.MethodGateRelay {
			return nil, nil, false
		}
		var req proto.GateRelayParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err, true
		}
		relayMu.Lock()
		relayed = append(relayed, req)
		relayMu.Unlock()
		if req.Method == http.MethodGet && req.Path == "/agent/v1/conversations/7123456789" {
			return proto.GateRelayAnswer{
				Status: http.StatusOK,
				Body:   []byte(`{"item":{"id":"7123456789","name":"Relayed Group"}}`),
			}, nil, true
		}
		return proto.GateRelayAnswer{Status: http.StatusNotFound}, nil, true
	}
	hub.mu.Unlock()

	gate := proto.CommandGate{
		Command:    "ol",
		Title:      "飞书",
		PathPrefix: "/agent/v1",
		Relay:      true,
		Rules:      exampleRules,
	}
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
	calls := []larkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hello"}`}}
	got := n.larkCardContexts(context.Background(), cfg, calls)[0]
	relayMu.Lock()
	gotRelayed := append([]proto.GateRelayParams(nil), relayed...)
	relayMu.Unlock()
	if !got.OK || got.Chat != "Relayed Group" {
		t.Fatalf("relayed context = %+v, relayed=%+v", got, gotRelayed)
	}
	if len(gotRelayed) != 1 || gotRelayed[0].Command != "ol" || gotRelayed[0].Method != http.MethodGet || gotRelayed[0].Path != "/agent/v1/conversations/7123456789" {
		t.Fatalf("unexpected relay params: %+v", gotRelayed)
	}
}

func TestLarkCardContextGateSafetyBoundaries(t *testing.T) {
	t.Run("does not follow redirects or leak credentials", func(t *testing.T) {
		var leakedAuth atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leakedAuth.Store(true)
			}
			_, _ = w.Write([]byte(`{"item":{"name":"Redirected"}}`))
		}))
		defer target.Close()

		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer front.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(front.URL)}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("redirect unexpectedly succeeded: %+v", got)
		}
		if leakedAuth.Load() {
			t.Fatal("redirect leaked Authorization header to another host")
		}
	})

	t.Run("respects explicit deny rule on metadata GET", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"Secret"}}`))
		}))
		defer srv.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(srv.URL, proto.LarkRule{
			Method: "GET", Path: "/conversations/*", Action: "deny",
		})}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK || hit.Load() != 0 {
			t.Fatalf("denied GET was still executed: got=%+v hits=%d", got, hit.Load())
		}
	})

	t.Run("respects confirm rule and unallowed GET rules", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"NeedsConfirm"}}`))
		}))
		defer srv.Close()

		confirmGate := proxiedGate(srv.URL, proto.LarkRule{Method: "GET", Path: "/conversations/*", Action: "confirm"})
		noRulesGate := proxiedGate(srv.URL)
		noRulesGate.Rules = nil
		for _, g := range []proto.CommandGate{confirmGate, noRulesGate} {
			got := (&Node{}).larkCardContexts(context.Background(), proto.AssistantLark{Gates: []proto.CommandGate{g}}, []larkCall{{
				Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
			}})[0]
			if got.OK || hit.Load() != 0 {
				t.Fatalf("unallowed/confirm GET was executed: got=%+v hits=%d", got, hit.Load())
			}
		}
	})

	t.Run("fails open quickly on hanging gate server", func(t *testing.T) {
		origTimeout := larkCardContextTimeout
		larkCardContextTimeout = 80 * time.Millisecond
		t.Cleanup(func() { larkCardContextTimeout = origTimeout })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		gate := proxiedGate(srv.URL)
		gate.Title = "飞书"
		cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
		calls := []larkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"still readable"}`}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, calls)
		if got[0].OK {
			t.Fatalf("timed out server returned OK: %+v", got[0])
		}
		s := larkSummaryWithContext(cfg.Gates, calls, got, i18n.En)
		if !strings.Contains(s, "Send a message to “7123456789” on Lark as you") || !strings.Contains(s, "still readable") || strings.Contains(s, "POST /conversations/") {
			t.Fatalf("timeout fallback was not clean: %q", s)
		}
	})

	t.Run("numeric gateway ID does not spawn lark-cli", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "invoked")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ntouch " + shellQuote(marker) + "\nexit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: -1, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unexpected context: %+v", got)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("lark-cli was invoked for numeric gateway ID")
		}
	})

	t.Run("rejects unsafe chat_id returned by lark-cli before second lookup", func(t *testing.T) {
		origTimeout := larkCardContextTimeout
		larkCardContextTimeout = 10 * time.Second
		t.Cleanup(func() { larkCardContextTimeout = origTimeout })

		dir := t.TempDir()
		secondHit := filepath.Join(dir, "second_hit")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ncase \"$*\" in\n" +
			`  *"/messages/om_1"*) printf '%s\n' '{"items":[{"message_id":"om_1","chat_id":"../secret/chat","body":{"content":"{\"text\":\"hi\"}"}}]}' ;;` + "\n" +
			"  *\"/chats/\"*) touch " + shellQuote(secondHit) + "; exit 1 ;;\n" +
			"  *) exit 1 ;;\n" +
			"esac\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: -1, Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"ok"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unsafe CLI chat_id unexpectedly succeeded: %+v", got)
		}
		if _, err := os.Stat(secondHit); err == nil {
			t.Fatal("lark-cli performed chat lookup with unsafe traversal chat_id")
		}
	})
}

func TestLarkCardContextFromReadOnlyCLI(t *testing.T) {
	// Running fresh shell scripts in t.TempDir() under -race can exceed the default 1.5s production budget.
	origTimeout := larkCardContextTimeout
	larkCardContextTimeout = 10 * time.Second
	t.Cleanup(func() { larkCardContextTimeout = origTimeout })

	const (
		chatData    = `{"chat_id":"oc_1","name":"Release Room","chat_mode":"group"}`
		replyItem   = `{"message_id":"om_1","chat_id":"oc_1","thread_id":"omt_1","deleted":false,"msg_type":"text","sender":{"id":"ou_1","id_type":"open_id","sender_type":"user","tenant_key":"example"},"body":{"content":"{\"text\":\"Can we ship on Friday?\"}"}}`
		otherItem   = `{"message_id":"om_2","chat_id":"oc_1","body":{"content":"{\"text\":\"Another message\"}"}}`
		deletedItem = `{"message_id":"om_1","chat_id":"oc_1","deleted":true,"body":{"content":"{\"text\":\"Deleted message\"}"}}`
		replyData   = `{"items":[` + otherItem + `,` + replyItem + `]}`
	)
	envelope := func(data string) string {
		return `{"ok":true,"identity":"user","_notice":{},"data":` + data + `}`
	}
	reply := larkCall{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"yes"}`}
	send := larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hello"}`}
	wantReply := larkCardContext{OK: true, Chat: "Release Room", ReplyText: "Can we ship on Friday?", InTopic: true}
	for _, tt := range []struct {
		name     string
		call     larkCall
		messages string
		chat     string
		want     larkCardContext
	}{
		{"reply", reply, envelope(replyData), envelope(chatData), wantReply},
		{"send", send, "", envelope(chatData), larkCardContext{OK: true, Chat: "Release Room"}},
		{"different message", reply, envelope(`{"items":[` + otherItem + `]}`), envelope(chatData), larkCardContext{}},
		{"deleted message", reply, envelope(`{"items":[` + deletedItem + `]}`), envelope(chatData), larkCardContext{}},
		{"bare output", reply, replyData, chatData, wantReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "lark-cli")
			script := `#!/bin/sh
case " $* " in *" --as user "*) ;; *) exit 1 ;; esac
case "$*" in
  *"/chats/oc_1"*) printf '%s\n' ` + shellQuote(tt.chat) + ` ;;
  *"/messages/om_1"*) printf '%s\n' ` + shellQuote(tt.messages) + ` ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
			got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{tt.call})[0]
			if got != tt.want {
				t.Fatalf("context = %+v, want %+v", got, tt.want)
			}
			if tt.want.ReplyText != "" {
				summary, ok := larkMessageSummary(nil, tt.call, got, i18n.En)
				if !ok || !strings.Contains(summary, "Reply in “Release Room”") || !strings.Contains(summary, wantReply.ReplyText) {
					t.Fatalf("summary: %q", summary)
				}
			}
		})
	}
}

func TestLarkCardContextFailureFallsBack(t *testing.T) {
	n := &Node{}
	cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "missing-lark-cli")}}
	calls := []larkCall{{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hello"}`}}
	got := n.larkCardContexts(context.Background(), cfg, calls)[0]
	if got.OK {
		t.Fatalf("missing CLI unexpectedly produced metadata: %+v", got)
	}
}

func TestLarkCheckProducesCleanGatewayCardSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/v1/conversations/7123456789":
			_, _ = w.Write([]byte(`{"item":{"id":"7123456789","name":"架构讨论群"}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	gate := proxiedGate(srv.URL + "/agent/v1")
	gate.Command = "ol"
	gate.Title = "飞书"
	gate.PathPrefix = "/agent/v1"

	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
	fh.mu.Unlock()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now().Add(time.Hour))
	t.Cleanup(func() { n.gates().close() })

	// 1) Resolved chat via gate HTTP
	cmdResolved := `ol POST /conversations/7123456789/messages '{"text":"CI 已通过","mentions":[{"userId":"42","name":"王五"}],"clientId":"11111111-1111-4111-8111-111111111111","expectedSenderId":"100001"}'`
	_, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), cmdResolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	// 2) Unresolved chat (500 from gate) still produces clean summary
	cmdUnresolved := `ol POST /conversations/9988776655/messages '{"text":"稍后同步","clientId":"22222222-2222-4222-8222-222222222222"}'`
	_, _, err = n.larkCheck(context.Background(), "s1", t.TempDir(), cmdUnresolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	cards := fh.interactions()
	if len(cards) != 2 {
		t.Fatalf("got %d cards, want 2", len(cards))
	}
	for _, want := range []string{"以你的身份在飞书上给「架构讨论群」发消息", "@提及：@王五", "CI 已通过"} {
		if !strings.Contains(cards[0].Summary, want) {
			t.Errorf("resolved card lacks %q:\n%s", want, cards[0].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId", "expectedSenderId", "userId"} {
		if strings.Contains(cards[0].Summary, unwanted) {
			t.Errorf("resolved card exposes %q:\n%s", unwanted, cards[0].Summary)
		}
	}
	for _, want := range []string{"以你的身份在飞书上给「9988776655」发消息", "稍后同步"} {
		if !strings.Contains(cards[1].Summary, want) {
			t.Errorf("unresolved card lacks %q:\n%s", want, cards[1].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId"} {
		if strings.Contains(cards[1].Summary, unwanted) {
			t.Errorf("unresolved card exposes %q:\n%s", unwanted, cards[1].Summary)
		}
	}
}
