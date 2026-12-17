// The feature-module boundary (#13434, #13430 section 6; docs/web/web.md "Modules"), over all of src (`npm run lint`'s
// second pass): Persona Core never reaches into a module, and a module reaches another only when its descriptor names it
// in `needs`. Only the module list (src/modules/index.ts, and standalone.ts, its part main.tsx imports) and the module
// host (src/core/module-host.ts) join them.
//
//   - outside src/modules: no import of a module's files (`modules/<id>/…`), static or dynamic; the list itself
//     (`./modules`, `../modules`) is the way in. Tests may reach a module's files to test them.
//   - src/core: not even the list: the host knows no module.
//   - src/modules/<id>: no import of another module's files, unless its module.ts names that module in `needs`, and
//     never of the list.
//
// The disables of these rules (and of persona-modules/boundary below) are counted by
// scripts/ci/web_module_boundary_ratchet.py: the count can only go down.
import { readdirSync, readFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import parser from "@typescript-eslint/parser";
import hooks from "eslint-plugin-react-hooks";
import ts from "typescript";

const MODULES_DIR = new URL("./src/modules/", import.meta.url);

/** The modules (src/modules/<id>/module.ts) and the modules each names in `needs`. */
export function moduleNeeds() {
  return readdirSync(MODULES_DIR, { withFileTypes: true })
    .filter((e) => e.isDirectory() && readdirSync(new URL(`${e.name}/`, MODULES_DIR)).includes("module.ts"))
    .map((e) => {
      const source = readFileSync(new URL(`${e.name}/module.ts`, MODULES_DIR), "utf8");
      const needs = /\bneeds:\s*\[([^\]]*)\]/.exec(source)?.[1] ?? "";
      return { id: e.name, needs: [...needs.matchAll(/["']([a-z][a-z0-9-]*)["']/g)].map((m) => m[1]) };
    });
}

// the list is index.ts, and standalone.ts, its part main.tsx imports (src/modules/standalone.ts says why)
const INTO_A_MODULE = "(^|/)modules/(?!(index|standalone)$)[^/]+";
const outside = "Persona Core reaches a module only through the module list (src/modules/index.ts) and the module host (src/core/module-host.ts): docs/web/web.md \"Modules\".";
const inCore = "src/core knows no module: the module list registers them with the host (docs/web/web.md \"Modules\").";

/** no-restricted-imports and the same paths through a dynamic import(). */
function forbid(regexes, message) {
  const source = regexes.map((r) => `(${r})`).join("|");
  return {
    "no-restricted-imports": ["error", { patterns: regexes.map((regex) => ({ regex, message })) }],
    "no-restricted-syntax": ["error", { selector: `ImportExpression[source.value=/${source.replace(/\//g, "\\/")}/]`, message }],
  };
}

// The same boundary by where an import lands rather than how it is spelled: the specifier (or a template literal's
// static start) is resolved against the importing file, so `../../modules`, `../`, `./x/../../other` and
// import(`../modules/health/${x}`) are judged as what they reach. A template literal whose static start could still
// reach src/modules is refused: the boundary has to be readable.
const SRC = fileURLToPath(new URL("./src/", import.meta.url));
const MODULES = join(SRC, "modules");
const NEEDS = new Map(moduleNeeds().map(({ id, needs }) => [id, needs]));
const TEST = /\.test\.[cm]?[jt]sx?$/;

/** What a path under src reaches: the list, a module, somewhere under src/modules that can't be told, or nothing of them. */
function landing(abs, partial, incomplete = false) {
  const rel = relative(MODULES, abs);
  if (rel.startsWith("..") || isAbsolute(rel)) {
    if (!partial) return null;
    // a partial path (a template literal's start) that is an ancestor of src/modules may still reach into it, and so
    // may one whose last, unfinished segment begins a directory on the way (`../mod${x}`)
    if (!relative(abs, MODULES).startsWith("..")) return { kind: "unknown" };
    const toModules = relative(dirname(abs), MODULES);
    return incomplete && !toModules.startsWith("..") && toModules.split(sep)[0].startsWith(basename(abs)) ? { kind: "unknown" } : null;
  }
  if (rel === "") return partial ? { kind: "unknown" } : { kind: "list" };
  const [first, ...rest] = rel.split(sep);
  if (!rest.length && /^(index|standalone)(\.[cm]?[jt]sx?)?$/.test(first)) return { kind: "list" };
  if (incomplete && !rest.length) return { kind: "unknown" }; // `modules/hea${x}`: which module is not written
  return NEEDS.has(first) ? { kind: "module", id: first } : { kind: "unknown" };
}

/** Where the importing file is: in a module, in src/core, elsewhere in src, or the list's own directory. */
function placeOf(file) {
  const rel = relative(MODULES, file);
  if (!rel.startsWith("..") && !isAbsolute(rel)) {
    const parts = rel.split(sep);
    return parts.length > 1 ? { kind: "module", id: parts[0] } : { kind: "modules-root" };
  }
  const core = relative(join(SRC, "core"), file);
  if (!core.startsWith("..") && !isAbsolute(core)) return { kind: "core" };
  return { kind: "outside", test: TEST.test(file) };
}

function verdict(place, target) {
  if (!target || place.kind === "modules-root") return null;
  if (place.kind === "module") {
    if (target.kind === "module" && (target.id === place.id || (NEEDS.get(place.id) ?? []).includes(target.id))) return null;
    if (target.kind === "list") return `module "${place.id}" may not import the module list: the list imports the modules (docs/web/web.md "Modules").`;
    return `module "${place.id}" may import only the modules its module.ts names in \`needs\` (docs/web/web.md "Modules").`;
  }
  if (place.kind === "core") return inCore;
  if (place.test || target.kind === "list") return null;
  return outside;
}

// Shell implementations may compose one another. Pages and modules consume core/ui-contracts.
// Keep this boundary at the host level so ordinary view helpers and message body renderers remain reusable.
const HOSTS = new Set([
  "main", "App", "views/MacChrome", "views/side-panel-chunks",
  "views/assistant/AssistantTrayContents", "views/assistant/IncomingCallHost",
  "views/NewWorktreeHost", "views/CloseAgentLauncher", "views/CloseSpaceHost", "views/chat/ForwardHost",
  "views/NodePrompt", "text-lookup/host", "views/ShortcutHelp", "views/SidebarPeek",
  "views/Sidebar", "views/SidebarDerived", "views/SidebarRail", "views/SidebarRows",
  "views/ConversationRowDecorations", "views/assistant/AllChatsPopover",
  "views/PersonaAssistant", "views/PhoneTabBar", "views/SplitStage", "views/SidePanel", "views/Palette",
  "views/chat/ChatView", "views/chat/ConversationFrame", "views/chat/ChatHeaderActions", "views/chat/LeaderTimelineBar", "views/chat/Messages",
  "views/chat/MessageStream", "views/chat/message-action-model", "views/chat/message-display-mode", "views/chat/SelectionMenu", "views/chat/Picking",
  "views/chat/share-image", "views/chat/ExportDialog", "views/chat/ExportImage",
  "views/chat/MessageActions", "views/chat/ReplyBar", "views/chat/Composer", "views/chat/ComposerPanel",
  "views/chat/composer-layout/host", "views/chat/ComposerPinnedTool", "views/chat/CollapsibleComposer",
  "views/chat/AgentStatusLine", "views/chat/RefinedAgentStatusLine", "views/chat/RunningStatusBar",
  "views/chat/StoppedAgentLine", "views/chat/ReadOnlyAgentLine", "views/chat/ContextRestartNotice",
  "views/chat/QueueStrip", "views/chat/QueuePanel",
]);
const CONTRACTS = "core/ui-contracts";
const SHELL_DIRS = ["core/shell", "views/shell", "shell"];

/** The Web page policy read from page-exemptions.json: exact files plus directory roots with excludes. */
export function pagePolicyFromDocument(doc) {
  const exact = new Set((doc?.pages ?? []).filter((p) => p?.client === "web" && typeof p.path === "string").map((p) => p.path));
  const roots = (doc?.page_roots ?? [])
    .filter((r) => r?.client === "web" && typeof r.root === "string")
    .map((r) => ({
      root: r.root,
      excludes: (Array.isArray(r.exclude) ? r.exclude : []).map((item) => String(item).replace(/\/+$/u, "")),
    }));
  return { exact, roots };
}

// Mirrors pages.py:protected_source. A concrete shell/conversation/navigation/launcher name can never
// be auto-covered by a directory root; the manifest must exclude it explicitly.
const PROTECTED_PAGE_STEMS = new Set(["app", "main", "index"]);
const PROTECTED_PAGE_PART = /chat|conversation|message|timeline|composer|sidebar|navigation|navigator|tabbar|router|shell|root|spacepro|^nav|^appbar|^mainactivity|^settings(?:home|categor|entries)/u;

/** Whether a repository-relative concrete source path carries a protected shell/launcher name. */
export function isProtectedPagePath(repoPath) {
  const parts = repoPath.split("/");
  const file = parts[parts.length - 1] ?? "";
  const stem = file.replace(/\.[cm]?[jt]sx?$/u, "").toLowerCase();
  if (PROTECTED_PAGE_STEMS.has(stem)) return true;
  return parts.some((part) => PROTECTED_PAGE_PART.test(part.toLowerCase().replace(/[-_.]/gu, "")));
}

/** Whether a repository-relative path is an audited page body: an exact page or under a root not excluded. */
export function isPageBodyPath(policy, repoPath) {
  if (policy.exact.has(repoPath)) return true;
  if (isProtectedPagePath(repoPath)) return false;
  return policy.roots.some(({ root, excludes }) =>
    repoPath.startsWith(root) &&
    !excludes.some((item) => repoPath === item || repoPath.startsWith(item + "/")));
}

const pagePolicy = pagePolicyFromDocument(JSON.parse(readFileSync(new URL("../spec/ui-governance/page-exemptions.json", import.meta.url), "utf8")));
// changed_ratchets.py rejects new list items, including replacements. Audit mode also catches stale edges.
const debt = new Set(JSON.parse(readFileSync(new URL("./shell-imports.baseline.json", import.meta.url), "utf8")));
const srcPath = (file) => relative(SRC, file).split(sep).join("/");
const stem = (file) => file.replace(/\.[cm]?[jt]sx?$/, "");
const under = (path, dir) => path === dir || path.startsWith(dir + "/");

function shellHost(path) {
  return HOSTS.has(path) || SHELL_DIRS.some((dir) => under(path, dir)) || /^core\/[^/]+Slots$/.test(path);
}

// Prose, streaming chunks and the plain fallback render content. The transcript supplies any surrounding controls.
function messageBody(path) {
  return /^ui\/(?:MessageBody|[Mm]arkdown|stream\/|PathTextOnDemand|ReplyBlocks|reply-images-)/.test(path) ||
    path === "lib/assistant-card-text" || under(path, "views/chat/message-body");
}

function shellVerdict(file, abs, partial, audit, page) {
  if (TEST.test(file)) return null;
  const from = srcPath(file);
  const target = stem(srcPath(abs));
  if (messageBody(stem(from))) {
    if (partial) return "Use a literal import so the message body boundary can be checked.";
    if (shellHost(target) || under(target, "core") || under(target, "views/chat") && !messageBody(target) ||
        under(target, "views/settings-v2") || target.startsWith("lib/ui-placements") ||
        /^(lib\/(assistant-blocks|assistant-card-actions)|ui\/(AssistantCardBody|context-menu|menu-model|useDeferredMenu))$/.test(target)) {
      return "Message body renderers cannot assemble the stream, actions, placements or interactive controls.";
    }
  }
  if (under(from, CONTRACTS)) {
    if (under(target, CONTRACTS) || target.startsWith("lib/ui-placements-")) return null;
    return "The public shell contracts may only depend on placement readers and other contracts.";
  }
  if (["core/module-contributions", "core/module-page-slots"].includes(target) &&
      !/^core\/(ChatSlots|NewAgentSlots|TasksSlots|SettingsRows)\.tsx$/.test(from) &&
      !(from === "views/assistant/IncomingCall.tsx" && target === "core/module-page-slots")) {
    return "Only slot hosts can read module contributions.";
  }
  if (target === "core/SettingsRows" && !["views/settings/ModelsSettings.tsx", "views/settings/integrations/LarkGatewaySettings.tsx"].includes(from))
    return "Only the managed Settings hosts can mount module rows.";
  if (target === "core/ModuleCard" && from !== "views/chat/Interactions.tsx")
    return "Only the interaction host can mount module cards.";
  if (!page && from === "views/assistant/Tasks.tsx" && target === "views/assistant/AssistantTrayContents") return null;
  if (target === "views/shell/root-overlays") {
    if (!page && ["App.tsx", "views/side-panel-chunks.ts", "views/UsageBars.tsx", "views/assistant/Tasks.tsx"].includes(from)) return null;
    return "Only the root overlay hosts may use the registry. Use core/ui-contracts for placement reads.";
  }
  if (!page) {
    if (from.startsWith("core/") || shellHost(stem(from))) return null;
    // The existing conversation and sidebar implementations are split across sibling files.
    if (from.startsWith("views/chat/") && target.startsWith("views/chat/")) return null;
    if (/^views\/(Sidebar|sidebar-)/.test(from) && target.startsWith("views/Sidebar")) return null;
  }
  if (partial) {
    if (under(target, "core") || shellHost(target) || ["core", ...HOSTS, ...SHELL_DIRS].some((host) => host.startsWith(target))) {
      return "Use a literal import so the shell boundary can be checked.";
    }
    return null;
  }
  if (target === CONTRACTS || target === CONTRACTS + "/index") return null;
  if (!shellHost(target) && !under(target, CONTRACTS)) return null;
  // Resolve only protected imports. The debt key includes both concrete files, regardless of import spelling.
  const resolved = ts.resolveModuleName(abs, file, { moduleResolution: ts.ModuleResolutionKind.Bundler }, ts.sys);
  const edge = from + " -> " + srcPath(resolved.resolvedModule?.resolvedFileName ?? abs);
  if (audit) return edge;
  if (!page && debt.has(edge)) return null;
  return edge + ": import the public core/ui-contracts API instead of a shell implementation.";
}

export function createBoundaryRule(policy) {
  const isPageBody = (from) => isPageBodyPath(policy, "web/src/" + from);
  return {
    meta: { type: "problem", schema: [{ enum: ["audit"] }] },
    create(context) {
      const file = context.filename ?? context.getFilename();
      const place = placeOf(file);
      const from = srcPath(file);
      const feature = place.kind === "module" && !TEST.test(file);
      const page = isPageBody(from);
      const standalone = !TEST.test(file) && (under(from, "pages") || page);
      const check = (node, source) => {
      if (!source) return;
      let spec = "", partial = false;
      if (source.type === "Literal" && typeof source.value === "string") spec = source.value;
      else if (source.type === "TemplateLiteral") {
        spec = source.quasis[0].value.cooked ?? "";
        partial = source.expressions.length > 0;
      }
      if (!spec) {
        if (!TEST.test(file)) context.report({ node, message: "Use a literal path or a template with a static directory for imports." });
        return;
      }
      spec = spec.split(/[?#]/)[0];
      if (!spec.startsWith(".") && !spec.startsWith("/src/")) return;
      const abs = spec.startsWith("/") ? resolve(SRC, "..", spec.slice(1)) : resolve(dirname(file), spec);
      const incomplete = partial && !spec.endsWith("/") && !spec.endsWith(".");
      const entry = stem(srcPath(abs));
      if (feature && entry.endsWith("/test-register")) {
        context.report({ node, message: "Module registration fixtures are test-only." });
        return;
      }
      if (feature && entry === "core/module-host" && !["modules/mail/test-register.ts", "modules/recording/test-register.ts"].includes(from)) {
        const readOnly = node.type === "TSImportType" || node.importKind === "type" || node.exportKind === "type" ||
          node.type === "ImportDeclaration" && node.specifiers.every(s => s.importKind === "type" ||
            ["moduleOn", "hubServes", "useModuleStates"].includes(s.imported?.name));
        if (!readOnly) context.report({ node, message: "Modules declare contributions on their descriptor. Only the shell may register or load them." });
        return;
      }
      if (feature && ["lib/palette", "lib/panel"].includes(entry) &&
          (node.type !== "ImportDeclaration" || node.specifiers.some(s => s.type !== "ImportSpecifier"))) {
        context.report({ node, message: "Use named imports for shell helpers." });
        return;
      }
      if ((standalone || feature) && ["views/NewAgent", "views/UsagePopover"].includes(entry)) {
        context.report({ node: source, message: "Use the shell opener instead of mounting a global overlay." });
        return;
      }
      if (!TEST.test(file) && (entry === "lib/palette" || entry === "lib/panel") &&
          node.specifiers?.some(s => ["registerContextCommands", "registerSidePanelPreloader", "useSidePanelHost"].includes((s.imported ?? s.local)?.name)) &&
          !["App.tsx", "lib/node-palette.ts"].includes(from)) {
        context.report({ node: source, message: "Global registrations belong to the shell." });
        return;
      }
      const message = verdict(place, landing(abs, partial, incomplete)) ??
        shellVerdict(file, abs, partial, context.options[0] === "audit", page);
      if (message) context.report({ node: source, message });
    };
    return {
      ImportDeclaration: (n) => check(n, n.source),
      ExportNamedDeclaration: (n) => check(n, n.source),
      ExportAllDeclaration: (n) => check(n, n.source),
      TSImportType: (n) => check(n, n.source ?? n.argument?.literal),
      ImportExpression: (n) => check(n, n.source),
      TSExternalModuleReference: (n) => check(n, n.expression),
      CallExpression(n) {
        if (n.callee.name === "require") check(n, n.arguments[0]);
        if (!standalone && !feature) return;
        const name = n.callee.name ?? n.callee.property?.name;
        // The picture-in-picture window owns its own document. A stage portal uses the provided element.
        if (feature && name === "createRoot" && n.arguments[0]?.object?.property?.name === "document") return;
        if (["registerContextCommands", "registerSidePanelPreloader", "useSidePanelHost", "registerShellEntry", "registerRootOverlay", "createRoot", "hydrateRoot"].includes(name) ||
            name === "createPortal" && n.arguments[1]?.object?.name === "document") {
          context.report({ node: n, message: "Modules and standalone pages cannot register global entries or mount another root." });
        }
      },
    };
  },
  };
}

const boundary = createBoundaryRule(pagePolicy);

// react-hooks only so the code's own disable comments for its rules resolve; none of its rules is on here
const base = {
  plugins: { "react-hooks": hooks, "persona-modules": { rules: { boundary } } },
  linterOptions: { reportUnusedDisableDirectives: false },
  languageOptions: { parser, parserOptions: { ecmaVersion: "latest", sourceType: "module", ecmaFeatures: { jsx: true } } },
};

const LIST = ["(^|/)modules/?$", "(^|/)modules/(index|standalone)(\\.[jt]sx?)?$"];

export default [
  { ...base, files: ["src/**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}"], rules: { "persona-modules/boundary": "error" } },
  { ...base, files: ["src/**/*.ts", "src/**/*.tsx"], ignores: ["src/modules/**", "src/**/*.test.ts", "src/**/*.test.tsx"], rules: { "persona-modules/boundary": "error", ...forbid([INTO_A_MODULE], outside) } },
  { ...base, files: ["src/core/**/*.ts", "src/core/**/*.tsx"], rules: { "persona-modules/boundary": "error", ...forbid([INTO_A_MODULE, ...LIST], inCore) } },
  ...moduleNeeds().map(({ id, needs }) => {
    const allowed = [id, ...needs].join("|");
    const message = `module "${id}" may import only the modules its module.ts names in \`needs\`, and never the module list (docs/web/web.md "Modules").`;
    return {
      ...base,
      files: [`src/modules/${id}/**/*.ts`, `src/modules/${id}/**/*.tsx`],
      rules: {
        "persona-modules/boundary": "error",
        // spelled paths through src/modules; relative ones (`../other`, `../`) persona-modules/boundary resolves
        ...forbid([`(^|/)modules/(?!(${allowed})(/|$))[^/]+`, ...LIST], message),
      },
    };
  }),
];
