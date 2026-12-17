// The feature-module boundary (web/eslint.modules.config.mjs, #13434, docs/web/web.md "Modules") over the cases a review
// found: a module importing the list by any spelling ("../../modules", "../../modules/", "../", "../index"), and core
// reaching a module through a template literal. Each case is linted as if it were the file named.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { describe, expect, it } from "vitest";
// The flat ESLint config is plain JS and ships no declarations; the runtime exports are tested directly.
// @ts-expect-error -- eslint.modules.config.mjs has no type declarations
import { createBoundaryRule, isPageBodyPath, isProtectedPagePath, pagePolicyFromDocument } from "../../eslint.modules.config.mjs";

// web/, where the config lives (kept here, under src, so every path this file names stays inside web/:
// scripts/ci/paths.py reads quoted relative paths in a test as what it reads)
const cwd = fileURLToPath(new URL("../../", import.meta.url));
const eslint = new ESLint({ cwd, overrideConfigFile: "eslint.modules.config.mjs" });

async function problems(file: string, code: string): Promise<number> {
  const [result] = await eslint.lintText(code, { filePath: `${cwd}${file}` });
  return result!.messages.filter((m) => m.severity === 2).length;
}

describe("the module boundary", () => {
  it("keeps a module from importing the module list, however it is spelled", async () => {
    for (const spec of ["../../modules", "../../modules/", "../../modules/index", "../", "..", "../index", "../index.ts", "../standalone", "../../modules/standalone"]) {
      expect(await problems("src/modules/health/Example.ts", `import x from "${spec}";\nexport { x };`), spec).toBeGreaterThan(0);
      expect(await problems("src/modules/health/Example.ts", `export const f = () => import("${spec}");`), `import(${spec})`).toBeGreaterThan(0);
    }
  });

  it("keeps a module from another module it does not need, and lets it import its own files and core", async () => {
    expect(await problems("src/modules/health/Example.ts", 'import "../garden/module";')).toBeGreaterThan(0);
    expect(await problems("src/modules/health/Example.ts", 'import "../../modules/garden/x";')).toBeGreaterThan(0);
    expect(await problems("src/modules/health/Example.ts", "export const f = (x: string) => import(`../${x}`);")).toBeGreaterThan(0);
    expect(await problems("src/modules/health/Example.ts", 'import "./reports";\nimport "../../lib/router";\nimport "../../core/module-host";')).toBe(0);
  });

  it("keeps the file viewer and other modules from importing the Office preview", async () => {
    // linted one level under src, so the specifier stays inside web/ read from this file too (see the note at the top)
    expect(await problems("src/views/FileView.tsx", 'import "../modules/office/OfficeView";')).toBeGreaterThan(0);
    expect(await problems("src/modules/health/Example.ts", 'export const f = () => import("../office/OfficeView");')).toBeGreaterThan(0);
    expect(await problems("src/modules/office/Example.ts", 'import "../health/module";')).toBeGreaterThan(0);
  });

  it("keeps live mail behind the mailbox contribution", async () => {
    expect(await problems("src/views/Inbox.tsx", 'import "../modules/mail/FullMailBody";')).toBeGreaterThan(0);
    expect(await problems("src/core/Example.ts", 'type Draft = import("../modules/mail/mail").ComposeDraft;')).toBeGreaterThan(0);
    expect(await problems("src/modules/mail/Example.ts", 'import "../office/module";')).toBeGreaterThan(0);
    expect(await problems("src/modules/mail/Example.ts", 'import "./mail";')).toBe(0);
  });

  it("keeps core out of every module and the list, template literals included", async () => {
    for (const code of [
      "export const f = (x: string) => import(`../modules/health/${x}`);",
      "export const f = (x: string) => import(`../modules/${x}`);",
      "export const f = (x: string) => import(`../mod${x}`);",
      "export const f = (x: string) => import(`../${x}`);",
      'import "../modules";',
      'import "../modules/standalone";',
      'import "../modules/health/module";',
      'export { health } from "../modules/health/module";',
    ]) expect(await problems("src/core/Example.ts", code), code).toBeGreaterThan(0);
    expect(await problems("src/core/Example.ts", "export const f = (x: string) => import(`../lib/${x}`);")).toBe(0);
  });

  it("lets the rest of the app import the list, never a module's files", async () => {
    expect(await problems("src/App.tsx", 'import "./modules";')).toBe(0);
    expect(await problems("src/views/Example.ts", 'import "../modules/index";')).toBe(0);
    // and its part with the modules' pages of their own, which main.tsx imports before App
    expect(await problems("src/main.tsx", 'export const f = () => import("./modules/standalone");')).toBe(0);
    expect(await problems("src/views/Example.ts", 'import "../modules/health/Health";')).toBeGreaterThan(0);
    expect(await problems("src/views/Example.ts", "export const f = (x: string) => import(`../modules/health/${x}`);")).toBeGreaterThan(0);
    // tests may reach a module's files to test them
    expect(await problems("src/views/Example.test.ts", 'import "../modules/health/reports";')).toBe(0);
  });
});

describe("the Web shell boundary", () => {
  const baseline: string[] = JSON.parse(readFileSync(new URL("../../shell-imports.baseline.json", import.meta.url), "utf8"));

  it("keeps module declarations and live controls separate from registration, placement and mounts", async () => {
    const file = "src/modules/voice/Example.tsx";
    for (const code of [
      'import type { ModuleDescriptor, ShellLivePlace } from "../../core/module-host";',
      'import { moduleOn, useModuleStates } from "../../core/module-host";',
      'import { useChatStageHost } from "../../core/ui-contracts";',
      'createPortal(<VoiceStage className="wide" />, host);',
      'createRoot(pip.document.body);',
    ]) expect(await problems(file, code), code).toBe(0);
    for (const code of [
      'import { registerModule as inject } from "../../core/module-host";',
      'import { chatSlotFillers as read } from "../../core/module-host";',
      'export * from "../../core/module-host";',
      'import * as shell from "../../core/module-host";',
      'import("/src/core/module-host");',
      'import "../../core/module-contributions";',
      'export * from "../../core/module-page-slots";',
      'import "../../core/SettingsRows";',
      'import "../../core/ModuleCard";',
      'import * as global from "../../lib/palette";',
      'registerShellEntry(component);',
      'createRoot(document.body);',
      'createPortal(<VoiceStage />, document.body);',
    ]) expect(await problems(file, code), code).toBeGreaterThan(0);
  });

  it("lets modules and standalone pages use the public contract", async () => {
    for (const file of ["src/modules/health/Example.tsx", "src/views/settings/Example.tsx", "src/pages/mail/Example.tsx"]) {
      expect(await problems(file, 'import { shellProjection, type ShellHost } from "../../core/ui-contracts";')).toBe(0);
      expect(await problems(file, 'export type { ShellHost } from "../../core/ui-contracts/index";')).toBe(0);
    }
    expect(await problems("src/core/ui-contracts/index.ts", 'import "../../lib/ui-placements-effective";')).toBe(0);
    expect(await problems("src/views/chat/ChatView.tsx", 'import "../../core/ChatSlots";')).toBe(0);
  });

  it("keeps contracts independent of the panel, modules and shell implementations", async () => {
    for (const code of [
      'import type { Props } from "../../views/chat/ChatView";',
      'export * from "../../modules";',
      'export * from "../ShellSlots";',
      'type View = import("/src/views/Sidebar").View;',
      'const load = () => import(`../../views/${view}`);',
    ]) expect(await problems("src/core/ui-contracts/index.ts", code), code).toBeGreaterThan(0);
  });

  it("rejects direct access to shell internals through imports, re-exports and lazy loads", async () => {
    for (const file of ["src/modules/health/Example.tsx", "src/views/inbox/Example.tsx", "src/pages/mail/Example.tsx"]) {
      for (const code of [
        'import "../../core/ShellSlots";',
        'export * from "../../core/ui-contracts/private";',
        'import type { Host } from "../../core/./ChatSlots.tsx";',
        'type View = import("../../views/chat/ChatView").View;',
        'export { Composer } from "../../views/chat/Composer";',
        'import "../../views/chat/composer-layout/host";',
        'import "../../views/chat/ComposerPinnedTool";',
        'import "../../views/chat/CollapsibleComposer";',
        'import("../../views/chat/RefinedAgentStatusLine");',
        'import "../../views/chat/RunningStatusBar";',
        'export * from "../../views/chat/StoppedAgentLine";',
        'import "../../views/chat/QueueStrip";',
        'import("../../views/chat/QueuePanel");',
        'import("/src/views/SidebarRows.tsx?raw");',
        'import "../../views/chat/MessageStream";',
        'import "../../views/chat/message-action-model";',
        'import "../../views/chat/message-display-mode";',
        'export * from "../../views/chat/SelectionMenu";',
        'import "../../views/chat/Picking";',
        'import("../../views/chat/share-image");',
        'import("../../views/chat/ExportImage");',
        'import("../../views/chat/ExportDialog");',
        'import { ConversationFrame } from "../../views/chat/ConversationFrame";',
        'import { renderConversationRowDecorations } from "../../views/ConversationRowDecorations";',
        'import(`../../views/chat/${name}`);',
        'import("../../App");',
        'import("../../core/" + name);',
        'const slot = require("../../core/ChatSlots");',
        'import slot = require("../../core/ChatSlots");',
      ]) expect(await problems(file, code), file + " " + code).toBeGreaterThan(0);
    }
  });

  it("reserves global mounts and registration for the shell, including from standalone pages", async () => {
    for (const file of ["src/pages/mail/Body.tsx", "src/views/inbox/Report.tsx", "src/views/settings/Example.tsx"]) {
      for (const code of [
        'import type { RootOverlay } from "../../views/shell/root-overlays";',
        'export * from "/src/views/shell/./root-overlays.ts";',
        'import("../../views/shell/root-overlays");',
        'import "../../views/assistant/AssistantTrayContents";',
        'import "../../views/assistant/IncomingCallHost";',
        'import { registerContextCommands as add } from "../../lib/palette";',
        'import { useSidePanelHost } from "../../lib/panel";',
      ]) expect(await problems(file, code), code).toBe(1);
      expect(await problems(file, 'import { openPanel } from "../../lib/panel"; import { openPalette } from "../../lib/palette";')).toBe(0);
    }
    for (const code of [
      'import { UsagePopover } from "../../views/UsagePopover";',
      'import * as palette from "../../lib/palette"; palette.registerContextCommands(commands);',
      'createPortal(<Widget />, document.body);',
      'createRoot(container).render(<Widget />);',
    ]) expect(await problems("src/pages/mail/Body.tsx", code), code).toBe(1);
    expect(await problems("src/views/UsageBars.tsx", 'import type { RootOverlayProps } from "./shell/root-overlays";')).toBe(0);
  });

  it("keeps stream assembly, actions and placement decisions out of message content", async () => {
    for (const file of ["ui/MessageBody.tsx", "ui/Markdown.tsx", "ui/MarkdownOnDemand.tsx", "ui/markdown-text.tsx",
      "ui/stream/Chunk.tsx", "ui/PathTextOnDemand.tsx", "lib/assistant-card-text.ts", "views/chat/message-body/Detail.tsx"]) {
      for (const target of [
        "views/chat/MessageStream", "views/chat/SegmentView", "views/chat/MessageActions", "views/chat/ReplyBar",
        "views/chat/Interactions", "views/chat/WorkGroup", "views/chat/message-process-blocks-placements", "views/chat/message-display-mode",
        "views/chat/chat-actions", "lib/ui-placements-client", "lib/ui-placements-projection", "core/ui-contracts",
        "ui/AssistantCardBody", "lib/assistant-blocks", "ui/context-menu",
      ]) expect(await problems("src/" + file, `import "/src/${target}";`), file + " -> " + target).toBe(1);
    }
    for (const code of [
      'export * from "../views/chat/./MessageStream.tsx";',
      'import("../views/chat/Interactions?raw");',
      'import(`../lib/ui-placements-${part}`);',
      'const menu = require("../views/chat/SelectionMenu");',
    ]) expect(await problems("src/ui/Markdown.tsx", code), code).toBe(1);
  });

  it("allows ordinary Markdown layout, lazy loading and rich content", async () => {
    expect(await problems("src/ui/MessageBody.tsx", `
      import { MarkdownOnDemand } from "./MarkdownOnDemand";
      import "./markdown-links.css";
      export const Body = () => <section className="prose-j"><MarkdownOnDemand text="**Example**" /></section>;
    `)).toBe(0);
    expect(await problems("src/ui/MarkdownOnDemand.tsx", 'const load = () => import("./Markdown");')).toBe(0);
    expect(await problems("src/ui/Markdown.tsx", 'import "./stream/Chunk"; import "./reply-images-lazy";')).toBe(0);
    expect(await problems("src/views/chat/SegmentView.tsx", 'import "./MessageStream"; import "../../ui/MessageBody";')).toBe(0);
  });

  it("retires deleted edges from the baseline so they cannot come back", async () => {
    if (!baseline.length) return;
    const audit = new ESLint({
      cwd, overrideConfigFile: "eslint.modules.config.mjs",
      overrideConfig: { rules: { "persona-modules/boundary": ["error", "audit"] } },
    });
    const files = new Set(baseline.map((edge) => "src/" + edge.split(" -> ")[0]));
    const results = await audit.lintFiles([...files]);
    const edges = results.flatMap((r) => r.messages.filter((m) => m.ruleId === "persona-modules/boundary").map((m) => m.message));
    expect([...new Set(edges)].sort()).toEqual(baseline);
  });

  it.runIf(baseline.length > 0)("allows only the recorded edge, never another source or another target", async () => {
    const [source, target] = baseline[0]!.split(" -> ");
    const from = "src/" + source;
    const existing = `import "/src/${target}";`;
    expect(await problems(from, existing)).toBe(0);
    expect(await problems(from, existing + '\nimport "/src/core/ShellSlots";')).toBe(1);
    expect(await problems(from, 'import "/src/core/ShellSlots";')).toBe(1);
    expect(await problems("src/modules/health/OtherPage.tsx", existing)).toBe(1);
  });
});

describe("directory page roots", () => {
  const policy = (doc: unknown) => pagePolicyFromDocument(doc as Parameters<typeof pagePolicyFromDocument>[0]);

  it("keeps exact pages working and matches only the declared root prefix", () => {
    const p = policy({
      pages: [{ client: "web", path: "web/src/modules/audio/Editor.tsx", rationale: "x" }],
      page_roots: [{ client: "web", root: "web/src/pages/", rationale: "x" }],
    });
    expect(isPageBodyPath(p, "web/src/modules/audio/Editor.tsx")).toBe(true);
    expect(isPageBodyPath(p, "web/src/pages/mail/Body.tsx")).toBe(true);
    // A sibling directory with the same prefix is not inside the root.
    expect(isPageBodyPath(p, "web/src/pages-evil/Body.tsx")).toBe(false);
    expect(isPageBodyPath(p, "web/src/views/Other.tsx")).toBe(false);
  });

  it("honors exact-file and directory excludes, and ignores other clients", () => {
    const p = policy({
      page_roots: [{
        client: "web", root: "web/src/pages/", rationale: "x",
        exclude: ["web/src/pages/Shell.tsx", "web/src/pages/shell/"],
      }, { client: "apple", root: "apple/Modules/Health/", rationale: "x" }],
    });
    expect(isPageBodyPath(p, "web/src/pages/mail/Body.tsx")).toBe(true);
    expect(isPageBodyPath(p, "web/src/pages/Shell.tsx")).toBe(false);
    expect(isPageBodyPath(p, "web/src/pages/shell/Host.tsx")).toBe(false);
    expect(isPageBodyPath(p, "web/src/pages/shell/sub/Deep.tsx")).toBe(false);
    // The apple root never affects the Web matcher.
    expect(isPageBodyPath(p, "apple/Modules/Health/Editor.swift")).toBe(false);
  });

  it("never auto-covers protected shell and entry names under a root", () => {
    // Mirrors scripts/ci/ui_governance/pages.py:protected_source.
    for (const path of [
      "web/src/pages/NavigationBar.tsx",
      "web/src/pages/navigation/index.tsx",
      "web/src/pages/index.tsx",
      "web/src/pages/App.tsx",
      "web/src/pages/main.tsx",
      "web/src/pages/RootPage.tsx",
      "web/src/pages/ConversationBody.tsx",
      "web/src/pages/MessageComposer.tsx",
    ]) {
      expect(isProtectedPagePath(path), path).toBe(true);
    }
    for (const path of ["web/src/pages/BillingPage.tsx", "web/src/pages/reports/ReportsPage.tsx"]) {
      expect(isProtectedPagePath(path), path).toBe(false);
    }
    const p = policy({ page_roots: [{ client: "web", root: "web/src/pages/", rationale: "x" }] });
    expect(isPageBodyPath(p, "web/src/pages/NavigationBar.tsx")).toBe(false);
    expect(isPageBodyPath(p, "web/src/pages/index.tsx")).toBe(false);
    expect(isPageBodyPath(p, "web/src/pages/BillingPage.tsx")).toBe(true);
  });

  async function problemsWithPolicy(doc: unknown, file: string, code: string): Promise<number> {
    const eslint = new ESLint({
      cwd,
      overrideConfigFile: "eslint.modules.config.mjs",
      overrideConfig: {
        plugins: { "page-roots-test": { rules: { boundary: createBoundaryRule(policy(doc)) } } },
        rules: { "page-roots-test/boundary": "error" },
      },
    });
    const [result] = await eslint.lintText(code, { filePath: `${cwd}${file}` });
    return result!.messages.filter((m) => m.severity === 2 && m.ruleId === "page-roots-test/boundary").length;
  }

  it("locks root-matched files to the page boundary and withholds the debt exemption", async () => {
    // 6C-1 emptied shell-imports.baseline.json, so a shell host import is no longer debt-exempt for anyone. The page
    // root must still lock the matched source out; excluding the exact source removes the page classification.
    const source = "modules/health/Health.tsx";
    const target = "views/chat/ChatView.tsx";
    const code = `import "/src/${target}";`;
    const root = `web/src/${source.split("/").slice(0, -1).join("/")}/`;
    const doc = { page_roots: [{ client: "web", root, rationale: "directory" }] };
    expect(await problemsWithPolicy(doc, "src/" + source, code)).toBeGreaterThan(0);
    // Excluding the exact source removes the page-root classification; an ordinary shared import stays allowed.
    const excluded = { page_roots: [{ client: "web", root, rationale: "directory", exclude: ["web/src/" + source] }] };
    expect(await problemsWithPolicy(excluded, "src/" + source, 'import "/src/lib/router";')).toBe(0);
    // The excluded source is back to ordinary treatment; the now-debt-free shell boundary still rejects the host edge.
    expect(await problemsWithPolicy(excluded, "src/" + source, code)).toBeGreaterThan(0);
  });

  it("treats a root-only directory as standalone for global registration", async () => {
    // The directory name must not itself match a protected segment: the SHARED rule treats a
    // substring such as "root" inside "rootpages" as protected, so use a neutral business-page name.
    const doc = { page_roots: [{ client: "web", root: "web/src/features/independentpages/", rationale: "directory" }] };
    const file = "src/features/independentpages/Case.tsx";
    expect(await problemsWithPolicy(doc, file, "createRoot(document.body).render(<Case />);")).toBeGreaterThan(0);
    expect(await problemsWithPolicy(doc, file, 'import "../../views/shell/root-overlays";')).toBeGreaterThan(0);
    // Without the root the same non-page feature file keeps ordinary treatment.
    expect(await problemsWithPolicy({ pages: [] }, file, "createRoot(container).render(<Case />);")).toBe(0);
  });
});
