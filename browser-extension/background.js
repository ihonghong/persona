import { formatDraftBatch, formatSelectionMessage, MAX_SELECTION_CHARS } from "./lib/context-xml.js";
import { listAnnotationDestinations, prepareDelivery, submitDelivery } from "./lib/hub-client.js";
// url-rules.js installs globalThis.PersonaUrlRules (no ESM exports) so the same
// file also runs as a classic content script; import it for its side effect.
import "./lib/url-rules.js";
import "./lib/actions.js";
import { STORAGE_KEYS, saveUrlRules, readState, toggleShowSelectionButton } from "./lib/storage.js";

const { appendRule, hostRuleForUrl } = globalThis.PersonaUrlRules;

const { tools, shortcuts, contextMenu } = globalThis.PersonaActions;
const CONTEXT_MENU_ID = contextMenu.comment.id;
const DISABLE_SITE_MENU_ID = contextMenu.disableSite.id;

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

let menuVersion = 0;
async function registerContextMenu() {
  const version = ++menuVersion;
  const state = await readState().catch(() => null);
  if (version !== menuVersion) return;
  // An update can leave menus registered by the previous version.
  chrome.contextMenus.removeAll(() => {
    // A later switch change may already have removed these entries.
    if (version !== menuVersion || !state?.contextMenusEnabled) return;
    chrome.contextMenus.create({
      id: CONTEXT_MENU_ID,
      title: msg(contextMenu.comment.title),
      contexts: contextMenu.comment.contexts,
    });
    // One-click "disable on this site"; available both on page and selection contexts.
    chrome.contextMenus.create({
      id: DISABLE_SITE_MENU_ID,
      title: msg(contextMenu.disableSite.title),
      contexts: contextMenu.disableSite.contexts,
    });
  });
}

chrome.runtime.onInstalled.addListener(registerContextMenu);
chrome.runtime.onStartup.addListener(registerContextMenu);
chrome.storage.onChanged.addListener((changes, area) => {
  if (area === "local" && changes[STORAGE_KEYS.contextMenusEnabled]) return registerContextMenu();
});

async function disableOnSite(pageUrl) {
  const hostRule = hostRuleForUrl(pageUrl);
  if (!hostRule) return { ok: false, reason: "unsupported_url" };
  const state = await readState();
  // "Disable on this site" always lands in blacklist semantics: if the user was in
  // whitelist mode, switch to blacklist and preserve their existing text as rules.
  const nextText = appendRule(state.urlRules, hostRule);
  await saveUrlRules({ mode: "blacklist", rulesText: nextText });
  return { ok: true, rule: hostRule, mode: "blacklist", rulesText: nextText };
}

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (!tools.menus(await readState())) return;
  if (info.menuItemId === DISABLE_SITE_MENU_ID) {
    const pageUrl = info.pageUrl || tab?.url || "";
    await disableOnSite(pageUrl);
    return;
  }
  if (info.menuItemId !== CONTEXT_MENU_ID || !tab?.id) return;
  const selectionText = typeof info.selectionText === "string" ? info.selectionText : "";
  chrome.tabs.sendMessage(
    tab.id,
    {
      type: contextMenu.comment.message,
      selectionText,
      pageUrl: info.pageUrl || tab.url || "",
      pageTitle: tab.title || "",
    },
    () => {
      // Restricted pages (chrome://, Chrome Web Store) do not run content scripts; ignore lastError.
      void chrome.runtime.lastError;
    },
  );
});

// Global keyboard shortcuts (chrome.commands). The toggle flips the same stored
// flag the popup switch uses; storage.onChanged updates every open tab.
// chrome.commands and the content-script in-page fallback can both observe the
// same chord in shells that deliver commands late; collapse toggles within 600ms.
let lastToggleAt = 0;
async function runTogglePersona() {
  if (!shortcuts.toggle.enabled(await readState())) return null;
  const now = Date.now();
  if (now - lastToggleAt < 600) return null;
  lastToggleAt = now;
  return toggleShowSelectionButton();
}

if (chrome.commands?.onCommand) {
  chrome.commands.onCommand.addListener(async (command) => {
    try {
      if (command === shortcuts.toggle.command) {
        await runTogglePersona();
        return;
      }
      if (command === shortcuts.annotate.command) {
        if (!shortcuts.annotate.enabled(await readState())) return;
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.id) {
          chrome.tabs.sendMessage(tab.id, { type: shortcuts.annotate.message }, () => void chrome.runtime.lastError);
        }
      }
    } catch {
      // commands unavailable in restricted contexts; the popup toggle still works.
    }
  });
}

function paired(state) {
  return Boolean(state.hubUrl && state.token && state.deviceId);
}

function sendError(err, retry = false) {
  if (err?.upgradeMessageKey) return { ok: false, preserveOpId: false, error: msg(err.upgradeMessageKey) };
  const preserveOpId = retry || Boolean(err?.preserveOpId);
  const key = preserveOpId ? "errorSendUncertain" :
    err?.needsAuth ? "errorSessionExpired" :
    [403, 404].includes(err?.status) || err?.code === "annotation_target_unavailable" ? "errorTargetUnavailable" : "errorSendFailed";
  // Do not echo remote URLs or arbitrary server response text into the page.
  return { ok: false, preserveOpId, error: key === "errorSendFailed" ? msg(key, [String(err?.status || "—")]) : msg(key) };
}

async function prepareComment(payload) {
  const state = await readState();
  if (!paired(state)) return { ok: false, error: msg("errorNotSignedIn") };
  let text;
  try {
    text = payload.batch ? formatDraftBatch(payload) : payload.text || formatSelectionMessage({
      ...payload, defaultComment: msg("popoverDefaultComment"),
    });
  } catch (err) {
    return { ok: false, error: msg(err instanceof RangeError ? "errorBatchBudget" : "errorNoSelection") };
  }
  // The selected quote's existing limit is on its excerpt. For batches it is on the whole serialized block.
  if (!text || [...text].length > MAX_SELECTION_CHARS + (payload.batch ? 0 : 4096)) {
    return { ok: false, error: msg("errorBatchBudget") };
  }
  let remaining = 2 * 1024 * 1024; // base64 characters, not decoded bytes
  const images = [];
  for (const im of Array.isArray(payload.images) ? payload.images : []) {
    if (images.length === 4) break;
    if (!im || !["image/jpeg", "image/png"].includes(im.mime) || typeof im.data !== "string" ||
        im.data.length > 512 * 1024 || im.data.length > remaining || !/^[A-Za-z0-9+/]+={0,2}$/.test(im.data)) continue;
    images.push({ mime: im.mime, data: im.data });
    remaining -= im.data.length;
  }
  try {
    return { ok: true, attempt: await prepareDelivery({ ...state, text, images, target: payload.target }) };
  } catch (err) {
    return { ...sendError(err), preserveOpId: false };
  }
}

async function submitComment({ attempt, retry }) {
  const state = await readState();
  if (!paired(state)) return { ok: false, preserveOpId: Boolean(retry), error: msg(retry ? "errorSendUncertain" : "errorNotSignedIn") };
  try {
    return await submitDelivery(attempt, { ...state, retry });
  } catch (err) {
    return sendError(err, retry);
  }
}

async function captureDocument(sender) {
  const { id, windowId } = sender.tab || {};
  const { documentId } = sender;
  if (!Number.isInteger(id) || !Number.isInteger(windowId) || sender.frameId !== 0 || !documentId) return null;
  let invalidated = false;
  const activated = (event) => { if (event.windowId === windowId) invalidated = true; };
  const updated = (tabId, changes) => { if (tabId === id && (changes.url || changes.status === "loading")) invalidated = true; };
  const removed = (tabId) => { if (tabId === id) invalidated = true; };
  chrome.tabs.onActivated.addListener(activated);
  chrome.tabs.onUpdated.addListener(updated);
  chrome.tabs.onRemoved.addListener(removed);
  const current = async () => {
    try {
      const [active] = await chrome.tabs.query({ active: true, windowId });
      if (invalidated || active?.id !== id || active.url !== sender.url) return false;
      const reply = await chrome.tabs.sendMessage(id, { type: "persona.captureDocument" }, { documentId });
      return !invalidated && reply?.ok === true;
    } catch { return false; }
  };
  try {
    if (!await current()) return null;
    const image = await chrome.tabs.captureVisibleTab(windowId, { format: "png" });
    return await current() ? image : null;
  } finally {
    chrome.tabs.onActivated.removeListener(activated);
    chrome.tabs.onUpdated.removeListener(updated);
    chrome.tabs.onRemoved.removeListener(removed);
  }
}

chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (!message || typeof message.type !== "string") return false;

  if (message.type === "persona.getSettings") {
    readState()
      .then(({ showSelectionButton, annotateEnabled, inPageHotkeys, contextMenusEnabled, urlRulesMode, urlRules, hubUrl }) =>
        sendResponse({ showSelectionButton, annotateEnabled, inPageHotkeys, contextMenusEnabled, urlRulesMode, urlRules, hubUrl }))
      .catch(() => sendResponse(null));
    return true;
  }

  if (message.type === shortcuts.toggle.message) {
    runTogglePersona()
      .then((enabled) => sendResponse({ ok: true, enabled }))
      .catch((err) => sendResponse({ ok: false, error: err?.message || "toggle failed" }));
    return true;
  }

  if (message.type === "persona.getCommandBindings") {
    if (!chrome.commands?.getAll) {
      sendResponse({ ok: false, commands: [] });
      return false;
    }
    chrome.commands.getAll((commands) => {
      if (chrome.runtime.lastError) {
        sendResponse({ ok: false, commands: [], error: chrome.runtime.lastError.message });
      } else {
        sendResponse({ ok: true, commands: commands || [] });
      }
    });
    return true;
  }

  if (message.type === "persona.captureScreenshot") {
    captureDocument(sender)
      .then((dataUrl) => sendResponse(dataUrl ? { ok: true, dataUrl } : { ok: false }))
      .catch(() => sendResponse({ ok: false }));
    return true;
  }

  if (message.type === "persona.listDestinations") {
    readState().then(async (state) => ({ ok: true, targets: await listAnnotationDestinations(state) }))
      .then(sendResponse).catch((err) => sendResponse({ ...sendError(err), preserveOpId: false }));
    return true;
  }

  if (message.type === contextMenu.disableSite.message) {
    disableOnSite(message.url || "")
      .then((res) => sendResponse(res))
      .catch((err) => sendResponse({ ok: false, reason: "error", error: err?.message || "Unexpected error" }));
    return true;
  }

  if (message.type === "persona.prepareComment" || message.type === "persona.submitComment") {
    const prepare = message.type === "persona.prepareComment";
    const operation = prepare ? prepareComment(message) : submitComment(message);
    operation.then(sendResponse).catch((err) => sendResponse(sendError(err, !prepare)));
    return true;
  }

  return false;
});
