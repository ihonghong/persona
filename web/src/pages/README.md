# `web/src/pages/` — standalone business pages

This is the canonical home for **new independent Web business pages and secondary
settings pages** (for example a billing screen, a report page or a category settings
page that owns its whole body).

A directory-level `page_root` for `web/src/pages/` is registered in the repository's
page-exemption manifest (`page-exemptions.json`, under the shared UI governance
specification directory). That trust is declared on `main`, so a developer adding a new
pure page file here does **not** need a separate manifest pull request: the page is
released from the per-file optional-control scan as soon as it lands. It still has to
satisfy the rules below. The full manifest location and contract are in the
[Core UI governance guide](../../../docs/architecture/core-ui-governance.md#directory-level-roots-page_roots).

## What a page here may be

- A self-contained screen whose controls are local to that page body.
- It may use the public shell contract (`core/ui-contracts`), ordinary `lib/`, `ui/`,
  design tokens and its own components.
- It must keep every import on that public side. The ESLint module rule
  ([`eslint.modules.config.mjs`](../../eslint.modules.config.mjs),
  `persona-modules/boundary`) locks these files out of shell implementations:
  `views/chat/*`, the sidebar/navigation/root shells, `core/*Slots`, `App.tsx`,
  `main.tsx` and the other hosts listed in the boundary config. There is **no
  shell-import baseline exemption** for a page body.
- It must not register global commands or overlays, mount another React root, or portal
  to `document.body`. Global mounts belong to the shell.

## What can never be a page here

Protected names are never auto-covered, even inside this directory: `app`, `main`,
`index`, and any path segment carrying `chat`, `conversation`, `message`, `timeline`,
`composer`, `sidebar`, `navigation`, `navigator`, `tabbar`, `router`, `shell`, `root`
or `spacepro`. A file with one of those names must be added to the root's `exclude` list
and stays fully governed. A body that defines a shared symbol such as `ConversationContent`,
`ChatView`, `MessageStream` or `RootView` also fails the shared-symbol check.

The conversation main interface, messages and the navigation/root shell remain permanently
managed. An entry point into those surfaces must join the unified slot contract
(`slots.json` in the same governance specification directory), render through the
registered host, and start hidden in every scope; it is not a page exemption.

## Moving an existing screen here

Moving an already-managed source from another directory into a trusted root in the same
change is rejected as rename smuggling. Land the root declaration first, then move or
audit the source in a separate change. A rename inside an already trusted root is allowed.
