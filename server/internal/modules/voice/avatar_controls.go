package voice

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	lksdk "github.com/livekit/server-sdk-go/v2"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Avatar controls v1 (docs/assistant/voice.md 5.13 "Controls"): an avatar service may declare, in its start answer,
// the expressions it can show and the appearance variants (looks) it has. While a session that declared them is up,
// the extension sends each reply's expression right before that reply's audio (avatar_expression.go), an expression
// the user asks for (the avatar_expression tool) and a look the user asks for (the change_look tool), as LiveKit RPCs to
// the avatar participant, on the session's sender: in order with the replies' streams, without waiting for their
// answers. A service that declares none, or answers that it takes none (RPC error 1400), is sent none, and its calls
// are as they always were.

// The control messages' RPC methods; their payloads are JSON well under 1 KB.
const (
	avatarCtlExpression = "persona.avatar.expression"
	avatarCtlVariant    = "persona.avatar.variant"
)

// avatarCtlVersion is the controls protocol this extension speaks: a declaration of another version is none.
const avatarCtlVersion = 1

// avatarCtlUnsupported is an answer's error for LiveKit's RPC error 1400 (the method is not supported there).
const avatarCtlUnsupported = "unsupported"

// The controls' limits (variables for tests).
var (
	avatarCtlMost      = 2 * time.Second // an answer's wait: past it, that one message is given up
	avatarCtlPerSecond = 10              // control messages per session per second at most
)

// avatarCtlNamesMost bounds how many names of a declaration are taken.
const avatarCtlNamesMost = 32

// avatarCtlExtensionsMost bounds how many extensions of a declaration are taken.
const avatarCtlExtensionsMost = 8

var (
	avatarCtlExtension   = lazyre.New(`^[a-z][a-z0-9_]{0,23}\.v[0-9]{1,3}$`)
	avatarExpressionName = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)
	avatarVariantID      = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	avatarCtlError       = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)
)

// avatarControls is what a session's service declared it takes. The zero value declares nothing: nothing is sent.
type avatarControls struct {
	expressions []string // the expression names it shows
	looks       []string // its variants' ids, in its order
	look        string   // the variant the session began with ("" not said)
	// extensions are the controls' extensions it takes beside version 1 (avatarListenExtension: listening motions,
	// avatar_listen.go); unknown ones are kept, and mean nothing.
	extensions []string
}

// parseAvatarControls reads a start answer's "controls" (raw; nil: none). Another version, or one that is not the
// contract's shape, is none; names that are not names are left out.
func parseAvatarControls(raw json.RawMessage) avatarControls {
	var in struct {
		Version     int      `json:"version"`
		Expressions []string `json:"expressions"`
		Variants    []struct {
			ID string `json:"id"`
		} `json:"variants"`
		Variant    string   `json:"variant"`
		Extensions []string `json:"extensions"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil || in.Version != avatarCtlVersion {
		return avatarControls{}
	}
	var k avatarControls
	for _, n := range in.Expressions {
		if avatarExpressionName.MatchString(n) && !slices.Contains(k.expressions, n) && len(k.expressions) < avatarCtlNamesMost {
			k.expressions = append(k.expressions, n)
		}
	}
	for _, v := range in.Variants {
		if avatarVariantID.MatchString(v.ID) && !slices.Contains(k.looks, v.ID) && len(k.looks) < avatarCtlNamesMost {
			k.looks = append(k.looks, v.ID)
		}
	}
	if slices.Contains(k.looks, in.Variant) {
		k.look = in.Variant
	}
	for _, x := range in.Extensions {
		if avatarCtlExtension.MatchString(x) && !slices.Contains(k.extensions, x) && len(k.extensions) < avatarCtlExtensionsMost {
			k.extensions = append(k.extensions, x)
		}
	}
	return k
}

// takes: the service declared controls extension x.
func (k avatarControls) takes(x string) bool { return slices.Contains(k.extensions, x) }

// switchable: the service has looks to switch between (more than one).
func (k avatarControls) switchable() bool { return len(k.looks) > 1 }

// avatarControlLink is an avatar session that carries controls (lkLink). A session that is not one (the stage's
// in-memory test sessions) declared none.
type avatarControlLink interface {
	// controls is what the service declared as the session started.
	controls() avatarControls
	// control sends RPC method with payload to the avatar after what was sent before it, and returns without waiting
	// for its answer, which comes to answered once, on another goroutine. An error is a request that was not sent
	// (answered is not called).
	control(method string, payload []byte, answered func(avatarCtlAnswer)) error
}

// avatarCtlAnswer is the avatar's answer to one control message.
type avatarCtlAnswer struct {
	ok bool
	// err says why not: the service's own error (unknown_expression, unknown_variant, busy, not_allowed, bad_request),
	// avatarCtlUnsupported (RPC error 1400), "timed out", "failed" (no answer), "not sent".
	err string
	// poster is a variant answer's: the ETag the service's poster answers now ("" none said).
	poster string
	took   time.Duration
}

// avatarCtlMsg is one control message as the sender sends it.
type avatarCtlMsg struct {
	method   string
	payload  []byte
	answered func(avatarCtlAnswer)
}

func (l *lkLink) controls() avatarControls { return l.ctl }

// control sends one control message with the SDK's PerformRpc, as clearBuffer sends lk.clear_buffer: on a goroutine of
// its own, so the session's sender, and the replies' audio behind it, never wait for its answer.
func (l *lkLink) control(method string, payload []byte, answered func(avatarCtlAnswer)) error {
	rpc := l.caller()
	if rpc == nil {
		return errors.New("not in the room")
	}
	wait := avatarCtlMost
	go func() {
		began := time.Now()
		out, err := rpc.PerformRpc(lksdk.PerformRpcParams{DestinationIdentity: l.avatar, Method: method,
			Payload: string(payload), ResponseTimeout: &wait})
		answered(avatarCtlAnswerOf(out, err, time.Since(began)))
	}()
	return nil
}

// avatarCtlAnswerOf reads PerformRpc's result: the service's JSON answer, or the RPC's error.
func avatarCtlAnswerOf(out *string, err error, took time.Duration) avatarCtlAnswer {
	a := avatarCtlAnswer{took: took}
	var re *lksdk.RpcError
	switch {
	case errors.As(err, &re) && re.Code == lksdk.RpcUnsupportedMethod:
		a.err = avatarCtlUnsupported
	case errors.As(err, &re) && (re.Code == lksdk.RpcResponseTimeout || re.Code == lksdk.RpcConnectionTimeout):
		a.err = "timed out"
	case err != nil:
		a.err = "failed"
	default:
		var in struct {
			OK     bool   `json:"ok"`
			Error  string `json:"error"`
			Poster string `json:"poster"`
		}
		if out == nil || json.Unmarshal([]byte(*out), &in) != nil {
			a.err = "bad_answer"
			break
		}
		a.ok, a.poster = in.OK, posterETag(in.Poster)
		if !in.OK {
			a.err = "refused"
			if avatarCtlError.MatchString(in.Error) {
				a.err = in.Error
			}
		}
	}
	return a
}

// avatarCtlJoined takes what session s's service declared (mu held), and keeps its looks, when it has more than one,
// and its expressions, when it has any, for the upstream sessions that start from now on (Plugin.avatarLooks,
// Plugin.avatarExpressions: they declare change_look and avatar_expression with them, and are told to tag their
// replies with the expressions), and for the next start of the extension (avatar_controls_kept.go).
func (c *conversation) avatarCtlJoined(s int, link avatarLink) {
	a := c.av
	a.ctl, a.ctlOff, a.ctlSent, a.listenSent, a.asked = avatarControls{}, false, nil, nil, time.Time{}
	if cl, ok := link.(avatarControlLink); ok {
		a.ctl = cl.controls()
	}
	c.pl.knowAvatarControls(a.ctl)
	c.pl.keepAvatarControls()
	if len(a.ctl.expressions) > 0 || len(a.ctl.looks) > 0 {
		c.logf("avatar: session %d takes controls: %d expressions, %d looks", s, len(a.ctl.expressions), len(a.ctl.looks))
	}
	if len(a.ctl.extensions) > 0 {
		c.logf("avatar: session %d takes controls extensions: %s", s, strings.Join(a.ctl.extensions, ", "))
	}
}

// avatarControl queues one control message to the current session (mu held), right after what was queued for it
// before: method's name must be one the service declared, the service must not have said it takes none, and fewer
// than avatarCtlPerSecond went in the last second. then (may be nil) gets its answer, without mu. false: nothing was
// queued, and then is not called.
func (c *conversation) avatarControl(method, name string, body map[string]any, then func(avatarCtlAnswer)) bool {
	if c.av == nil {
		return false
	}
	return c.avatarControlIn(&c.av.ctlSent, avatarCtlPerSecond, method, name, body, then)
}

// avatarControlIn is avatarControl within the quota sent: at most most messages a second (the listener's motions have
// a quota of their own, avatar_listen.go).
func (c *conversation) avatarControlIn(sent *[]time.Time, most int, method, name string, body map[string]any, then func(avatarCtlAnswer)) bool {
	a := c.av
	if a == nil || a.send == nil || a.ctlOff {
		return false
	}
	switch method {
	case avatarCtlExpression:
		if !slices.Contains(a.ctl.expressions, name) {
			return false
		}
	case avatarCtlVariant:
		if !slices.Contains(a.ctl.looks, name) {
			return false
		}
	case avatarCtlMotion:
		if !a.ctl.takes(avatarListenExtension) {
			return false
		}
	default:
		return false
	}
	now := time.Now()
	*sent = slices.DeleteFunc(*sent, func(at time.Time) bool { return now.Sub(at) >= time.Second })
	if len(*sent) >= most {
		c.logf("avatar ctl: %s %s -> dropped (%d in the last second)", method, name, len(*sent))
		return false
	}
	*sent = append(*sent, now)
	payload, _ := json.Marshal(body)
	s := a.session
	a.send.add(avatarOp{kind: opControl, ctl: &avatarCtlMsg{method: method, payload: payload,
		answered: func(ans avatarCtlAnswer) { c.avatarCtlAnswered(s, method, name, ans, then) }}})
	return true
}

// avatarCtlAnswered takes the answer to a control message of session s: one log line for it; a service that does not
// take controls (RPC error 1400) is sent none from now on in that session; a look switched whose poster is not the
// one the extension has asks for the poster again (docs/assistant/voice.md 5.13 "Poster").
func (c *conversation) avatarCtlAnswered(s int, method, name string, ans avatarCtlAnswer, then func(avatarCtlAnswer)) {
	word := "ok"
	if !ans.ok {
		word = ans.err
	}
	c.mu.Lock()
	c.logf("avatar ctl: %s %s -> %s in %dms", method, name, word, durMS(ans.took))
	if c.avatarCurrent(s) && ans.err == avatarCtlUnsupported && !c.av.ctlOff {
		c.av.ctlOff = true
		c.logf("avatar: session %d does not take controls (RPC error 1400): none are sent to it from now on", s)
		c.listenCloseLocked("the avatar's session takes no controls") // nothing would show its motions (avatar_listen.go)
	}
	c.mu.Unlock()
	if method == avatarCtlVariant && ans.ok && ans.poster != "" && !c.pl.posters.hasETag(ans.poster) {
		c.pl.posters.refresh()
	}
	if then != nil {
		then(ans)
	}
}

// The tool the voice model changes the avatar's look with (mcp/voice/change_look), declared only on a call that
// negotiated the avatar while the service is known to have looks to switch between.
const lookTool = "change_look"

// withLookTool is tools with change_look when the call negotiated the avatar and the avatar service's last session
// declared more than one look (Plugin.avatarLooks); tools as they are otherwise.
func (c *conversation) withLookTool(tools []string) []string {
	if !c.typed.Load() || len(c.pl.knownLooks()) < 2 {
		return tools
	}
	return append(slices.Clone(tools), lookTool)
}

// knownLooks are the looks the avatar service's last session declared, when it declared more than one (nil otherwise,
// and before any session).
func (pl *Plugin) knownLooks() []string {
	if l := pl.avatarLooks.Load(); l != nil {
		return *l
	}
	return nil
}

// lookDecl is change_look's declaration with the looks the service has as its variant's choices (none known: d as it
// is, and the service checks the id).
func lookDecl(d toolDecl, looks []string) toolDecl { return enumDecl(d, "variant", looks) }

// enumDecl is declaration d with values as the choices (enum) of its parameter param (no values: d as it is).
func enumDecl(d toolDecl, param string, values []string) toolDecl {
	var schema map[string]any
	if len(values) == 0 || json.Unmarshal(d.Parameters, &schema) != nil {
		return d
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		if v, ok := props[param].(map[string]any); ok {
			v["enum"] = values
		}
	}
	if b, err := json.Marshal(schema); err == nil {
		d.Parameters = b
	}
	return d
}

// runLookTool answers the model's change_look (mu held): the look goes to the avatar when the current session declared
// it, and the model is told once the avatar answered, or why not.
func (c *conversation) runLookTool(gen int, e event) {
	var in struct {
		Variant string `json:"variant"`
	}
	badArgs := json.Unmarshal([]byte(e.args), &in) != nil
	delete(c.delegations, e.id)
	lang := string(c.language())
	var looks []string
	if c.av != nil {
		looks = slices.Clone(c.av.ctl.looks)
	}
	id := "-" // the log's: an id, never the model's other words
	if avatarVariantID.MatchString(in.Variant) {
		id = in.Variant
	}
	var once sync.Once
	answer := func(code string) { // without mu
		once.Do(func() {
			c.logf("call %s: change_look %s: %s", firstNonEmpty(e.callID, "-"), id, firstNonEmpty(code, "ok"))
			out := prompts.RenderVoiceToolResult(prompts.VoiceToolResult{Lang: lang, Tool: lookTool, Code: code, Looks: looks})
			c.deliver(&sentWords{words: plainWords(out), delegation: e.id, gen: gen, onCall: true})
		})
	}
	a := c.av
	switch {
	case badArgs || !avatarVariantID.MatchString(in.Variant):
		go answer("bad_args")
		return
	case a == nil || a.send == nil || a.ctlOff || len(a.ctl.looks) == 0:
		go answer("unavailable") // no avatar session up now, or its service switches no looks
		return
	case !slices.Contains(a.ctl.looks, in.Variant):
		go answer("unknown_look")
		return
	}
	sent := c.avatarControl(avatarCtlVariant, in.Variant, map[string]any{"variant": in.Variant}, func(ans avatarCtlAnswer) {
		switch {
		case ans.ok:
			answer("")
		case ans.err == "unknown_variant":
			answer("unknown_look")
		default:
			answer("failed")
		}
	})
	if !sent {
		go answer("failed")
		return
	}
	// The session may end before the message goes (its sender drops what waits): the model is told all the same.
	time.AfterFunc(avatarCtlMost+time.Second, func() { answer("failed") })
}

// The tool the voice model shows an expression or a gesture with when the user asks for one ("smile", "give me a nod";
// mcp/voice/avatar_expression), declared only on a call that negotiated the avatar while the service is known to show
// expressions. The rule still chooses each reply's own expression (avatar_expression.go): the tool is for an explicit
// request only, which the model would otherwise hand over to the conversation and the face show tens of seconds late.
const expressionTool = "avatar_expression"

// avatarAskedHold: a reply that begins at the avatar this soon after an expression the model showed on request shows
// none of the rule's (avatarExpressNew), so the face the user asked for is not replaced by the one of the reply's
// opening ("Sure!" nods).
var avatarAskedHold = 3 * time.Second

// withExpressionTool is tools with avatar_expression when the call negotiated the avatar and the avatar service's last
// session declared expressions (Plugin.avatarExpressions); tools as they are otherwise.
func (c *conversation) withExpressionTool(tools []string) []string {
	if !c.typed.Load() || len(c.pl.knownExpressions()) == 0 {
		return tools
	}
	return append(slices.Clone(tools), expressionTool)
}

// knownExpressions are the expressions the avatar service's last session declared (nil when it declared none, and
// before any session).
func (pl *Plugin) knownExpressions() []string {
	if l := pl.avatarExpressions.Load(); l != nil {
		return *l
	}
	return nil
}

// expressionDecl is avatar_expression's declaration with the expressions the service shows as its name's choices (none
// known: d as it is).
func expressionDecl(d toolDecl, names []string) toolDecl { return enumDecl(d, "name", names) }

// runExpressionTool answers the model's avatar_expression (mu held): the expression goes on the current session's
// sender at once, right after what was queued for it before (the replies' streams), when that session declared it and
// the per-second limit lets it; and the model is told at once, without waiting for the avatar's answer (logged as every
// control's is), so it speaks while the face moves.
func (c *conversation) runExpressionTool(gen int, e event) {
	var in struct {
		Name string `json:"name"`
	}
	badArgs := json.Unmarshal([]byte(e.args), &in) != nil
	delete(c.delegations, e.id)
	lang := string(c.language())
	var names []string
	if c.av != nil {
		names = slices.Clone(c.av.ctl.expressions)
	}
	name := "-" // the log's: a name, never the model's other words
	if avatarExpressionName.MatchString(in.Name) {
		name = in.Name
	}
	a, code := c.av, ""
	switch {
	case badArgs || !avatarExpressionName.MatchString(in.Name):
		code = "bad_args"
	case a == nil || a.send == nil || a.ctlOff || len(a.ctl.expressions) == 0:
		code = "unavailable" // no avatar session up now, or its service shows no expressions
	case !slices.Contains(a.ctl.expressions, in.Name):
		code = "unknown_expression"
	case !c.avatarControl(avatarCtlExpression, in.Name, map[string]any{"name": in.Name}, nil):
		code = "failed" // avatarCtlPerSecond went in the last second
	default:
		a.asked = time.Now()
	}
	go func() { // without mu
		c.logf("call %s: avatar_expression %s: %s", firstNonEmpty(e.callID, "-"), name, firstNonEmpty(code, "sent"))
		out := prompts.RenderVoiceToolResult(prompts.VoiceToolResult{Lang: lang, Tool: expressionTool, Code: code, Expressions: names})
		c.deliver(&sentWords{words: plainWords(out), delegation: e.id, gen: gen, onCall: true})
	}()
}
