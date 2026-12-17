# Urgent calls

When something can't wait, the assistant rings the owner's iPhone like a phone call (#8734). Answering starts a voice conversation with Persona about that matter: what happened, what it needs, and the owner answers or decides by voice. Audience: everyone using Assistant; the settings are plain words and the feature is off until the owner turns it on.

Status (#8734): built so far are the relay's `voip` push (`../operations/push-relay.md` "VoIP pushes"), the hub's `call.ring` and phone registration, the manager's side: the settings, the gates, the calls and their retries and reminders, and the iPhone app: PushKit and LiveCommunicationKit, the companion notification, the call page one turn at a time (the speech extension's voice or the phone's, the phone's own recognition) and Settings › Notifications › Urgent Calls. The web shows each call as a row in its conversation at the time it rang (`GET /api/v1/assistant/calls?conversation=`, read again on the `urgent_call` message): how it went, opening to why Persona called, what came of it and what was said. A realtime voice call (the voice extension's `mode: "call"`) follows.

An urgent call is the top step of the existing escalation (P0 push + Needs you, `../design/proposals/main-chat-availability.md`), never a parallel channel: whenever a call is not allowed or cannot reach the phone, the matter goes out exactly as a P0 push and stays in Needs you.

## When it rings

Off by default (`assistant.urgent_call.enabled`). When on, only two kinds of matter ring:

- **The owner asked for this one** (`why: "owner_asked"`): a specific request in the conversation ("call me if the deploy breaks", "call me at 7 tomorrow"). The tool carries `owner_quote`, which must appear word for word (spacing aside, at least 4 characters) in a message the owner wrote in that conversation within 7 days, among its last 50 turns: not the assistant's words, a message forwarded in, someone else's in a group or a scheduled run's prompt. A scheduled follow-up runs as a turn in the conversation that asked for it, so its call quotes the owner's request there.
  A general "call me if anything comes up" is not a request for any one matter.
- **It matches a rule in "what counts as urgent"** (`why: "rule"`, `rule: <id>`), and is happening now or about to, so that waiting makes it worse. The list starts with three rules the owner may edit or delete (and restore):
  - `money_loss`: money or resources being lost: runaway charges, deleted resources, fraudulent payments;
  - `harm`: personal harm or safety: smoke, gas or water alarms, a call for help, a fall alert;
  - `agent_disaster`: a catastrophic agent error: data deleted for good, a production incident, an irreversible outbound send (keys pushed to a public repository, a mass email to customers).

  The owner adds rules in free text, in Settings or by telling Persona ("from now on, call me about anything to do with picking up the kids"). Persona reads the rule back and adds it with `persona_settings` (`urgent_call.rules`: get, add, update, remove); like every setting the assistant changes, it takes effect only once the owner approves the card on the phone. Every rule goes into the assistant's instructions with its id. An unedited default uses the fuller definition in the prompt (`prompts/assistant/urgent_rule_<id>.md`), in the owner's language (Chinese, English or Japanese, as the assistant answers), as is the rule text a call keeps.

While urgent calls are off the assistant sees nothing of them: the `urgent_call` tool is listed and the instructions' "加急来电" section written only while they are on (the manager tells the hub with `assistant.tools_changed`, and the node starts the conversation again with the new instructions on its next idle message).

Before calling about an agent's error, the assistant stops or pauses that agent when it can.

### Hard gates (manager)

A call that fails any of these goes out as a P0 push instead and is counted as `call_skipped` with the reason:

| Gate | Reason |
| --- | --- |
| The feature is on | `off` |
| `owner_asked`: the quote is the owner's own words in this conversation within 7 days | `no_quote` |
| `rule`: the id is in the current list; `happening` is one factual line (8–120 characters) | `no_rule`, `no_happening` |
| There is something for the owner to do: an open card, or the notice's action | `no_action` |
| The matter has not rung before (same card or `related_key`), the retry aside (oncall keys retained 7 days) | `already_called` |
| Not inside the urgent-call quiet hours, if the owner set any (none by default; oncall P0 may override only when `oncall_p0_break_quiet` is explicitly enabled) | `quiet` |
| Fewer than `daily_cap` matters rang today (1–10, default 3); a matter's one retry is not counted again | `cap` |
| At least 10 minutes since a call about another matter | `spacing` |
| A phone or ringing computer can take calls (VoIP registered or computer ringing enabled) | `no_phone` |
| Oncall trigger is enabled (`triggers.oncall.enabled`) | `trigger_off` |
| Oncall source is the built-in `larkcli` connector and matches the owner's `trusted_senders` (and optional `trusted_chats`) whitelist | `no_trusted_source`, `untrusted_source` |
| Oncall card has a valid `SentAt` within the 15-minute freshness window (older or undated cards push only) | `stale` |
| Oncall severity (`P0` / `P1`) meets `triggers.oncall.min_severity` | `severity_filtered` |
| Oncall card explicitly assigns or directly `@`-mentions the owner on that card (never `@all`, cc, or topic inheritance) | `not_addressed` |
| Matter was not already handled in Persona before the push-first window elapsed | `already_handled` |
| Owner is not currently active at a computer (`DesktopActive`) | `at_computer` |
| Owner is not currently in a non-all-day calendar meeting (when a calendar snapshot is connected) or active recording | `in_meeting` |

The call record keeps which rule matched (id and its text at the time). Oncall notices always push first and escalate to a call only if unhandled after the configured 2–5 minute window (default 3 minutes). Transient settings, runtime, store, or dial failures during either initial observation or due escalation keep the item with 30-second backoff (up to 3 attempts) before falling back to a P0 push (body-free when settings/exit-policy could not be read). The initial observation's retry queue lives only in the manager's memory: it holds up to 64 cards, and a card must be inside the 15-minute freshness window when it first enters it; a card that entered fresh keeps its attempts as it ages past the window, so it ends in its own push (push only, no call, once stale) or the fallback push, never in nothing. A card the full queue pushes out gets the body-free P0 push at once. A retry that is running is out of the queue (cards arriving meanwhile cannot push it out, and if it fails again it keeps its attempt count); a new observation of the same card meanwhile leaves the card to that retry, and if that observation gets through, the retry makes no push of its own (not its push, its stale push or a fallback push) unless that observation only found the escalation the retry itself had queued. A card the owner handles while it waits is dropped when its retry has read the settings and the day's calls, before it writes anything, or, failing that, just before its push (no push, no escalation, no `queued` log line), and gets no fallback push either, and a manager restart during the failure loses the queue (its cards are neither pushed nor rung).

## Flow

```
assistant / supervisor: urgent_call{title, why, owner_quote | rule + happening, card?}
  → manager gates → urgent_calls row (ringing) → bus call.ring → hub
hub → each phone with a VoIP token: voip push, sealed, ttl 30 s
    + with computers: each browser that rings, no page open: Web Push kind call; each page that rings: counted
manager → urgent_call {state: ringing} to the apps once a device took the ring (pages that ring show the call)
phone: PushKit → open the payload → report the call (LiveCommunicationKit) + companion notification
  ├─ 45 s unanswered → missed → manager rings once more after 3 minutes → still missed: fallback
  ├─ declined → no retry; P0 push, the card stays in Needs you
  ├─ handled elsewhere (the card answered) → manager broadcasts the end → phone ends the call
  └─ answered → voice: start{protocol 2, target: the matter's conversation, mode: "call", call_id}
                 or one turn at a time (speech extension / the phone's voice; the phone's recognition)
     → Persona says what happened and why now → the question → the owner decides → Persona reads it back
       → the answer goes to the card → what happens next → hang up
  → ended: duration, outcome, transcript on the urgent_calls row; a call row in the conversation
```

### Mainland China iPhones

LiveCommunicationKit, not CallKit's `CXProvider`: apps on the China App Store may not use CallKit, while LiveCommunicationKit (iOS 17.4+) is what calling apps there use. No binary in the app may even link CallKit; CI and the release checks enforce that (`../operations/release.md` "No CallKit"). On some iPhones sold in mainland China the incoming call shows only as a top banner or in the Dynamic Island. So every call also posts a silent time-sensitive **companion notification** ("Persona is calling you: <title>") that stays after the call UI goes and opens the call page; it is withdrawn once the call is answered, ends or is handled elsewhere.

After two unanswered calls: a time-sensitive push "Missed urgent call: <title>", the Feishu reminder where set up, the card at the top of Needs you with **Call back**, and reminders at 10 and 30 minutes until it is handled anywhere.

Calls ring like ordinary calls: aloud in ring mode, vibration only in silent mode.

### Who rings (#20622 plan, decision D1)

Every device that can ring rings at once, and the first to answer has the call (`POST /api/v1/assistant/calls/{id}/state`
answered; a later answer gets 409); the others stop on the `urgent_call` event (a phone) or the next page load (a
browser's notification). Besides the phones, the computers ring unless the owner turned off `ring_computers` (on by
default): `call.ring` carries `computers`, and the hub (`server/internal/hub/urgent_call_web.go`) counts every full-role
Persona page open now that rings for calls, and pushes `kind: "call"` (the call's `id`, `call_kind`, `conversation_id`,
`attempt`, a title by kind in the browser's language, the matter's title, a link to its conversation; tag `call:<id>`,
high urgency, the ring's TTL) to every browser with Web Push and no page open that rings for calls. A page and a
browser say they ring with `urgent_call_ring`: in `client_hello`'s features, in the push subscription's. One that does
not (a page from before) is neither counted nor pushed, so a call never counts as rung where nothing shows it, and
`no_phone` still means no device can ring. Once a device took the ring the manager tells the apps (`urgent_call`,
`state: "ringing"`): a page that rings shows the incoming call from it; the iPhone app ignores `ringing`. Quiet hours,
the daily cap and the other gates are the manager's, before any device rings. The web's side (the incoming call card, the notification,
Call back, the setting's switch): [web.md](../web/web.md) "Incoming calls".

### On the phone: the shared call manager (#9290)

The urgent call is a system call of the app's one call manager (`PersonaCalls`, `docs/apple/calls.md`), shared with the owner's calls to Persona: one LiveCommunicationKit `ConversationManager` and one state machine per call. `UrgentCallCenter` keeps what is the ring's own (the PushKit report, the companion notification, the 45 s ring, missed, the manager's reports). The manager has two call groups, so an urgent call during a call to Persona offers **Hold & Accept**; once the urgent call is over the app takes the call to Persona off hold again.

An iPhone or iPad app running on a Mac does not offer urgent calls. The Mac's LiveCommunicationKit lacks delegate-requirement symbols the iPhone framework exports, which otherwise stops dyld before the app opens (#9948). The framework is weakly linked, and the `isiOSAppOnMac` platform cut makes no manager or delegate and no VoIP registration; Settings › Notifications omits Urgent Calls. iPhone and iPad behavior is unchanged.

- **The name.** The incoming call's handle is the assistant's name (`Persona.name` of the look on screen, "Persona" for the built-in Mochi and when it has none; `CallHandle.name`), as for a call to Persona: the system's call UI, the Lock Screen and Recents show the handle's value and ignore its display name (FB24933340). The call's name (below, "Privacy") goes only in the display name, in case the system ever shows it, so the title never lands in Recents. The call id is no longer in the handle.
- **Sound.** Answered, the call sounds like a phone call: from the earpiece, or the Bluetooth headset or car that is connected, never the loudspeaker by itself (owner decision, 2026-11-17; it was the loudspeaker before #9290). The manager sets the same audio category for both kinds of call (`.playAndRecord`, `.voiceChat`, Bluetooth hands-free and A2DP, no `.defaultToSpeaker`). The page's **Speaker** and the system's call UI move it to the loudspeaker and back; while Bluetooth, a car or headphones can take the call the page's **Audio** opens the system's route picker instead.
- **The page.** The assistant's small face and its name in its header over Urgent Call (who is calling, as on the call screen: the call's own name, taken as it rang, as its handle says it), and the call screen's round controls under what the call is about (`docs/design/DESIGN_SYSTEM.md` "Call screen"): Mute, Speaker or Audio, Resume when the call is on hold and its sound did not come back, and Hang Up; its line says On Hold or Muted when it is.
- **Nothing in the app ends it.** While it rings (once the system shows it) or is answered, dictation, recordings and voice chats are refused, as during a call to Persona (`docs/apple/calls.md`, "Nothing in the app ends a call").
- **Mute** (the page, the system's call UI, AirPods): Persona stops listening and keeps speaking. What it was hearing when the mute came is not taken as the owner's answer; it listens again once unmuted, and a muted wait does not count as silence.
- **Hold** (Hold & Accept, a long press on Mute in the system's call screen, an interruption such as a phone call): nothing is said or heard until it ends; a line the hold cut is said again after it, shown once in the transcript. An interruption never ends the call: the app tries to get the sound back and, failing that, offers Resume.
- **Voice chat.** Answering during an in-app or CarPlay voice chat ends the voice chat first, so its audio cannot end the call's (`VoiceEnd.urgentCall`, "Ended for Persona's urgent call", with Continue); the chat keeps its loudspeaker while the call only rings. While an urgent call rings or is on, a voice chat (any page's Voice Chat, its Continue, CarPlay) and a call to Persona are refused with "Finish the urgent call first". A call Focus or Do Not Disturb kept from ringing refuses nothing until it is answered from its companion notification; answered there during a call to Persona, that call goes on hold first, as with Hold & Accept.

### Review meeting calls (#19127)

The weekly review's meeting rings through the same path ([weekly-review.md](weekly-review.md) "The call"): at the time
the owner booked, the weekly-review extension asks the manager to ring (`appointments.ring`), as a call with
`why: "review"` whose matter is the review (`review:<id>`). Booking the time was the owner's consent, so the hard gates
above do not apply: it rings with urgent calls off, needs no rule, quote or card, is not counted toward `daily_cap`, and
neither keeps an urgent matter ten minutes away nor is kept away by one. It does not ring inside the urgent calls' quiet
hours (when the owner set them), or while another call rang less than 15 minutes ago and still rings or is on; then
nothing rings and the module pushes instead. It rings once: missed or declined, the manager neither rings again nor
pushes (the module sends one push with Call me now), and a call that never reports is counted missed after 75 seconds
as any other.

The ring and the call say what it is: `kind: "review"` in `call.ring` and the VoIP push, so the phone names the call
before it reads it, and `kind`, `review` (the review's id) and `max_seconds` (600: the owner's ten minutes) on `GET
/api/v1/assistant/calls/{id}`. The call talks in a conversation of its own, started before the first ring with the
review as its first message (origin `weekly_review`, `origin_ref` the review's id; message source `weekly_review`, never
the owner's words) and used again for every call about the same review; its call rows and transcript are kept there.
When that conversation cannot start (the assistant's computer is offline), the call rings without one. An iPhone app
from before #19127 shows the call as an urgent one and reads its title and conversation as it would any.

On the iPhone (`UrgentCallCenter`, `UrgentCallSession`) a review call is named for the meeting, adds no "Missed urgent
call" notice (the module's push says it), and, once answered, is handed to the weekly-review module, which walks the
review with the session's voice ([weekly-review.md](weekly-review.md) "On the iPhone"); the session ends it at
`max_seconds`. PushKit stays registered while a review meeting is booked, urgent calls on or off (`UrgentCallPush`).

### Voice approval

In an answered outbound realtime call (`mode: "call"`), spoken approvals follow a server-enforced three-tier fail-closed policy:

- **Low risk (direct after owner speaks)**: ordinary voice-answerable questions, manager-verified read-only commands (`ReadOnlyCommand`), and workspace-scoped non-hidden read tools (`Read`, `Grep`, `Glob`, `LS`, rejecting paths outside the workspace (an absolute path outside it, a home-directory path such as `~`, `~/notes` or `~user/notes`, a path starting with a variable such as `$HOME/notes`, or `..` climbing out), absolute, `~` and `..` globs, and dot-prefixed paths such as `.env` or `.git/config`, in every path key of the input, also when a `Grep` glob or `include` or a `Glob` pattern names them: `**/.env*`, `.git/**`, `{.env,x}`, `{,}.env`; a `./` segment is fine). Each brace alternative of a glob is checked as a name of its own (`{/etc/passwd,README.md}`, `{,~}/secrets.txt` stay high). A glob whose first character the hub would have to work out the way the matcher does stays high: a character class other than letters, digits and `a-z`/`A-Z`/`0-9` ranges (`*[.]env`, `[^a-z]env`), a brace inside a class or a class inside braces (matchers read `[a{,-}z]env` as a class holding the range from `,` to `}`, which takes in `.` and matches `.env`), a class left open, an escape, negation, extended-glob syntax, or braces it does not expand (nested, unbalanced, or past its bounds: 1 KiB, 8 brace groups, 64 names, checked before it expands any). So does a path or glob written for a Windows computer (a backslash or a drive such as `C:`), which the hub cannot resolve. The input must be one JSON object (not empty, `null`, an array or a string) in which each key appears once, also once decoded (`"\u0063ommand"` is `command`) and across spellings of one key (`file_path` and `filePath`); keys are matched exactly as the runtimes spell them, and any other key, or another spelling (`File_Path`), stays high. Plain wildcards are allowed (`**/*.go`); they can match a leading dot, as a search with no glob can when the runtime includes hidden files (Claude Code's `Grep` and `Glob` do), so this keeps on screen a read that names a hidden file, not every search that could reach one.
- **Medium risk (verbatim target read-back + explicit "confirm" after reply-end)**: raw ASCII-only (`[A-Za-z0-9 ._/=:-]`, no quotes, braces, brackets, globs, or shell metacharacters) exact local test commands (`go test` with `.`, `./...` or `./` package paths, never an import path or pattern such as `github.com/…`, `all` or `std`, which under `GOFLAGS=-mod=mod` fetches and runs code from outside the workspace, and only `-run`, `-count`, `-v`, `-race`, `-short`, `-timeout`, `-cover` without path-bearing flag values, plus zero-argument `npm test`, `make test`, `cargo test`), as the input's only command (`command`, or `cmd`, never both and never another spelling such as `Command`), in the session's own directory, with no environment and no key besides a description, a timeout or running in the background, under the same one-object rule as read tools. The read-back takes the command from the same key the tier checked, so it always names the command being approved. Confirmation is bound to the active card ID, cleared on card switch, requires the speech gate on, and requires the owner's speech to begin strictly after the read-back reply ends (`reply-end`).
- **High risk (strictly on-screen only)**: all file writes (`Edit`, `Write`, `MultiEdit`, `NotebookEdit` — the hub cannot verify node-side symlink realpaths), all plans (`IxPlan`), delete, outward send, deploy, forms/secrets, hub-classified owner decisions (`DecisionClass`), private/owner-proposal/batch cards, and any command outside the exact local-test whitelist.

After an ended call, the owner may rate once whether the call was worth it (`POST /api/v1/assistant/calls/{id}/feedback`). Two consecutive "push would have been enough" verdicts for the same rule automatically tighten that rule by one step and record an undoable entry (`POST /api/v1/assistant/urgent-call/undo-tighten`).

## Settings

`assistant.urgent_call` (manager setting, Settings › Notifications › Urgent calls; `GET` / `PUT /api/v1/assistant/urgent-call`):

```json
{
  "enabled": false,
  "rules": [
    {"id": "money_loss", "builtin": true},
    {"id": "harm", "builtin": true},
    {"id": "agent_disaster", "builtin": true},
    {"id": "r_3f9a", "text": "Anything about picking up the kids"}
  ],
  "daily_cap": 3,
  "quiet": null,
  "retry_minutes": 3,
  "ring_computers": true
}
```

`ring_computers` ("Who rings" above) is said either way in `GET`; a `PUT` without it (an app from before) keeps the saved
value.

A stored document this version does not accept (one that does not decode or has a value out of range, as after a
rollback) reads as the defaults, with calls off: `GET` and `persona_settings` show them, and an oncall card that
arrives meanwhile is neither pushed nor retried. `persona_settings` changes and automatic tightening refuse to build on
it; the owner's `PUT` replaces it, still under the revision check, and the manager logs that it did. Only a store that
cannot be read is an error (`503`).

`builtin` rules without `text` use the built-in wording in the owner's language; editing one stores its `text`. `quiet` is `{"start":"23:00","end":"07:00"}` in the owner's time zone, or null.

Proactive Feishu oncall trigger settings and undoable automatic tightenings are declared server-side in `internal/assistant/settings` and `internal/assistant/settingsmeta` (with `en`, `zh-Hans`, and `ja` labels/descriptions via `persona_settings`, and stored in `assistant.urgent_call` with Postgres revision CAS):

- `assistant.urgent_call.oncall.enabled` (`bool`, default `false`): per-trigger switch for Feishu oncall P0/P1 alerts (inactive until `trusted_senders` is non-empty).
- `assistant.urgent_call.oncall.p0_break_quiet` (`bool`, default `false`): allow only oncall P0 notices to ring during quiet hours (P1 never breaks quiet hours).
- `assistant.urgent_call.oncall.push_window_minutes` (`int` 2–5, default `3`): push-before-call wait window before escalating an unhandled card.
- `assistant.urgent_call.oncall.min_severity` (`"P1"` or `"P0"`, default `"P1"`): minimum severity eligible to ring.
- `assistant.urgent_call.oncall.trusted_senders` (`[]string`, default `[]`): Feishu bot `app_id` / `open_bot_id` whitelist (`get` also lists recently observed candidate bots from `oncall_candidates` and states why an empty list keeps the trigger inactive).
- `assistant.urgent_call.oncall.trusted_chats` (`[]string`, default `[]`): optional Feishu `chat_id` filter.
- `assistant.urgent_call.auto_tightenings` (`get` / `remove`): lists active automatic tightenings and undoes an entry by `id` or `rule_id`.

## Wire

| Where | What |
| --- | --- |
| Tool `urgent_call` | `{title (≤ 30 characters, shown on the lock screen), why: "owner_asked" \| "rule", owner_quote?, rule?, happening?, interaction_id?, body?}` → text for the model: ringing (and when it rings again), or why it did not ring and that the matter went as a P0 notification |
| `persona_settings` `urgent_call.rules` | get, and add `{text}` / update `{id, text}` / remove `{id}` through the owner's approval card |
| `persona_settings` `assistant.urgent_call.*` | `oncall.enabled`, `oncall.p0_break_quiet`, `oncall.push_window_minutes`, `oncall.min_severity`, `oncall.trusted_senders`, `oncall.trusted_chats`, `auto_tightenings` (`get`/`set` or `get`/`remove` through the owner's approval card) |
| A scheduled follow-up | Its run is a turn in the conversation that asked for it, so "call me at 7" is that turn's `urgent_call` with the owner's words |
| Bus `call.ring` (manager → hub) | `{call: {id, title, conversation_id, interaction_id?, attempt, ttl, kind?}}` → `{devices, reason?}`; `kind` `review` for a review meeting's call, absent for an urgent one |
| VoIP push (sealed) | `{"urgent_call": {"id", "title", "manager", "conversation_id", "attempt", "kind"?}, "iat", "hub_id"}` |
| `POST /api/v1/devices` | adds `voip_token`, `voip_grant`, `voip_error` (relay registration with topic `<bundle id>.voip`) |
| `GET /api/v1/assistant/calls?conversation=<id>` | The conversation's calls of the last 30 days, for its call rows |
| `GET /api/v1/assistant/calls/{id}` | the matter: title, why, rule text, happening, the card, conversation, `context_packet`, `feedback`; a review meeting's call adds `kind`, `review` and `max_seconds` |
| `POST /api/v1/assistant/calls/{id}/state` | `{state: "answered" \| "declined" \| "missed" \| "ended" \| "seen", seconds?, outcome?, transcript?}` |
| `POST /api/v1/assistant/calls/{id}/feedback` | `{verdict: "worth_it" \| "push_enough"}` (ended calls only, once per call; two consecutive `push_enough` tighten the rule) |
| `GET` / `PUT /api/v1/assistant/urgent-call`, `POST …/test`, `POST …/undo-tighten` | The settings (`triggers`, `oncall_p0_break_quiet`, `auto_tightenings`), `oncall_candidates`, how many matters rang today; a test call; undo an automatic tightening by `id` or `rule_id` |
| WebSocket `urgent_call` (ws.broadcast) | `{id, state, conversation}`: ends a ringing call handled elsewhere |
| Voice `start` | `mode: "call"`, `call_id`; feature `call` |

## End-to-end check

`TestUrgentCallEndToEnd` (`server/internal/hub/urgent_call_e2e_test.go`) rings through every real piece between the
assistant and the push relay: the assistant's `Service` and its `BusHub` on the hub's bus (`connectAssistant`), the
hub's `call.ring` and pushes, and one phone (`callHub`) that registered an alert token and a PushKit token with a fake
relay. The assistant keeps its settings and calls in memory (`urgentCallStore`), so the test needs no database and no
device. It is an ordinary Go test, not a merge gate of its own. It catches what the component's own tests cannot: the
manager finds the ring with a type assertion and the hub forwards `urgent_call` by its event type, so a move that loses
either still compiles.

```
cd server && go test -count=1 -v -run TestUrgentCallEndToEnd ./internal/hub/
```

| Subtest | Passes when |
| --- | --- |
| The test call (`POST /api/v1/assistant/urgent-call/test`) | The route answers `devices: 1`. The phone gets one `voip` push whose sealed payload opens to `urgent_call` with the call's id and `manager: "assistant"`. The call's row is `ringing`. An app's WebSocket gets `urgent_call` with that id and `state: "ringing"` |
| A matter that matches a rule: calls turned on through `PUT /api/v1/assistant/urgent-call`, then the `urgent_call` tool as a node's `mcp.call` reaches the manager | The tool answers "Ringing the owner's phone now (call …)", with the same push, row and message as the test call |
| Calls off: the P0 fallback | The tool answers "Did not ring … Sent it as a P0 notification". The phone gets one `alert` push titled with the matter's title. No call is kept |

The fallback's other paths (a failed gate, a ring no phone took, the pushes after a missed or declined call) are the
manager's tests, on a fake hub: `go test -tags assistant_shard,assistant_inbox -run TestUrgent ./internal/assistant/`.

What needs a real iPhone stays manual. On a phone paired with the hub, Settings › Notifications › Urgent Calls › Test
Call rings it as an incoming call within a few seconds. With urgent calls off, a matter the assistant would have called
about arrives as a P0 notification instead.

## Counting

Every call is a work event (`urgent_call`, `urgent_call_skipped`, `urgent_call_ended`). North star interruptions get the category `urgent_call`, by why it rang; a matter counts once however often it rang, and the pushes after a missed or declined call are not counted again. Calls that did not ring are excluded as `call_skipped` by reason, and their P0 notification counts as a `notify_user` when a device took it; a test call is a `probe` (`north-star.md`). A review meeting's call counts too, with why `review` (an interruption the owner booked); one that did not ring is `call_skipped` as `quiet` or `busy`. The briefing's line names urgent calls only on a day one rang.

## Privacy

- The VoIP push is sealed like every other push; the relay and Apple see only that one went.
- The incoming call shows the assistant's name (its handle; the system ignores the display name). The call's name follows "Show Details on Lock Screen" (Settings › Notifications), as notifications do: on, "Urgent: <title>", a few words the assistant writes for the lock screen (at most 30 characters); off (and before the app has read the setting), only "Persona Urgent Call". It goes only in the call's display name, never in Recents. The companion notification shows the title only when details are on. What happened and the card show only on the call page, after answering.
- No audio is recorded. The transcript lives with the conversation in the manager's database and goes when the conversation is deleted. Logs keep counts and states, never content.
- Without realtime voice, the owner's words are recognized on the phone; the speech extension, when the owner set one up, receives only what Persona says.
