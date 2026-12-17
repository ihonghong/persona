package meetingbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Hearing the meeting through its captions (docs/extensions/bots.md "When Feishu refuses the bot's audio"): when
// neither the app nor the owner gets the meeting's live audio (speak_unavailable realtime_refused), Persona cannot
// hear or speak, and the realtime voice that decides when someone addresses it has nothing to listen to. The meeting
// still has Feishu's captions (bots/events): they fill the live log and feed the meeting's conversation (#28501), and
// here the same decision runs on them, in two steps. A caption that calls on Persona by name (at its start, "Persona,
// …", "Hey Persona what …", or at its end after a comma, "…, Persona?"; never a mention in passing, "we should ask
// Persona"), in a meeting Persona attends as a participant, is asked about in the meeting's conversation as a caption
// question (recording capturePort.AskFromCaptions, the lines before it its context). The conversation answers only
// when the caption speaks to Persona itself, never a question meant for the owner or anyone else; otherwise the
// question ends no_answer and nobody hears of it. An answer goes where the meeting can still be told without audio:
// the owner's Feishu chat with the bot, and the meeting page's questions.

// defaultPersonaName is the name a caption calls Persona by, whatever the bot's app is called.
const defaultPersonaName = "Persona"

// captionAskTimeout bounds how long a caption question waits for the meeting conversation's answer.
const captionAskTimeout = 3 * time.Minute

// maxCaptionAsksPerPoll bounds the questions one poll starts (the meeting answers two at a time).
const maxCaptionAsksPerPoll = 2

// captionAsker is a capture port that can ask the meeting's conversation about a caption that named Persona (the
// recording module's capturePort): question askID about the lines up to at, answered when the returned ask is.
type captionAsker interface {
	AskFromCaptions(ctx context.Context, id, askID string, at float64) (recordingwire.LiveAsk, error)
}

// captionAsks is a session's part in asking about addressed captions: how far the captions were looked at, and the
// names Persona answers to (looked up once).
type captionAsks struct {
	checked int
	names   []string
}

// leadWords may come before a name called out at the start of a caption ("Hey Persona", "OK so Persona", "那 Persona").
var leadWords = []string{"hey", "hi", "hello", "ok", "okay", "so", "and", "well", "um", "uh",
	"嘿", "嗨", "喂", "哈喽", "你好", "那么", "那", "好的", "好", "请问", // i18n-ignore: words said in captions, matched as spoken
	"ねえ", "あの", "えっと", // i18n-ignore: words said in captions, matched as spoken
}

// followWords may follow a name called out at the start of a caption when no comma does ("Persona can you …",
// "Persona 你觉得呢"): words that speak to someone or ask something.
var followWords = []string{"you", "your", "can", "could", "would", "will", "please", "what", "what's", "whats", "how",
	"why", "when", "where", "who", "which", "do", "does", "did", "tell", "give", "help", "check", "find", "show",
	"remind", "summarize", "list",
	"你", "您", "请", "帮", "能", "可以", "给", "说说", "查", "告诉", "总结", "有没有", "是不是", "怎么", "为什么", "什么", "哪", // i18n-ignore: words said in captions, matched as spoken
	"あなた", "教えて", "お願い", "何", "どう", // i18n-ignore: words said in captions, matched as spoken
}

// callPunct ends a name called out: "Persona, …", "Persona: …", "Persona?".
const callPunct = ",，、:：!！?？.。…~" // i18n-ignore: punctuation in captions, matched as written

// addressesPersona says whether caption text calls on Persona by one of names (case-insensitively): the name at the
// caption's start (after a greeting) followed by punctuation, nothing, or a word that speaks to someone or asks
// something; or the name at its end after a comma. A name in passing ("we should upgrade Persona", "let's ask
// Persona", "Persona is our assistant") is a mention, not a call; and a name written in letters is a whole word
// ("personal" is not Persona).
func addressesPersona(text string, names []string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if calledAtStart(t, n) || calledAtEnd(t, n) {
			return true
		}
	}
	return false
}

// calledAtStart: t starts with name n (after up to three greeting words) and goes on as a call does.
func calledAtStart(t, n string) bool {
	rest := t
	for range 3 {
		trimmed := trimLeadWord(rest)
		if trimmed == rest {
			break
		}
		rest = trimmed
	}
	if !strings.HasPrefix(rest, n) {
		return false
	}
	after := rest[len(n):]
	if after == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(after)
	if strings.ContainsRune(callPunct, r) {
		return true
	}
	if latinWordRune(r) && isLatinName(n) {
		return false // "personal …": the name is part of a longer word
	}
	after = strings.TrimSpace(after)
	for _, w := range followWords {
		if strings.HasPrefix(after, w) && (!isLatinName(w) || wordEnds(after, len(w))) {
			return true
		}
	}
	return false
}

// calledAtEnd: t ends with name n (before closing punctuation), a comma before it ("…, Persona?").
func calledAtEnd(t, n string) bool {
	body := strings.TrimRight(t, " ?？!！.。…~") // i18n-ignore: punctuation in captions, matched as written
	if !strings.HasSuffix(body, n) {
		return false
	}
	before := strings.TrimRight(body[:len(body)-len(n)], " ")
	if before == "" {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(before)
	return r == ',' || r == '，' || r == '、'
}

// trimLeadWord is t without one greeting word at its start (and the spaces and punctuation after it), t when it has
// none.
func trimLeadWord(t string) string {
	for _, w := range leadWords {
		if !strings.HasPrefix(t, w) || isLatinName(w) && !wordEnds(t, len(w)) {
			continue
		}
		return strings.TrimLeft(t[len(w):], " "+callPunct)
	}
	return t
}

// wordEnds says whether a word ends at s[i]: the end of s, or anything but a letter or digit of a word-spaced script.
func wordEnds(s string, i int) bool {
	if i >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return !latinWordRune(r)
}

// isLatinName: s is written in a word-spaced script (it needs word boundaries).
func isLatinName(s string) bool {
	for _, r := range s {
		if !latinWordRune(r) && r != '\'' && r != ' ' {
			return false
		}
	}
	return true
}

func latinWordRune(r rune) bool {
	return r < 0x2E80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
}

// personaNames are the names a caption calls Persona by: Persona, and the bot's own name when it has another.
func (sess *session) personaNames(ctx context.Context) []string {
	sess.mu.Lock()
	names := sess.heard.names
	sess.mu.Unlock()
	if names != nil {
		return names
	}
	names = []string{defaultPersonaName}
	infoCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	info, err := sess.client.BotInfo(infoCtx)
	cancel()
	if err == nil {
		if n := strings.TrimSpace(info.Name); n != "" && !strings.EqualFold(n, defaultPersonaName) {
			names = append(names, n)
		}
	}
	sess.mu.Lock()
	sess.heard.names = names
	sess.mu.Unlock()
	return names
}

// addressedCaption is a caption that called Persona, and where it ends on the recording's timeline.
type addressedCaption struct {
	key     string
	speaker string
	text    string
	at      float64
}

// askAddressedCaptions looks at the captions that came since the last look: while the meeting runs on captions and
// Persona attends it as a participant, each one that calls on Persona is asked about in the meeting's conversation.
// Other times they are only marked looked at, so turning back to captions never answers old lines. It runs on the
// session's poll (the run goroutine, ctx the session's), after the captions were taken in.
func (sess *session) askAddressedCaptions(ctx context.Context) {
	asker, ok := sess.capture.(captionAsker)
	onCaptions := ok && sess.speakUnavailable() == recordingwire.SpeakRealtimeRefused &&
		sess.currentAttendance() == recordingwire.AttendanceParticipant
	sess.mu.Lock()
	from, end := sess.heard.checked, len(sess.captions)
	if !onCaptions || from >= end {
		sess.heard.checked = end
		sess.mu.Unlock()
		return
	}
	sess.mu.Unlock()

	names := sess.personaNames(ctx)
	sess.mu.Lock()
	var calls []int
	for i := from; i < end; i++ {
		if addressesPersona(sess.captions[i].text, names) {
			calls = append(calls, i)
		}
	}
	recordingID := sess.recordingID
	if len(calls) == 0 {
		sess.heard.checked = end
		sess.mu.Unlock()
		return
	}
	sess.mu.Unlock()
	if len(calls) > maxCaptionAsksPerPoll {
		calls = calls[len(calls)-maxCaptionAsksPerPoll:] // the latest: an older call was likely answered by the talk since
	}
	// The question is made of the live log's lines before it: upload the captions first so they are there (this also
	// calibrates the caption clock, so where the caption ends is read after it). A failed upload asks nothing now: the
	// captions are looked at again on the next poll.
	if _, err := sess.uploadState(ctx, false); err != nil {
		sess.svc.logf("meetingbot: upload before a caption question failed recording=%s: %v", recordingID, err)
		return
	}
	var found []addressedCaption
	sess.mu.Lock()
	for _, i := range calls {
		c := sess.captions[i]
		if sess.clock == nil {
			continue
		}
		_, at := sess.clock.CaptionSpan(c.startTimeMs, c.endTimeMs, c.seenAt)
		key := c.sentenceID
		if key == "" {
			key = fmt.Sprintf("%s|%s|%d", c.speaker, c.text, c.startTimeMs)
		}
		found = append(found, addressedCaption{key: key, speaker: c.speaker, text: c.text, at: at})
	}
	sess.heard.checked = end
	sess.mu.Unlock()
	for _, c := range found {
		sess.svc.logf("meetingbot: a caption called on Persona recording=%s; asking the meeting conversation", recordingID)
		sess.svc.wg.Add(1)
		go func() {
			defer sess.svc.wg.Done()
			sess.askCaption(ctx, asker, recordingID, c)
		}()
	}
}

// askCaption asks the meeting's conversation about caption c and sends its answer to the owner; a caption that was not
// for Persona (the question ends no_answer) tells nobody.
func (sess *session) askCaption(ctx context.Context, asker captionAsker, recordingID string, c addressedCaption) {
	askCtx, cancel := context.WithTimeout(ctx, captionAskTimeout)
	defer cancel()
	a, err := asker.AskFromCaptions(askCtx, recordingID, captionAskID(recordingID, c.key), c.at)
	if err != nil {
		sess.svc.logf("meetingbot: asking about a caption failed recording=%s: %s", recordingID, errCategory(err))
		return
	}
	answer := strings.TrimSpace(a.Answer)
	if a.State != "answered" || answer == "" {
		sess.svc.logf("meetingbot: a caption question got no answer recording=%s state=%s reason=%s", recordingID, a.State, a.Error)
		return
	}
	lang := sess.svc.host.UserLang()
	sess.mu.Lock()
	title := sess.topic
	sess.mu.Unlock()
	if title == "" {
		title = i18n.T(lang, "botcard-meeting.default_title")
	}
	speaker := c.speaker
	if speaker == "" {
		speaker = i18n.T(lang, "botcard-meeting.caption_someone")
	}
	msg := i18n.T(lang, "botcard-meeting.caption_answer", i18n.Args{"title": title, "speaker": speaker, "heard": c.text, "answer": answer})
	client, ownerOpenID, _, ok := sess.toOwner()
	if !ok || ownerOpenID == "" {
		return // nobody to tell: joining is off, the meeting is another owner's (or not known) or its pick was revoked
	}
	sendCtx, cancelSend := context.WithTimeout(ctx, cardCallTimeout)
	defer cancelSend()
	if _, _, err := client.SendUser(sendCtx, ownerOpenID, botcard.TypeText, botcard.TextContent(msg), "cap-"+captionAskID(recordingID, c.key)[:32]); err != nil {
		sess.svc.logf("meetingbot: sending a caption answer failed recording=%s: %s", recordingID, errCategory(err))
		return
	}
	sess.svc.logf("meetingbot: answered a caption question recording=%s", recordingID)
}

// captionAskID is the question id of caption key in recording (a UUID, the same on every try).
func captionAskID(recordingID, key string) string {
	sum := sha256.Sum256([]byte("persona-caption-ask:" + recordingID + ":" + key))
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
