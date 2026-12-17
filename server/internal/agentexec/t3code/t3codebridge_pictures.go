package t3code

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Pictures in a message to T3 Code (docs/integrations/engines.md "T3 Code"). `t3 thread send` and `t3 thread start`
// take text only. T3 Code takes pictures from outside clients through its MCP tools: t3_attachment_prepare_upload gives
// a signed upload address for each picture, its bytes are POSTed there, and t3_thread_send_attachments (to a thread)
// or t3_thread_launch (a new thread) sends the message with them. Those two refuse a thread whose mode is above the
// caller's (runtime_mode_escalation_denied), and the session the bridge reads with is held to approval-required, below
// the full access T3 Code starts threads in by default.
//
// The t3 command line signs in to /mcp for each command with a full-access session it issues itself and revokes after,
// but offers no way to issue one. T3 Code's sign-in for MCP clients (OAuth with PKCE) does: a one-time pairing code
// from `t3 auth pairing create`, which the machine owner's authority makes as it does the command line's sends,
// approves the sign-in at full access. So a message with pictures signs in that way for itself, and its session is
// revoked once the message is sent.

// The pictures T3 Code takes in one message (t3_thread_send_attachments, t3_thread_launch).
const (
	t3codePicturesMost     = 8
	t3codePictureBytesMost = 10 << 20
)

// t3codePictureTypes are the picture types T3 Code takes, with the extension the bridge names each picture with.
var t3codePictureTypes = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}

// t3codePicture is one picture of a message, checked against what T3 Code takes.
type t3codePicture struct {
	name string
	mime string
	data []byte
}

// t3codePicturesOf checks a message's pictures against what T3 Code takes. A picture it would not take refuses the
// whole message, which is never sent without it.
func t3codePicturesOf(images []proto.Image) ([]t3codePicture, error) {
	if len(images) > t3codePicturesMost {
		return nil, errT3CodePictures(fmt.Sprintf("T3 Code takes at most %d pictures in a message; this one has %d",
			t3codePicturesMost, len(images)))
	}
	out := make([]t3codePicture, 0, len(images))
	for i, img := range images {
		data, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil || len(data) == 0 {
			return nil, errT3CodePictures("a picture of this message came without its data")
		}
		mime := strings.ToLower(strings.TrimSpace(img.Mime))
		if mime == "image/jpg" {
			mime = "image/jpeg"
		}
		if _, ok := t3codePictureTypes[mime]; !ok {
			mime, _, _ = strings.Cut(http.DetectContentType(data), ";") // a type the client left out or named oddly
		}
		ext, ok := t3codePictureTypes[mime]
		if !ok {
			return nil, errT3CodePictures("T3 Code takes PNG, JPEG, GIF and WebP pictures, not " + agentutil.FirstNonEmpty(img.Mime, "this one"))
		}
		if len(data) > t3codePictureBytesMost {
			return nil, errT3CodePictures("T3 Code takes pictures of at most 10 MB")
		}
		out = append(out, t3codePicture{name: fmt.Sprintf("picture-%d.%s", i+1, ext), mime: mime, data: data})
	}
	return out, nil
}

func errT3CodePictures(message string) error {
	return &rpc.Error{Code: "image_input_unsupported", Message: message}
}

// sendPictures sends text with pics to the thread threadID (text may be empty); T3 Code's answer goes into out.
// T3 Code's t3_thread_send_attachments accepts no mode parameter and hardcodes mode "auto" server-side, so T3 Code
// itself decides whether a busy thread steers or queues picture messages.
func (b *t3codeBridge) sendPictures(ctx context.Context, threadID, text string, pics []t3codePicture, out any) error {
	return b.withPictures(ctx, pics, func(m *t3codeMCP, attachments []agentjson.Object) error {
		args := agentjson.Object{"threadId": threadID, "attachments": attachments}
		if strings.TrimSpace(text) != "" {
			args["message"] = text
		}
		return m.call(ctx, "t3_thread_send_attachments", args, out)
	})
}

// t3codeLaunched is what t3_thread_launch (and `t3 thread start --json`, which calls it) answers.
type t3codeLaunched struct {
	ThreadID  string  `json:"threadId"`
	ProjectID string  `json:"projectId"`
	RunID     *string `json:"runId"`
}

// launchPictures starts a thread in project p whose first message is text (may be empty) with pics, as `t3 thread
// start` would: st's provider, model and options (no selection: the project's default model), st's mode (none: the
// project's default mode), the message's first line as its title.
func (b *t3codeBridge) launchPictures(ctx context.Context, p t3codeProject, text string, pics []t3codePicture,
	st t3codeStart) (t3codeLaunched, error) {
	var launched t3codeLaunched
	err := b.withPictures(ctx, pics, func(m *t3codeMCP, attachments []agentjson.Object) error {
		args := st.launchArgs(p, text)
		args["attachments"] = attachments
		return m.call(ctx, "t3_thread_launch", args, &launched)
	})
	return launched, err
}

// withFullAccess signs in at full access for what (its session's name says it: "pictures", "start", "answer", "stop",
// "steer", "rename", "title", "close") and hands the session to do; the session is revoked however it ends. A sign-in that fails is a *t3codeSignInError.
func (b *t3codeBridge) withFullAccess(ctx context.Context, what string, do func(m *t3codeMCP) error) error {
	fa, err := b.signInFullAccess(ctx, what)
	if err != nil {
		return &t3codeSignInError{what: what, err: err}
	}
	defer fa.end(b.logf)
	return do(fa.mcp)
}

// t3codeSignInError is a full-access sign-in that failed: a T3 Code without the sign-in for MCP clients, no t3 command
// line, a pairing code or an approval T3 Code refused. Nothing was done in T3 Code.
type t3codeSignInError struct {
	what string
	err  error
}

func (e *t3codeSignInError) Error() string {
	return fmt.Sprintf("signing in to T3 Code for the %s: %v", e.what, e.err)
}

func (e *t3codeSignInError) Unwrap() error { return e.err }

// withPictures signs in at full access, uploads pics and hands their attachments to send. Uploads send did not take
// are discarded, and the session is revoked however it ends.
func (b *t3codeBridge) withPictures(ctx context.Context, pics []t3codePicture,
	send func(m *t3codeMCP, attachments []agentjson.Object) error) error {
	fa, err := b.signInFullAccess(ctx, "pictures")
	if err != nil {
		return &t3codeSignInError{what: "pictures", err: err}
	}
	defer fa.end(b.logf)
	var attachments []agentjson.Object
	discard := func() {
		dctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, a := range attachments {
			_ = fa.mcp.call(dctx, "t3_attachment_discard", agentjson.Object{"attachmentId": a["id"]}, nil)
		}
	}
	for _, pic := range pics {
		a, err := fa.upload(ctx, pic)
		if err != nil {
			discard()
			return err
		}
		attachments = append(attachments, a)
	}
	if err := send(fa.mcp, attachments); err != nil {
		discard()
		return err
	}
	return nil
}

// t3codeFullAccess is a full-access MCP session signed in for one thing: a message's pictures, a start, an answer, a
// stop or a steer.
type t3codeFullAccess struct {
	mcp    *t3codeMCP
	origin *url.URL // the server's origin, as the bridge checked it (t3codeMCPEndpoint)
	label  string   // its client's name, which names the session in `t3 auth session list`
}

// t3codeSignInRedirect is the address the bridge's sign-in registers: nothing is sent there, the code is read from the
// address T3 Code answers the approval with.
const t3codeSignInRedirect = "http://127.0.0.1/persona-t3code"

// t3codeHTTP is the client of the sign-in and the uploads. It follows no redirect, so neither a token nor a picture
// leaves the origin the bridge checked.
var t3codeHTTP = &http.Client{Timeout: 60 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// signInFullAccess signs in to the MCP endpoint at full access through T3 Code's sign-in for MCP clients: it registers a
// client named for what it signs in for, approves its sign-in at full access with a one-time pairing code
// from the t3 command line, and exchanges the approval's code for the session's token.
func (b *t3codeBridge) signInFullAccess(ctx context.Context, what string) (*t3codeFullAccess, error) {
	origin, err := url.Parse(b.mcp.endpoint)
	if err != nil {
		return nil, err
	}
	origin = &url.URL{Scheme: origin.Scheme, Host: origin.Host}
	fa := &t3codeFullAccess{origin: origin, label: "Persona " + what + " " + agentutil.NewUUID()[:8]}

	var client struct {
		ClientID string `json:"client_id"`
	}
	if err := fa.postJSON(ctx, "/oauth/mcp/register", agentjson.Object{"client_name": fa.label,
		"redirect_uris": []string{t3codeSignInRedirect}, "token_endpoint_auth_method": "none"}, &client); err != nil {
		return nil, err
	}
	// The code grants what a full-access session holds (T3 Code's mcpClientScopes) and no more, for two minutes.
	out, err := Run(ctx, "", "auth", "pairing", "create", "--scope", "orchestration:read", "--scope", "orchestration:operate",
		"--scope", "settings:write", "--scope", "source-control:write", "--ttl", "2m", "--label", fa.label, "--json")
	if err != nil {
		return nil, err
	}
	var pairing struct {
		ID         string `json:"id"`
		Credential string `json:"credential"`
	}
	if json.Unmarshal(out, &pairing) != nil || pairing.Credential == "" {
		return nil, errors.New("t3 auth pairing create 没有给出配对码")
	}

	verifier, state := t3codeRandom(), t3codeRandom()
	sum := sha256.Sum256([]byte(verifier))
	resource := (&url.URL{Scheme: origin.Scheme, Host: origin.Host, Path: "/mcp"}).String()
	var approved struct {
		RedirectTo string `json:"redirectTo"`
	}
	err = fa.postJSON(ctx, "/oauth/mcp/decision", agentjson.Object{
		"authorization": agentjson.Object{"response_type": "code", "client_id": client.ClientID,
			"redirect_uri": t3codeSignInRedirect, "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
			"code_challenge_method": "S256", "state": state, "resource": resource},
		"decision": agentjson.Object{"_tag": "pairing-code", "access": "full-access", "code": pairing.Credential},
	}, &approved)
	if err != nil {
		if pairing.ID != "" { // not taken: it would stay usable until it expires
			_, _ = Run(context.Background(), "", "auth", "pairing", "revoke", pairing.ID)
		}
		return nil, err
	}
	back, err := url.Parse(approved.RedirectTo)
	if err != nil {
		return nil, err
	}
	q := back.Query()
	if e := q.Get("error"); e != "" {
		return nil, fmt.Errorf("T3 Code 没有批准: %s %s", e, q.Get("error_description"))
	}
	if q.Get("state") != state || q.Get("code") == "" {
		return nil, errors.New("T3 Code 的批准对不上这次登录")
	}

	form := url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {t3codeSignInRedirect},
		"client_id": {client.ClientID}, "code_verifier": {verifier}, "resource": {resource}}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := fa.post(ctx, "/oauth/mcp/token", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), &token); err != nil {
		return nil, err
	}
	if token.AccessToken == "" {
		return nil, errors.New("T3 Code 没有给出登录")
	}
	fa.mcp = newT3CodeMCP(resource, token.AccessToken)
	if err := fa.mcp.initialize(ctx); err != nil {
		fa.end(b.logf)
		return nil, err
	}
	return fa, nil
}

// t3codeRandom is a PKCE verifier or a state: 32 random bytes, base64url.
func t3codeRandom() string {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

// t3codeUploadPath is the form of the upload address T3 Code answers (AttachmentCreateUploadUrlResult.relativeUrl).
var t3codeUploadPath = lazyre.New(`^/api/attachments/upload/[\w.-]+$`)

// upload uploads pic and answers its attachment as t3_thread_send_attachments and t3_thread_launch take it. The bytes go
// to the upload address on the server's own origin, never to an address T3 Code names elsewhere.
func (fa *t3codeFullAccess) upload(ctx context.Context, pic t3codePicture) (agentjson.Object, error) {
	var res struct {
		AttachmentID string `json:"attachmentId"`
		RelativeURL  string `json:"relativeUrl"`
	}
	err := fa.mcp.call(ctx, "t3_attachment_prepare_upload", agentjson.Object{"upload": agentjson.Object{
		"type": "image", "name": pic.name, "mimeType": pic.mime, "sizeBytes": len(pic.data)}}, &res)
	if err != nil {
		return nil, err
	}
	if res.AttachmentID == "" || !t3codeUploadPath.MatchString(res.RelativeURL) {
		return nil, errors.New("T3 Code 给出的上传地址用不了")
	}
	attachment := agentjson.Object{"type": "image", "id": res.AttachmentID, "name": pic.name, "mimeType": pic.mime,
		"sizeBytes": len(pic.data)}
	if err := fa.post(ctx, res.RelativeURL, pic.mime, bytes.NewReader(pic.data), nil); err != nil {
		return nil, fmt.Errorf("uploading %s: %w", pic.name, err)
	}
	return attachment, nil
}

func (fa *t3codeFullAccess) postJSON(ctx context.Context, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return fa.post(ctx, path, "application/json", bytes.NewReader(raw), out)
}

// post POSTs body to path on the server's origin and decodes a JSON answer into out (when not nil).
func (fa *t3codeFullAccess) post(ctx context.Context, path, contentType string, body io.Reader, out any) error {
	u := *fa.origin
	u.Path = path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	resp, err := t3codeHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var refusal struct {
			Message          string `json:"message"`
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(raw, &refusal)
		return fmt.Errorf("T3 Code %s: HTTP %d %s", path, resp.StatusCode,
			agentutil.FirstNonEmpty(refusal.Message, refusal.ErrorDescription, refusal.Error))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// end closes the session's MCP connection and revokes the session, which `t3 auth session list` names by its client's
// name, on a context of its own: the message's may be over already.
func (fa *t3codeFullAccess) end(logf func(string, ...any)) {
	if fa.mcp != nil {
		fa.mcp.close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := Run(ctx, "", "auth", "session", "list", "--json")
	var sessions []struct {
		SessionID string `json:"sessionId"`
		Client    struct {
			Label string `json:"label"`
		} `json:"client"`
	}
	if err == nil {
		err = json.Unmarshal(out, &sessions)
	}
	revoked := false
	for _, s := range sessions {
		if s.Client.Label == fa.label && s.SessionID != "" {
			if _, rerr := Run(ctx, "", "auth", "session", "revoke", s.SessionID); rerr != nil {
				err = rerr
			} else {
				revoked = true
			}
		}
	}
	if err == nil && !revoked && fa.mcp != nil {
		err = errors.New("not listed")
	}
	if err != nil {
		logf("t3code bridge: revoking the full-access session it signed in with (%s): %v", fa.label, err)
	}
}
