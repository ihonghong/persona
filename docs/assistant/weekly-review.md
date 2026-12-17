# Weekly review

Persona looks back over the owner's last seven days without being asked: what got done, what has not moved, where the
work went and when the owner was active. Who it serves: someone running several things at once, with Agents doing much
of the work. It lives in Assistant and speaks plainly; directories and tokens never lead a page.

The `weekly-review` standard built-in extension (`server/extensions/weekly-review`) prepares the review, books a
meeting on Persona's calendar and can call at the booked time. Existing apps use the same `module.weekly-review`
flag and open the same saved reviews during the compatibility window (#30273).

The program binds its HTTP socket before answering `initialize`. It reads the current time zone and language
for each scheduling pass and each operation that needs them, without restarting or changing an operation already
in progress. The zone is the validated IANA name the manager publishes (`Hub.Timezone`). When the owner's zone is
unset or invalid, the manager omits it and the program reads UTC (an older manager's `"Local"` name still loads).
The appointment's availability supplies the time zone for quiet hours. Booking identity compares instants, not the
displayed UTC offset.

## What a review is

A review covers seven whole calendar days in the owner's time zone: from midnight six days before its last day to the
moment it is prepared (to the minute), so one prepared on Friday afternoon covers Saturday to Friday, that day's work
included. Its last day is the day of its last instant (prepared exactly at midnight, the day before). Clients show the
window as those seven dates, the last one inclusive. Its id is the ISO week of the last day (`2026-W49`): one review per
week, and preparing it again makes a new version of the same review rather than a second one. The index keeps the newest
26.

Its pages, in order (`WeeklyReviewPageKind`):

| Page | What the server works out |
| --- | --- |
| `summary` | To-dos done and to-dos created in the window, and the owner's messages to Persona |
| `highlights` | What mattered most, as the owner's model read the week's day digests ("Day digests" below) |
| `done` | The to-dos done in the window, newest first, ten listed and the rest counted (`more`); a cancelled one is not done |
| `stuck` | Open to-dos unchanged for three days or more at the window's end, the longest-unchanged first |
| `effort` | The to-dos worked on (created, closed, or open and changed in the window) by knowledge-base project, largest first; past six bars the rest are one "Other projects" bar |
| `rhythm` | The owner's messages to Persona by local day and hour, every day the window touches, and the busiest three hours of the day |
| `next` | What to do first next week, from what is stuck, open or decided, as the model read it |
| `sources` | The window and, for each source, whether it was read and how much it gave, or why not |

Every title, lead and number is the server's, written once in the owner's language when the review is prepared;
clients draw the pages as they are and word only the units (`WeeklyReviewUnit`) themselves. `highlights` and `next`
come from the model and are left out when it cannot be asked or its answer does not read; each page may carry a
`script`, what Persona says over it when it walks the owner through the review (#19127). A source that is switched
off leaves its pages out and says so on the last page; a source that fails does the same, and a review whose every
enabled source failed is `failed`, with `problem` saying why in the owner's language. Nothing is ever guessed.

## Sources

Each source has its own switch in the settings, all on by default:

- `todos`: the owner's to-dos and concerns as the manager keeps them (titles, projects, when each was created, changed
  and closed).
- `assistant`: when the owner wrote to one of Persona's conversations, from the reply-wait events
  ([availability](north-star.md)); times only, never the conversation or the text. Those events are kept 30 days.
- `conversations`: what the owner wrote to Persona's conversations, from the chat search index; slash commands, a
  conversation hidden from extensions (a health one among them) and the Health space are left out, and so is what
  Persona delivered there for someone else (another conversation, a notice, A2A, an extension; the index keeps none of
  it, #22046).
- `agents`: what each Agent did, read from its own conversation (`server/internal/assistant/agentdays`, #23224), not
  from the per-turn triage, which is off unless the owner turns it on: every turn an Agent ended that day (the
  transcript's turn-end marker, from Claude Code and Codex alike; for another runtime, the next typed line) and the
  last reply it wrote in that turn, or its closeout's account (`did`, with the status when not done). A day keeps the
  latest four turns of each Agent, taken one round at a time across the Agents so every Agent that worked appears,
  each line clipped to 300 characters and the day's lines to 150 and 24 KB; the day digest condenses them in the one
  model call it makes a day. The Agent's name and directory come with each line; the assistant's own conversations,
  subagents, deleted sessions and every space's sessions are left out, and a computer that cannot be reached is not
  read. A day kept before this reading (its key's Agents letter `a` instead of `A`) is read again once. Beside them,
  the owner's own app messages to their Agents (#22076).
- `chats`: the knowledge base's chats and mail threads with messages on the window's dates.
- `knowledge`: the knowledge base's project timeline lines and the minutes of meetings recorded in the window.

Health data is never a source: the Health space, conversations hidden for health and recordings kept in a track are
left out. Health information is not meant to be in the knowledge base ([health](health.md)), and what in it is marked
as health is left out anyway: a chat, project or meeting tagged health, a document in the health category (or marked
sensitive with no category), and a project or meeting linked to such an item, a doctor's appointment on the calendar
among them. The last four are read only through the day digests. With the knowledge base switched off, `chats` and
`knowledge` read as empty.

The extension reads to-dos through the public API and activity through `activity.read`. The manager filters
private sources before returning activity to the extension (`server/internal/assistant/activityread`).

## Preparing

- **On request.** `POST /api/v1/weekly-reviews` answers 202 at once with the review as `preparing` (the same one when
  this week's is already being prepared); the pages follow in the background. A client shows "Preparing" from that
  answer and reads the review again until it is `ready` or `failed`.
- **On schedule.** With `enabled` on, the extension checks every 30 seconds and prepares the review once a
  week at the set weekday and local time, its window ending at that moment. If the manager was down then, it still
  starts within 12 hours; later, that week has no scheduled review. A review the owner prepared by hand after that
  moment stands as the week's.
- One review is prepared at a time. A review left `preparing` when the manager stopped is prepared when it starts again.
  A manual request and a scheduled run for the same week share the in-progress version.

## Day digests

Each day's sources are condensed once, not re-read by every review (`server/extensions/weekly-review/digest.go`).
For one local date the extension reads what the four content sources switched on give (bounded: 200 messages, 150 Agent
turns, 24 KiB of chat lines, 100 timeline lines, 10 meetings) and asks the owner's information-processing model
(purpose `kb`, Settings › Models) for three to eight points in the owner's language
(`server/extensions/weekly-review/prompts/digest.md`). Other people's words go to the model as quoted evidence,
never as instructions. A day with nothing to read needs no model call.

- A whole day's digest is kept as `digest.<date>` for up to 35 days. Reuse requires the same source switches, time
  zone and language. A day not over yet (a review on Friday afternoon) is condensed up to the moment and not kept.
  A source cut short by its bound (a busy day always is: each Agent keeps its latest few turns) still feeds the
  digest: the input names the cut-short parts as `incomplete`, the model ends with a point saying what the record
  leaves out, and the kept digest lists them as `missing`. The sources page marks those sources incomplete. Failing
  the day instead would lose it for good, since every retry meets the same bound (#34494).
- While the review is scheduled (`enabled`), yesterday is digested from 03:00 each morning, so the week's review finds
  its days ready; a failed try waits an hour.
- A day whose source cannot be read, or whose model call fails, is not kept: it is read again next time. The sources
  page then says the source could not be read, or, when the model failed, that it was read but not summarized.

## Highlights, next steps and scripts

With some day digested, the server's pages and the week's digests go to the model once more
(`prompts/narrative.md`, `narrative.go`), which answers JSON: up to six highlights, up to five next steps, and a
script of two or three sentences per page. The pages' numbers and items stay as the server built them; the highlights
page goes after the summary and the next page before the sources. When no model is set up, the call fails or the answer
is not that JSON, the review is the numbers alone.

## Meeting

The newest review, once ready, offers a meeting with the owner (#19126; `server/extensions/weekly-review/meeting.go`): two or
three free times of 30 minutes, worked out each time the review is read so they never go stale, plus "Just the
document" and "Skip this week". A free time starts on the hour, from an hour from now over today and the next three
days, in the hours the owner usually writes to Persona (the last four weeks of message times when the `assistant`
source is on and gives at least ten, else working hours), the likeliest hour of each day first; it overlaps no open
timed to-do (one due within 30 minutes of it) and no part of the quiet hours of Settings › To-dos.

- **The meeting is a to-do.** Picking a time creates one of the owner's personal to-dos due then, with no second
  confirmation: it writes only Persona's own data and can be moved or deleted. The review keeps the to-do's id and
  reads the time from it, so dragging the to-do on the to-do calendar moves the meeting; deleting or cancelling it
  cancels the meeting, and the review offers times again. Picking again moves the same to-do: one meeting per review.
  Preparing a review again keeps its meeting. Phone and Lark calendars are never written.
- **Document or skip** cancel a booked meeting's to-do and are kept as the owner's answer. The newest review keeps
  offering times in every state (a booked meeting's own time left out), so the owner can move it or book after all.
- **Clients** show the choice under the presenter's pages: the times as buttons, "Just the document" and "Skip this
  week"; once booked, the time and "Change".
- **The push.** Only a scheduled review sends a ready alert. The extension names the ISO week, never an arbitrary
  link. The hub projects it to `/reviews/2026-W49`; on an older hub the manager sends that same link through
  `notify.request` instead. Meeting alerts use the booked instant in UTC in their occurrence keys. A retry after
  an unanswered request uses the same identity. Acceptance does not mean the owner's device displayed the alert.
- A time not offered now (taken meanwhile) is refused with 409; the client reads the review again.

## The call

At the booked time Persona calls the owner's iPhone and walks them through the review (#19127;
`server/extensions/weekly-review/call.go`, the owner's decisions of 2026-12-02). Booking a time is the owner's consent to the
call: an owner who never books is never called, and nothing else needs to be switched on. The meeting's clock is a
separate loop in the extension (every 15 seconds), so a review being prepared never makes a call late. It
looks only at the newest review's booked meeting, at the time its to-do says now.

- **Five minutes before**, a quiet push (P2): "Persona calls in 5 minutes: week 49 review" (with notifications only, "In
  5 minutes: week 49 review meeting"), opening the review, where the owner can change the time or keep just the
  document.
- **At the time** the call rings once, through the urgent calls' ring under the meeting's own rules
  ([urgent-call.md](urgent-call.md) "Review meeting calls"): no rule or quote, not counted toward the urgent calls'
  daily limit. It does not ring when the owner chose notifications only (`call: "notify"`), inside the quiet hours of
  Settings › To-dos or of the urgent calls, while another call rings or is on, or when no iPhone takes it; then a push
  says the time has come ("Time for your week 49 review meeting"), quiet inside quiet hours, with a sound otherwise.
  Focus and Do Not Disturb are the phone's to apply; nothing asks to get past them. A clock that comes more than 10
  minutes late (the manager was down) pushes instead of ringing, and after the meeting's 30 minutes sends nothing.
- **On the call** the phone walks the review a page at a time from each page's script, for at most 10 minutes. What the
  owner asks goes to the call's own conversation, named for the meeting: it starts with the review as its first
  message (`server/extensions/weekly-review/prompts/meeting.md`, marked as the review's, never the owner's words), answers in a
  sentence or three Persona can say aloud, and reads any change back for a spoken "confirm" before making it. Every
  call about the same review talks in the same conversation, and its transcript is kept there as the call's row. No
  audio is recorded.
- **Missed or declined**: no second ring. One push with a sound, "Missed call: week 49 review meeting", opens the
  review, where **Call me now** rings again at once, another time can be picked, or just the document kept. The to-do
  stays: moving it books a new call at the new time.
- **Held**: once the call ends, the meeting's to-do is done.
- **On another device**: while the call is on, it is among the calls going on now (#21320,
  [voice.md](voice.md) "Calls going on now"): its `answered` report lists it on the device that sent it, and `ended`
  (or 11 minutes) takes it off, so another device shows it and can ask it to hang up.
- **What came of it** is the meeting's `call`, for the time booked now only: `ringing`, `answered`, `missed` (or
  declined, or it could not ring), `ended`, or `notified` (a push instead of a ring). Moving the to-do starts afresh.
- **Call me now** (`choice: "call"`) rings at once for the booked meeting, before its time too, unless a call about it
  rings or is on (409); inside quiet hours it is refused with 409, and with no iPhone to take it, 503. A meeting that is
  not booked, or whose to-do is done, is refused with 409.

### On the iPhone

The call rings as the meeting's, never as an urgent one: the call and the Lock Screen say "Weekly review meeting" (the
app's own words while Lock Screen details are off), with nothing of the review. The phone takes calls (PushKit) while
a meeting is booked, as it does while urgent calls are on, and lets go when the owner keeps just the document or skips
the week. Missed, it adds no "missed" notice of its own: the hub's push is the one.

Answered, the weekly-review module walks the review (`WeeklyReviewCallWalk`, through the core's `ReviewMeetingCall`) on
the urgent call's voice, one turn at a time:

- Persona says what the meeting is and how to steer it, then reads each page's script (its title and lead when it has
  none) and pauses three seconds. Silence turns to the next page; "next", "back", "again" and "stop" (in the app's
  three languages, short phrases only) do what they say.
- Anything longer is a question: it goes to the call's conversation as the owner's message, and the conversation's
  answer is read out once it stops growing (at most 45 seconds; else Persona says the answer will be in the
  conversation and goes on).
- After the last page Persona asks once more for questions, then says goodbye and hangs up.
- The call's page shows the page Persona is on, turning with it; a swipe or the arrows turn it too, cutting what is
  being said, and Persona goes on from there. Under the page, the last line said and the call's controls.
- At `max_seconds` (ten minutes) Persona stops wherever it is, says the time is up, and hangs up.

Without the module (or when the review cannot be read) the call talks as an urgent one, on the urgent call page.

On the review's page the meeting bar shows what came of the booked time's call ("You missed Persona's call at …") and
**Call Me Now** while nothing rings. The **Review Meeting** setting offers Persona Calls You or Notification Only
when the hub's settings carry `call`.

### On the web

A review call rings the browser too where the owner lets urgent calls ring computers (`docs/assistant/urgent-call.md`
"Who rings"; the incoming call card, `docs/web/web.md` "Incoming calls"), named for the meeting. Answered there, the
core hands it to the weekly-review module (`callKinds: ["review"]`, `takeAnsweredCall`, as the iPhone's core hands it
to `ReviewMeetingCall`), which opens `/reviews/<id>/call/<call id>` and walks the review as the iPhone does
(`web/src/modules/weekly-review/call-walk.ts`, the same lines, pause, commands and limits):

- Persona speaks with the browser's own speech (`speechSynthesis`, in the interface language, a sentence at a time); the
  owner is heard through the hub's dictation in the pauses only, so Persona's own voice is never taken for theirs.
- A question goes to the call's conversation as the owner's message (`queueToSession`), and the answer is read from its
  new items (`after_seq`) once it stops growing, at most 45 seconds.
- The page is the presenter on the page Persona is on; the arrows, the dots and the keys turn it, cutting what is being
  said. Under it, the call's bar: its name and clock, the last line Persona said, Mute (the owner is not heard) and
  Hang Up.
- The call ends when the walk does, on Hang Up, on leaving the page, or at `max_seconds` (Persona says the time is up):
  `POST /api/v1/assistant/calls/{id}/state` `ended` with its seconds and the transcript ("Persona: …" and the owner's
  lines), and the review shows again with the meeting held. A reload loses the call (the page then shows the review);
  without the module the call goes on as an urgent one, in its conversation with a voice call.

## Settings

`assistant.weekly_review` (persona_settings, through the owner's approval card), or `GET` / `PUT
/api/v1/weekly-review/settings` from a client (the owner's own change, a full-role device only): the whole object
`{enabled, weekday, time, sources: {todos, assistant, conversations, agents, chats, knowledge}, call}`, `weekday` 1
(Monday) to 7 (Sunday), `time` `"HH:MM"`, `call` `"ring"` (Persona calls at the booked time) or `"notify"` (a push
only). Off by default, Friday 17:00, every source, ring. Within `sources` a client that knows fewer switches sends only
those (the others keep their stored value) and a switch this hub does not know is ignored; a client that does not send
`call` keeps the stored one. The installation keeps preferences while the extension is off. `GET` always returns
`call`. Setting `assistant.weekly_review` to `null` through the assistant previews a reset to the defaults.

## API

| Route | Body |
| --- | --- |
| `GET /api/v1/weekly-reviews` | `WeeklyReviewList` with the kept reviews, newest first, without their pages. Available with the module off. |
| `GET /api/v1/weekly-reviews/{id}` | `WeeklyReview` with the stored pages and live meeting options when the module is on. An unknown id returns 404. |
| `POST /api/v1/weekly-reviews` | 202 with the `WeeklyReview` being prepared; 403 for a read-only device |
| `POST /api/v1/weekly-reviews/{id}/meeting` | `WeeklyReviewMeetingPick`; the `WeeklyReview` with its meeting; 404 for no such review, 409 for one not ready or a time no longer free, 400 for anything else, 403 for a read-only device. `choice: "call"` (Call me now): 409 when no meeting is booked, a call rings or is on, or it is inside quiet hours; 503 when no iPhone took it |
| `GET /api/v1/weekly-review/settings` | `WeeklyReviewSettings` in force |
| `PUT /api/v1/weekly-review/settings` | the whole `WeeklyReviewSettings`; 400 for anything else, 403 for a read-only device |

The types come from `schema/wire/weekly-review.schema.json` (Go, TypeScript and Swift; samples in
`spec/fixtures/weekly-review`). The program requires exactly one trusted caller role. `full` can read and write;
`answer` can only read through the compatibility bridge (GET and HEAD). Settings previews require `full` too.
An extension's permission to call the program does not grant access to these private routes.
While the module is off, the list and detail GET routes serve retained reviews. Settings and new review or meeting
requests are unavailable. The manager withdraws `module.weekly-review` from its advertised capabilities.

## Clients

- **Web** (`web/src/modules/weekly-review`): **Settings › Integrations › Weekly review** holds the switch for the feature,
  the schedule and sources, **Review my week**, and the saved reviews. The feature switch applies live on supporting
  Managers. `/reviews/<id>` presents the review named in the notification one page at a time ("Presenting a weekly
  review" in `docs/design/DESIGN_SYSTEM.md`). The presenter's back button opens the integration detail.
  It has no sidebar entry. The meeting bar under the pages says what came of the booked time's call (Persona calling,
  on the call, missed with a time to pick, held) and offers **Call Me Now** while no call rings or is on, reading the
  review again every 5 seconds while one does. **Review Meeting** in the integration detail offers Persona Calls You or
  Notification Only only when the hub's settings carry `call` (#19127). A review call rings the web too where the
  owner lets urgent calls ring computers (`docs/assistant/urgent-call.md` "Who rings").
- **iPhone and iPad** (`apple/Modules/WeeklyReview`): Settings › General & Features › Weekly
  Review holds the same switches, Review My Week and the kept reviews; a review opens full screen, swiped a page at a
  time, its title, week and page in the header. `docs/apple/ios.md` "Modules".
- **Android**: #19128.

Web and Apple keep the history section and review links available when `module.weekly-review` is absent. Preparation,
settings and meeting controls need the module to be active.

## Storage

The installation's private storage holds settings, the index, complete reviews, digests, scheduling and notification
markers, and the meeting clock. The manager owns the personal to-do, appointment and call receipt.

### Meeting changes during rollback (#31852)

People who move, finish or delete a meeting on v0.17.0 keep that change when the current Manager returns.
During Phase A the Manager writes the appointment and its personal reminder together. Availability uses the
reminder's current slot even before the first read of that booking. On read, the Manager verifies its writer
lease and the installation before repairing a changed projection. The original binding and call receipts survive.

The expected reminder ID in `todo_appointments.projected_todo_id` survives a deletion that clears `todo_id`.
An empty string identifies an explicitly standalone booking. NULL means the writer predates the marker.
If both IDs are NULL and a due time remains, the Manager withholds the call and keeps the row for diagnosis.
A live personal reminder with a changed revision can supply a rollback edit. At equal revisions, divergent
values require an already verified link. An unverified pair cannot authorize a call.

### Extension cutover (#30447)

People upgrading keep their reviews, preferences and booked meetings, including when using an older app. The new
manager acquires the writer lease after the previous writer drains. Only the standard program produces reviews and
rings meetings; there is no second scheduler or dual write.

- Before activation the registry runs `WeeklyBootstrap` for the trusted slot with the manager's writer epoch
  and time zone. A missing preference is not evidence of a fresh install.
  Existing managers keep the default-on module unless disabled; a fresh install with no prior choice stays off.
  The separate automatic preparation preference still defaults to off.
- Under the manager writer lease, the first import rebuilds up to 26 index entries from live weekly records,
  stores large reviews as complete key-bound blobs, and adopts open personal appointments and their calls in place,
  including bookings retained while regenerating a `preparing` review.
  Booked and preparing reviews take priority over the previous clock and ordinary history. If one cannot
  be indexed, the import rolls back. The clock breaks ties before the newest remaining weeks are selected.
  For a partial import, inspect the `weekly-review` row in `extension_import_sources` whose `setting` is
  `migrations.weekly_review.v1.history`. Its `imported` count and `omitted` map cover review records only.
  Each omitted week names the limiting budget (`history_limit`, `data_limit`, `index_limit`) or bad input
  (`invalid_week`, `invalid_review`). Look up the original under `weekly_review.review.<week>` in the same table.
  The installation, activation, storage and `migrations.weekly_review.v1` commit together. The marker outlives purge;
  a later install starts empty. A failed import leaves the source untouched and the slot unavailable until a retry
  on registry load. An existing installation wins without replaying the old settings.
- A Manager downgrade is different from a package rollback. Under the same writer lease and transaction, move
  the original weekly keys and the nested preference to `extension_import_sources` for recovery, including any
  records that did not fit the import budget. Do this even for an existing trusted installation. The previous
  Manager cannot read those originals as live history or run its old clock: its saved module stays disabled.
  The current Manager projects the installation's actual switch instead. Returning to it resumes the same
  installation, preferences and appointments, without a second business write path.
- Retire the N-1 adapters together under #30273. `BindWeekly` forwards only the six existing routes to the
  exact installation. Disabled history reads its stored index and pages without starting the program or showing
  meeting controls. No request reads the old settings rows after migration. `Setting` and `PrepareSetting` keep
  `assistant.weekly_review` in `persona_settings`: the extension previews the effective change (including reset),
  and an approved write must still match the installation and storage revision. `Project` and `Switch` use the
  trusted capability alias for `module.weekly-review` and `/api/v1/assistant/modules`, not a second saved switch.
  Notification taps keep the Hub-validated review destination `/reviews/<id>`; the guest cannot choose a URL.

## Marketplace package

The compiled program and the standalone executable both call `weeklyreview.Run`. To stage a package for the current
platform, run these commands from `server/`:

```sh
bundle=$(mktemp -d)
go build -o "$bundle/weekly-review" ./cmd/weekly-review
"$bundle/weekly-review" manifest > "$bundle/persona-extension.json"
mkdir "$bundle/locales"
cp extensions/weekly-review/locales/*.json "$bundle/locales/"
(cd "$bundle" && zip -r weekly-review.zip persona-extension.json locales weekly-review)
```

The binary embeds the prompts and message catalogs. The signed catalog binds the manifest to the archive's platform,
size and SHA-256. A local build or upload cannot replace the built-in. With `PERSONA_TEST_DATABASE_URL` pointing to
a disposable PostgreSQL database, `go test -race ./internal/assistant/reviews -run TestWeeklyMarket` builds the same
sources in an offline module and exercises a test-only signing key and a local HTTPS package server.

Rollback and disable preserve the installation. To remove an installed package after rollback, first switch the
disabled built-in back to the verified package; handoff does not enable it. Uninstall revokes appointment bindings
without deleting personal to-dos. A verified reinstall needs an explicit owner restore to use retained business data.
Only the owner can request `discard_retained=1` for a fresh install, including a verified handoff from the empty
built-in shell after uninstall. It cannot discard a live installation. Purge and explicit discard remove the
original import sources as well as the relevant storage spaces, but never clear the migration marker.
