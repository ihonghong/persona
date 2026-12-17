# Live-stack Edge demos: collaboration workspace and checkpoint rewind

These demos run the feature against the real Go stack instead of intercepting the browser's API calls. Each builds a
disposable copy of `server/` and copies its fixture there, so no running hub, node, database or `~/.persona` state is
used. The fixture starts:

- the real Hub routes (`server/internal/hub`), served with the compiled `web/dist`;
- a real `assistant.Service` connected on the Hub's bus, with the real role-pipeline routes, transitions, rework,
  hot-swap, plan authorization, automatic start, plan-to-pipeline creation and Labs settings;
- a real `node.Node` in a temporary `HOME` and a temporary Git repository, connected over the node RPC. Its
  `captureCheckpoint`, `checkpoint.list` and `checkpoint.restore` are the production implementations; the repository
  has real commits for the initial fix and the rework, and the restore writes a real `pre-restore-*` ref;
- a small node-boundary stand-in for the transcript, the Claude TUI conversation rewind and the agent start response,
  since no Claude TUI or real launcher runs in this environment. The Hub's atomic rewind route and every pipeline,
  catalog and plan-start route are real.

The fixture also answers a short list of unrelated application-shell routes that need the Hub's Postgres for state
the demo does not change (for example the manager roster, an empty topics board and optional extension catalogs). Those
answers are in Go, not in Playwright: the browser makes no mocked request and the scripts install no route
interception.

## v3: bilingual concurrent orchestration plane

```sh
cd web
npm run build
node e2e/live-stack/collaboration-workspace-live.mjs
```

The v3 script writes 132 PNGs: all 22 acts in Simplified Chinese (`zh-Hans/`, four variants at 1440×900 and
390×844, light and dark) and English parity (`en/`, desktop-light and mobile-dark). Together they capture the unified
Labs block with independent switches, the configured `@architect`/`@qa` catalog, the compact Main Chat plan summary and
customizable composer, the real plan start plus a pure read-only pipeline that starts with no confirmation card, a
Direction's concurrent topologies, the Main Chat global In-progress tray with an orange rework row, the single-line
Agent rail with progressive disclosure and the real checkpoint rewind, hot swap synchronized across both panes, the
one-line pending-review state, the full handoff drawer, the passed to-do list with no stale orange, the same projected
trail in the Tasks kernel's Kanban card, board row, flat phone list and slide-over detail, and both switches off with
zero pipeline, checkpoint or role-catalog requests in every task screen.

Evidence is `/tmp/persona-demo-screenshots/multi-role-checkpoint-demo-v2/live-run.json` (outside the repository); the
script asserts zero page errors, zero console errors, zero feature requests while off, real restores and real pipeline
starts. Set `WEB_LIVE_LANG=zh-Hans` and `WEB_LIVE_VARIANTS=1` to iterate one variant.

## v1: the original role and rewind demo

```sh
cd web
npm run build
node e2e/live-stack/role-pipeline-checkpoint-live.mjs
```

It writes the original screenshots and `live-run.json` under
`/tmp/persona-demo-screenshots/multi-role-checkpoint-demo/`, and asserts zero page errors and zero console errors.

The fast API-mocked regression suite remains `web/e2e/ui/role-pipeline-checkpoint.spec.ts`.

## Collaboration pipeline restart test

Use a built Web bundle, Go from the repository toolchain, Git, Playwright Chromium and Docker.
Run these commands from `web/`. Set `CHROMIUM_PATH` if using a system Chromium.
The Go overlay adds test-only fixtures without editing server source or contacting model providers.

```sh
npm ci
npm run build
WEB_LIVE_OUT=/tmp/workflow-results node e2e/live-stack/dynamic-workflow-live.mjs
```

This test creates a private Git checkout and disposable PostgreSQL 18 container bound to
loopback. Production Hub routes and the Manager service share one test process. The browser uses
Labs, the plan editor and the Tasks board. The proposal, paired owner, connector, terminal RPC
responses and model tool inputs are fixtures. The test performs the edit, Git commit and Go test
in the scratch checkout. Each forced process exit leaves PostgreSQL running. The test compares
the restored API response with the persisted pipeline and counts outgoing calls at the receiver.
It also interrupts a separate send before the connector acknowledges it. Inspect `result.json`
and the screenshots in the output directory. This does not test a signed-in provider, a live
terminal launcher or separate restarts of independently deployed services.
