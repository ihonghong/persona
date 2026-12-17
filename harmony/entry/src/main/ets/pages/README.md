# `pages/` and standalone HarmonyOS business pages

This directory currently contains the HarmonyOS **application entry and sheet hosts**:
`Index.ets` is the main entry and `IndexSheetHosts.ets` (along with the registered
`AgentCardPage`, `LiveFormCardPage` and `ShareSheetPage` hosts) participates in the shell
and slot contract. It therefore must **not** be registered as a blanket `page_root` in
`spec/ui-governance/page-exemptions.json`; the protected entry and slot hosts would be
carved out one by one, and the directory is not a clean independent-page boundary.

New independent business pages and secondary settings pages should either:

- live in a dedicated, shell-free subdirectory that can be declared as a `page_root` once it
  contains only verified standalone bodies, or
- be registered as exact `pages` transition records (the current first batch lives under
  `../components/`, for example `PhoneAgentSettingsPage.ets`, `LabsSettingsPage.ets`,
  `SshSettingsPage.ets`, `KnowledgeWorkspacePage.ets`, `TodoKanbanBoard.ets`,
  `MeetingTapesPage.ets` and `ProjectsPage.ets`).

An exempt page must stay a self-contained body: it may use `../core`, `../models`,
`../design` and `../platform` helpers, but must not import the conversation shell, composer,
sidebar or root entry (`Conversation.ets`, `Index.ets` and the registered hosts), define a
shared conversation symbol, or mount a global root. Entries into the chat or root shell go
through the unified slot contract in `spec/ui-governance/slots.json` and start hidden in
every scope.

See [Core UI governance](../../../../../../docs/architecture/core-ui-governance.md#directory-level-roots-page_roots)
for the full contract.
