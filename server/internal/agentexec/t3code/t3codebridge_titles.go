package t3code

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/agentjson"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Thread titles (docs/integrations/engines.md "T3 Code", #26856). T3 Code titles a thread a caller launches with the
// title the caller gives, else the message's first line, and keeps it as a name chosen on purpose unless the launch
// asks it to name the thread itself. A to-do's New Agent opens its message with one of Persona's context blocks, so a
// thread started from it was listed in both apps under the block's opening tag, never replaced. So the bridge:
//
//   - launches a thread under what its first message says (t3codeLaunchTitle), the way Persona titles other engines'
//     sessions by their first prompt, never under a context block's tag;
//   - asks T3 Code to name the thread with its own title model, as its app names the threads it starts: at launch where
//     T3 Code takes that (namesAtLaunch), else with t3_thread_update's regenerate_title once the thread is launched,
//     in the background so the start answers at once (nameLater);
//   - renames the thread in T3 Code when it is renamed in Persona (t3_thread_update's rename).
//
// T3 Code's titles, a generated one or a rename made in T3 Code, reach Persona with its thread list. A rename and a
// title request act on the thread, so T3 Code holds them to the caller's mode ceiling: one for a thread above the
// bridge's ceiling goes with a full-access session signed in for it and revoked after (actOnThread).

// t3codeNameWait is how long the background request for a thread's generated title may take, the full-access
// sign-in included.
var t3codeNameWait = time.Minute

// t3codeLaunchTitle is the title a thread is launched with: the first line of what its first message says, Persona's
// context blocks and injected lines left out (transcript.Title; the title of a block when the message is only that),
// cut to 80 characters; "Pictures" for a message of pictures only.
func t3codeLaunchTitle(text string) string {
	line := t3codeTitleOf(transcript.Title(text))
	if line == "" {
		line = t3codeTitleOf(text)
	}
	if line == "" {
		return "Pictures"
	}
	if utf8.RuneCountInString(line) <= 80 {
		return line
	}
	return strings.TrimSpace(string([]rune(line)[:79])) + "…"
}

// nameLater asks T3 Code to name the thread th, just launched without asking, from its messages. It runs in the
// background, past the start's request; a failure is logged and the thread keeps its launch title.
func (b *t3codeBridge) nameLater(ctx context.Context, th t3codeThreadListed) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3codeNameWait)
	go func() {
		defer cancel()
		args := agentjson.Object{"threadId": th.ThreadID, "action": "regenerate_title"}
		if err := b.actInMode(ctx, th.RuntimeMode, "title", "t3_thread_update", args, nil); err != nil {
			if b.logf != nil {
				b.logf("t3code bridge: naming thread %s: %v", th.ThreadID, err)
			}
			return
		}
		b.wakeSoon()
	}()
}

// rename renames the thread threadID in T3 Code to title.
func (b *t3codeBridge) rename(ctx context.Context, threadID, title string) error {
	args := agentjson.Object{"threadId": threadID, "action": "rename", "title": title}
	err := b.actOnThread(ctx, threadID, "rename", "t3_thread_update", args, nil)
	var signIn *t3codeSignInError
	if errors.As(err, &signIn) || t3codeEscalationDenied(err) {
		if b.logf != nil {
			b.logf("t3code bridge: renaming thread %s: %v", threadID, err)
		}
		return &rpc.Error{Code: "unsupported", Message: "unsupported: 这个线程的权限比 Persona 拿到的高，请在 T3 Code 里改名"}
	}
	if err != nil {
		return err
	}
	b.wakeSoon()
	return nil
}
