# Lessons: model display names and raw IDs

## Friendly names must never flow back into requests (#2201)

- The input bar and model picker share a display helper. Do not maintain a guessed catalog of models; the shared formatter (#26534, below) formats ids by rule, keeping versions and variants.
- If a list item's `name` differs from its `id` (case-insensitive), treat it as an explicit alias and preserve it verbatim. An empty name falls back to the ID; non-GPT names keep their existing display behavior.
- Preserve known aliases after the list closes, too. This is temporary UI state scoped to a machine / launcher; it does not change model selection or persisted configuration.
- To decide whether a detail row needs to show the ID as well, keep comparing the raw `name` and `id`, not the friendly name. Otherwise, merely stripping a prefix creates an unnecessary second line for every GPT item.
- Search may match both the friendly name and the raw ID; selection callbacks, requests, and serialization still use the raw ID. Isolated browser verification must check menu text, the label after closing the menu, and intercepted request parameters, not just the helper's output.
- After changing a shared helper, also run the new-session tests that depend on it (#2302). Changes to `AgentModel.label` affect the fallback in `defaultModelDetail`, even if the new-session page itself is unchanged. When updating display expectations, retain request assertions for the raw model ID and effort.

If Android's existing input bar has no model list / current-model data, do not add a new query and selection flow just for a display change. Reuse the session model already passed in, and preserve the existing fallback when it is missing.

## Gateway reply names are not launch selections (#10125)

A gateway can echo a different model ID from the one the launcher accepted. Keep the launch ID in node state and use it for assistant carry-over; leave the echoed name available for display. Distinguish an explicitly empty launch model (launcher default) from missing metadata on an older node. Configuration and conversation picks still take precedence.

Do not fold `Session.Model` back to a bare declared launcher ID in node decoration: the echoed name is still data. Keep `/` suffix and `[1m]` matching strictly in carry-over validation (`resolveLauncherModel`, `SameLauncherModel`), context-window detection, and picker active-row matching (`isCurrentModel`, `currentModelRow`), while clearing only angle-bracketed stand-ins (`<synthetic>`).

## The echo is detail, not the label (#26534)

#10125 / #11594 kept a gateway's echoed route (`model_api/<deployment>-<date>`) on the composer's pill so the channel
stayed visible. A UX review showed the cost: after the first reply the pill no longer matched the model the picker
ticked, and share pages printed internal deployment names to visitors. The owner's call: friendly names first, the real
name one step away, never silent about a swap.

- One formatter for a name (`server/internal/modelname`, `web/src/lib/model-display.ts`, `spec/fixtures/model-names`).
  It strips the route, the window marker and the snapshot date for display only; requests still carry the raw id.
  Adding a client means checking the same fixture, not writing a new formatter.
- The pill shows what was asked for (`model_pick`, `requested_model`); the echo goes to the reply's model label and its
  detail, verbatim, with a copy button. Compare a reply's echo with the pick through `Same`, never by string equality:
  a gateway's longer spelling or a dated snapshot is the same model.
- "Which pick applied to this reply" is only known after a switch notice or from `requested_model` for the replies
  since the model last changed. `model_pick` is the next message's pick: comparing old replies with it flags every
  reply wrong the moment the owner picks another model.
- Historical windows use their own switch notices. A pending model switch must not let the live requested model
  label older replies, even when the archived and current replies name the same answering model.
- Antigravity Orchestrator can change the answering model without changing the selected model. Keep a recorded
  Orchestrator selection across those responses. A live session snapshot alone only describes the newest reply.
- Hiding a transcript row changes more than the screen: an older Claude Code's user-line `/model` is in its `/rewind`
  list (`transcript/rewindlist.go`), so only the newer system-line form becomes a notice. A notice placed in a turn
  stretches that turn's "Worked for" time; a switch closes the exchange before it instead.
- Public pages read names only: a share stores the picked model's name and drops a routed name at serve time.

Session metadata has two encoders: adding a field to `proto.Session` also requires its line and layout hash in `session_wire.go`. Run the wire/reflection equality and allocation tests together; falling back to reflection preserves data but can break otherwise unrelated session-list allocation budgets.

## A confirmation is not an id, and a pill shows the pick (#26534)

- An older Claude Code's `/model` is a user line, which the transcript parser kept as a message without remembering its
  argument, so the switch notice named the model by Claude Code's confirmation text: "`seed Lite`", Markdown included.
  Compared as text with the reply's `seed-lite`, every reply after it was flagged "Answered by Seed Lite (you picked
  `seed Lite`)". Record the id the command passed wherever the command is, clean what is left
  (`transcript.confirmedModel`), and compare in the formatter by what both name (`Same`, `sameModelId`), never by
  string: stored conversations keep the old spelling, and only a tolerant comparison fixes them.
- An Agent's pill read `Session.model` first, the transcript's model, which a gateway reports under its deployment's
  name; Persona chats already read the pick. `requested_model` comes first now, and the node reports a pick made in the
  app as one (`pickedModel`), or the pill would fall back to the start's model after a live switch.
- On the Codex terminal route, a successful `/model` changed the running model while the picker kept the launch
  choice (#30397). Record the pick when Codex confirms it. After a node restart, recover a change from
  `thread_settings_applied` in the current launch. A turn alone or a change of effort does not establish a new pick.
- On Claude's terminal route, a `/model <id>` typed into the terminal changed neither `requested_model` nor the stored
  start model, and a live switch from the app was only noted in memory. The pill kept the launch model and the next
  resume started on it again (#34074). Take the latest main-thread `/model <id>` that Claude Code confirmed ("Set model
  to …") as the session's pick and store it as a stopped-session pick is stored, but only when it is newer than the
  running claude process: a switch from an earlier run must not undo an app pick made after that run stopped. A bare
  `/model` (a menu pick) names no id and is not taken.
- Claude Code describes a tier alias by its tier ("Custom Opus model"), whatever model the launcher sets it to. Folding
  aliases into the model's row carried that text onto a model that is not Opus. Describe an alias by what it runs
  before folding (`tierDescriptions`).

## Display text is not a wire model (#4663)

- A launcher that names no model sends an empty `model`, not a localized placeholder. Normalize the legacy placeholder at the pure display/fallback boundary too: older nodes still send it, and an empty-catalog fallback must not turn it into a concrete row or a model pick.
- Removing the placeholder must not change launcher inference. An absent model is unknown, never evidence for choosing between several launchers on one endpoint; keep the no-guess test beside the wire tests.

## A launcher label must survive the narrow composer (#10248)

Two launchers can run the same model. Reuse the panel's launcher name in an Agent's pill and keep it alongside the shortened model at phone width; an engine mark alone cannot distinguish accounts. Keep the full current and queued setups accessible, and preserve the model-only fallback when the session has no explicit launcher. A label correction must not change the launcher or model sent to the hub.

## Discovery must not turn recommendations into an allowlist

A channel with no models and no explicit policy is implicitly passthrough. Capture its effective policy before
merging discovery: inferring policy after adding recommendations changes it to fixed and silently blocks custom IDs.
Keep the existing single channel model list, persist the effective mode, and test an unlisted custom ID after refresh.
Manual fields also need persistent ownership: equality with the first upstream snapshot does not make a manually
configured value discovered. Store ownership separately from the previous snapshot so the next refresh cannot rename
that value. A display placeholder such as `default` follows the selected launcher/runtime default, never a model route.

A standalone route-fields test does not prove that a replacement picker exposes custom IDs. Exercise the actual
Persona, Space and New Agent start paths, including fresh drafts. Carry `runtime` and `channel` through both the HTTP
request and typed bus start DTO, then preserve their canonical spec for subsequent turns; an unknown JSON field can
otherwise disappear without an error. Codex also has two start boundaries: terminal arguments and a shared daemon's
`thread/start` parameters. A placeholder guard at only one leaves the other able to send an invalid model.

## Every surface that offers a model must agree with the one that admits it (#30337)

A managed provider's checked list is not every model it runs: its default and its tier slots may sit outside it. The
web editor shows the default as checked and the New Agent picker offers the slots (`offeredGatewayModels`), but the
execution declarations read the checked list alone, so a task that named the provider's own default was refused as
"not available here" while a start that named nothing ran it. When a list feeds a picker and another list feeds the
check that admits a start, derive both from one rule, and test the start path (`ResolveLaunch` with a task draft)
with a model that only the picker's rule adds.

## Third-party price lists say less than they seem to (#25200)

OpenRouter's model list (`GET /api/v1/models`) is not a list of makers' prices. Checked against the makers' price pages
on 2026-12-07:

- For an open-weight model (`is_open_weight: true`) the top-level `pricing` is the cheapest of its hosts, often a
  quantized one: `z-ai/glm-5.3` listed 0.0697 / 1.4 per million where Z.AI charges 1.4 / 4.4, `moonshotai/kimi-k3`
  0.192 / 15.9 where Moonshot charges 3 / 15. The maker's own price is only on that model's endpoints list
  (`/api/v1/models/<slug>/endpoints`, the endpoint tagged with the maker's name). The reference prices skip open-weight
  entries rather than read 150 endpoint lists a day.
- A field can mean something else per vendor. Google's `input_cache_write` (0.0833 for Gemini 4 Neon, input 3) is the
  cache's storage price for five minutes (1.00 per million per hour ÷ 12); Google charges a cache write as input, so
  reading it as a write price underestimates a Gemini turn's writes about 36 times. OpenAI's is its 30-minute write
  (12-hour writes are not listed).
- The top-level prices are the default tier; `overrides` hold the long-prompt tiers (GPT-6.x above 272K tokens, Haiku
  5.5 above 100K). A turn total cannot tell which tier each request hit, so a default-tier estimate runs low for long
  prompts.
- Closed models matched the makers' pages exactly (all 15 Claude models, Gemini 4, GPT-6.x and Codex), except
  `gemini-3.8-flash`, listed 10% above Google's promotional price.

Before trusting a field from a price list, compare a few entries with the makers' own pages, per vendor.
