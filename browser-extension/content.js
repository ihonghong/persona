// Persona selection button & comment popover content script.
// Isolated inside Shadow DOM so host page styles never affect Persona UI and vice versa.

(() => {
  if (globalThis.__personaSelectionExtLoaded) return;
  globalThis.__personaSelectionExtLoaded = true;

  const HOST_ID = "persona-selection-ext-host";
  const BUTTON_WIDTH = 128;
  const BUTTON_HEIGHT = 34;
  const POPOVER_WIDTH = 344;
  const POPOVER_EST_HEIGHT = 276;
  const VIEWPORT_MARGIN = 12;

  // Built-in English fallback so the Shadow DOM never renders raw i18n keys when
  // chrome.i18n is unavailable or the extension context was invalidated by a reload
  // while the page stayed open (the Mac/Dia "popoverTitle / popoverCancel" report).
  const I18N_FALLBACK_EN = {
    selectionButtonLabel: "Ask Persona",
    popoverTitle: "Send to Persona",
    popoverClose: "Close",
    popoverPlaceholder: "Write a comment or question…",
    popoverHintShortcut: "Ctrl/⌘ + Enter to send",
    popoverCancel: "Cancel",
    popoverSend: "Send",
    popoverSending: "Sending…",
    popoverRetry: "Retry",
    popoverSentToast: "Sent to Persona",
    toastSiteDisabled: "Persona is off on this site",
    popoverDisableSite: "Turn off Persona on this site",
    errorSendFailed: "Couldn't send: $1",
    errorContextInvalidated: "Persona extension was updated — refresh this page, then try again.",
  };

  function msg(key, substitutions) {
    try {
      const value = chrome.i18n.getMessage(key, substitutions);
      if (value) return value;
    } catch {
      // chrome.i18n unavailable / extension context invalidated: use English copy below.
    }
    const fallback = I18N_FALLBACK_EN[key] ?? key;
    if (substitutions !== undefined && substitutions !== null) {
      const values = Array.isArray(substitutions) ? substitutions : [substitutions];
      return fallback.replace(/\$1/g, String(values[0] ?? ""));
    }
    return fallback;
  }

  // After an extension reload an old tab's messaging context is dead; recovery is
  // to refresh that page. Detected without throwing via chrome.runtime.id.
  function contextInvalidated() {
    try {
      return !chrome.runtime || !chrome.runtime.id;
    } catch {
      return true;
    }
  }

  function clampPosition(rect, panelWidth, panelHeight, gap = 8) {
    const vw = window.innerWidth || 1024;
    const vh = window.innerHeight || 768;
    const safeLeft = Number.isFinite(rect?.left) ? rect.left : VIEWPORT_MARGIN;
    const safeTop = Number.isFinite(rect?.top) ? rect.top : VIEWPORT_MARGIN;
    const safeBottom = Number.isFinite(rect?.bottom) ? rect.bottom : safeTop;
    const safeWidth = Number.isFinite(rect?.width) ? rect.width : 0;

    let left = safeLeft + safeWidth / 2 - panelWidth / 2;
    const maxLeft = Math.max(VIEWPORT_MARGIN, vw - panelWidth - VIEWPORT_MARGIN);
    left = Math.min(Math.max(left, VIEWPORT_MARGIN), maxLeft);

    let top = safeBottom + gap;
    if (top + panelHeight + VIEWPORT_MARGIN > vh) {
      const above = safeTop - panelHeight - gap;
      top = above >= VIEWPORT_MARGIN ? above : Math.max(VIEWPORT_MARGIN, vh - panelHeight - VIEWPORT_MARGIN);
    }
    return { left: Math.round(left), top: Math.round(top) };
  }

  function selectionPreview(raw, maxChars = 240) {
    const normalized = String(raw || "").replace(/\s+/g, " ").trim();
    const chars = [...normalized];
    return chars.length <= maxChars ? normalized : `${chars.slice(0, maxChars).join("")}…`;
  }

  function isEditableTarget(node) {
    if (!node) return false;
    const el = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
    if (!el || typeof el.closest !== "function") return false;
    return Boolean(el.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"], [contenteditable="plaintext-only"]'));
  }
  const STYLE_TEXT = `
    :host {
      all: initial;
      color: var(--ext-ink);
      font: 13px/1.45 var(--ext-font);
    }

    .floating-btn {
      position: fixed;
      z-index: 2147483647;
      display: inline-flex;
      align-items: center;
      gap: 6px;
      height: 34px;
      padding: 0 12px 0 10px;
      border-radius: var(--ext-radius-pill);
      border: var(--ext-border);
      background: var(--ext-surface);
      color: var(--ext-ink);
      font: 500 13px/1 var(--ext-font);
      white-space: nowrap;
      cursor: pointer;
      box-shadow: var(--ext-shadow-raised);
      transition: transform 0.12s ease, background 0.12s ease;
    }

    .floating-btn:hover {
      background: var(--ext-inset);
      transform: translateY(-1px);
    }

    .floating-btn:focus-visible {
      outline: var(--ext-focus);
      outline-offset: 2px;
    }

    .floating-btn[hidden], .popover[hidden], .toast[hidden], .error-box[hidden] {
      display: none !important;
    }

    .popover {
      position: fixed;
      z-index: 2147483647;
      width: min(344px, calc(100vw - 24px));
      border-radius: var(--ext-radius-card);
      border: var(--ext-border);
      background: var(--ext-surface);
      color: var(--ext-ink);
      box-shadow: var(--ext-shadow-overlay);
      overflow: hidden;
    }

    .popover-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 10px 12px 8px;
      border-bottom: 1px solid var(--ext-line);
    }

    .brand {
      display: inline-flex;
      align-items: center;
      gap: 7px;
      font-weight: 600;
      font-size: 13px;
      color: var(--ext-ink);
      min-width: 0;
    }

    .header-actions {
      display: inline-flex;
      align-items: center;
      gap: 2px;
      flex-shrink: 0;
    }

    .pick-element-btn, .site-disable-btn, .close-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 28px;
      height: 28px;
      padding: 0 6px;
      border: 0;
      border-radius: var(--ext-radius-control);
      background: transparent;
      color: var(--ext-ink-2);
      cursor: pointer;
      font-size: 14px;
      line-height: 1;
      flex-shrink: 0;
    }

    .pick-element-btn:hover {
      background: var(--ext-inset);
      color: var(--ext-action);
    }

    .site-disable-btn:hover:not(:disabled) {
      background: var(--ext-inset);
      color: var(--ext-danger);
    }

    .site-disable-btn:disabled {
      opacity: 0.5;
      cursor: default;
    }

    .close-btn {
      font-size: 16px;
    }

    .close-btn:hover {
      background: var(--ext-inset);
      color: var(--ext-ink);
    }

    .popover-body {
      padding: 10px 12px 12px;
      display: flex;
      flex-direction: column;
      gap: 10px;
    }

    .quote-box {
      padding: 8px 10px;
      border-radius: var(--ext-radius-control);
      background: var(--ext-inset);
      border-inline-start: 3px solid var(--ext-accent);
      display: flex;
      flex-direction: column;
      gap: 3px;
    }

    .quote-title {
      font-size: 11px;
      font-weight: 600;
      color: var(--ext-ink-2);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .quote-text {
      font-size: 12.5px;
      color: var(--ext-ink);
      display: -webkit-box;
      -webkit-line-clamp: 3;
      -webkit-box-orient: vertical;
      overflow: hidden;
      word-break: break-word;
    }

    .comment-input {
      width: 100%;
      min-height: 68px;
      max-height: 160px;
      resize: vertical;
      padding: 9px 10px;
      border-radius: var(--ext-radius-control);
      border: var(--ext-border);
      background: var(--ext-field);
      color: var(--ext-ink);
      font: 400 13px/1.45 var(--ext-font);
      outline: none;
    }

    .comment-input:focus {
      outline: var(--ext-focus);
      outline-offset: 1px;
    }

    .comment-input::placeholder {
      color: var(--ext-ink-2);
    }

    .error-box {
      padding: 8px 10px;
      border-radius: var(--ext-radius-control);
      background: var(--ext-danger-tint);
      border: 1px solid var(--ext-danger-line);
      color: var(--ext-danger);
      font-size: 12px;
      line-height: 1.4;
      word-break: break-word;
    }

    .popover-footer { flex-wrap: wrap;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
    }

    .shortcut-hint {
      font-size: 11px;
      color: var(--ext-ink-2);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .actions {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      flex-shrink: 0;
    }

    .btn {
      height: 30px;
      padding: 0 12px;
      border-radius: var(--ext-radius-control);
      font: 500 12.5px/1 var(--ext-font);
      white-space: nowrap;
      cursor: pointer;
      border: 1px solid transparent;
      transition: background 0.12s ease, opacity 0.12s ease;
    }

    .btn:disabled {
      opacity: 0.55;
      cursor: default;
    }

    .btn-secondary {
      background: transparent;
      border-color: var(--ext-line);
      color: var(--ext-ink);
    }

    .btn-secondary:hover:not(:disabled) {
      background: var(--ext-inset);
    }

    .btn-primary {
      background: var(--ext-action);
      color: var(--ext-action-text);
    }

    .btn-primary:hover:not(:disabled) {
      background: var(--ext-action-hover);
    }

    .toast {
      position: fixed;
      right: 18px;
      bottom: 18px;
      z-index: 2147483647;
      display: inline-flex;
      align-items: center;
      gap: 8px;
      padding: 9px 14px;
      border-radius: var(--ext-radius-pill);
      border: var(--ext-border);
      background: var(--ext-surface);
      color: var(--ext-ink);
      font: 500 13px/1 var(--ext-font);
      box-shadow: var(--ext-shadow-raised);
      white-space: nowrap;
    }

    .toast-dot {
      width: 8px;
      height: 8px;
      border-radius: 50%;
      background: var(--ext-green);
      flex-shrink: 0;
    }

    @media (prefers-reduced-motion: reduce) {
      .floating-btn, .btn { transition: none; }
      .floating-btn:hover { transform: none; }
    }

    .mark {
      width: 15px;
      height: 15px;
      flex-shrink: 0;
    }
  `;

  const MARK_SVG = `<svg class="mark" viewBox="0 0 24 24" fill="none" aria-hidden="true"><circle cx="12" cy="12" r="10" fill="currentColor" opacity="0.12"/><path d="M8.5 16.5V7.5h4.3c2.1 0 3.5 1.2 3.5 3.1 0 1.9-1.4 3.1-3.5 3.1h-2.3v2.8H8.5Zm2-4.6h2.1c1 0 1.7-.5 1.7-1.3s-.7-1.3-1.7-1.3h-2.1v2.6Z" fill="currentColor"/></svg>`;

  const { tools, shortcuts, contextMenu, popup } = globalThis.PersonaActions;
  let settings = null;
  let hostEl = null;
  let shadow = null;
  let floatingBtn = null;
  let popoverEl = null;
  let quoteTitleEl = null;
  let quoteTextEl = null;
  let commentInput = null;
  let errorBox = null;
  let cancelBtn = null;
  let sendBtn = null;
  let toastEl = null;
  let toastLabelEl = null;

  let currentSelection = "";
  let currentRect = null;
  let currentPageTitle = "";
  let currentPageUrl = "";
  const drafts = globalThis.PersonaDrafts;
  let quickSend = drafts.sender();
  let currentRange = null;
  let activeRange = null;
  let targetControl = null;
  let addDraftBtn = null;
  let sending = false;
  let selectionTimer = null;
  let toastTimer = null;

  function ensureUI() {
    if (hostEl && document.documentElement.contains(hostEl)) return;
    hostEl = document.createElement("div");
    hostEl.id = HOST_ID;
    shadow = hostEl.attachShadow({ mode: "open" });

    globalThis.PersonaExtensionTheme.apply(shadow, STYLE_TEXT + globalThis.PersonaDestinationPicker.css);

    floatingBtn = document.createElement("button");
    floatingBtn.type = "button";
    floatingBtn.className = "floating-btn";
    floatingBtn.hidden = true;
    floatingBtn.setAttribute("data-persona-role", "selection-button");
    floatingBtn.innerHTML = `${MARK_SVG}<span></span>`;
    floatingBtn.querySelector("span").textContent = msg("selectionButtonLabel");
    floatingBtn.addEventListener("mousedown", (e) => {
      e.preventDefault();
      e.stopPropagation();
    });
    floatingBtn.addEventListener("click", (e) => {
      if (!e.isTrusted || !tools.selection(settings) || !urlAllowedOnPage()) return;
      e.preventDefault();
      e.stopPropagation();
      openPopover({
        selectionText: currentSelection,
        rect: currentRect,
        range: currentRange,
        pageTitle: document.title || "",
        pageUrl: location.href,
      });
    });

    popoverEl = document.createElement("div");
    popoverEl.className = "popover";
    popoverEl.hidden = true;
    popoverEl.setAttribute("role", "dialog");
    popoverEl.setAttribute("aria-label", msg("popoverTitle"));
    popoverEl.setAttribute("data-persona-role", "comment-popover");
    popoverEl.innerHTML = `
      <div class="popover-header">
        <div class="brand">${MARK_SVG}<span class="popover-title-text"></span></div>
        <div class="header-actions">
          <button type="button" class="pick-element-btn persona-crosshair" title="" aria-label=""></button>
          <button type="button" class="site-disable-btn" title="" aria-label="">⊘</button>
          <button type="button" class="close-btn" aria-label="">×</button>
        </div>
      </div>
      <div class="popover-body">
        <div class="quote-box">
          <div class="quote-title"></div>
          <div class="quote-text"></div>
        </div>
        <textarea class="comment-input" rows="3"></textarea>
        <div class="send-destination"></div>
        <div class="error-box" role="alert" hidden></div>
        <div class="popover-footer">
          <span class="shortcut-hint"></span>
          <div class="actions">
            <button type="button" class="btn btn-secondary cancel-btn"></button>
            <button type="button" class="btn btn-secondary draft-btn"></button>
            <button type="button" class="btn btn-primary send-btn"></button>
          </div>
        </div>
      </div>
    `;

    popoverEl.querySelector(".popover-title-text").textContent = msg("popoverTitle");
    const closeBtn = popoverEl.querySelector(".close-btn");
    closeBtn.setAttribute("aria-label", msg("popoverClose"));
    const disableSiteBtn = popoverEl.querySelector(".site-disable-btn");
    disableSiteBtn.setAttribute("aria-label", msg("popoverDisableSite"));
    disableSiteBtn.title = msg("popoverDisableSite");
    const pickElementBtn = popoverEl.querySelector(".pick-element-btn");
    pickElementBtn.hidden = !annotationAllowedOnPage();
    pickElementBtn.setAttribute("aria-label", msg("popoverPickElement", "Pick an element"));
    pickElementBtn.title = msg("popoverPickElement", "Pick an element");
    quoteTitleEl = popoverEl.querySelector(".quote-title");
    quoteTextEl = popoverEl.querySelector(".quote-text");
    commentInput = popoverEl.querySelector(".comment-input");
    commentInput.placeholder = msg("popoverPlaceholder");
    errorBox = popoverEl.querySelector(".error-box");
    popoverEl.querySelector(".shortcut-hint").textContent = msg("popoverHintShortcut");
    cancelBtn = popoverEl.querySelector(".cancel-btn");
    cancelBtn.textContent = msg("popoverCancel");
    addDraftBtn = popoverEl.querySelector(".draft-btn");
    addDraftBtn.textContent = msg("draftAdd");
    addDraftBtn.addEventListener("click", (event) => {
      if (!event.isTrusted || quickSend.locked() || sending) return;
      const range = activeRange;
      const selection = currentSelection;
      const live = () => range?.commonAncestorContainer.isConnected && range.toString().trim() === selection;
      const error = drafts.add({ kind: "selection", selection, comment: commentInput.value }, {
        rect: () => live() ? range.getBoundingClientRect() : null,
        visit: () => { if (live()) range.startContainer.parentElement?.scrollIntoView({ block: "nearest" }); },
      });
      if (!error) closePopover();
      else { errorBox.textContent = error; errorBox.hidden = false; }
    });
    sendBtn = popoverEl.querySelector(".send-btn");
    sendBtn.textContent = msg("popoverSend");

    closeBtn.addEventListener("click", () => {
      if (!sending) closePopover();
    });
    disableSiteBtn.addEventListener("click", () => {
      void disableCurrentSite(disableSiteBtn);
    });
    popoverEl.querySelector(".pick-element-btn").addEventListener("click", (e) => {
      if (!e.isTrusted || !annotationAllowedOnPage()) return;
      e.preventDefault();
      e.stopPropagation();
      closePopover();
      startAnnotationFromPage();
    });
    cancelBtn.addEventListener("click", () => {
      if (!sending) closePopover();
    });
    sendBtn.addEventListener("click", (event) => {
      if (event.isTrusted) void submitComment();
    });
    commentInput.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && !sending) {
        e.preventDefault();
        closePopover();
        return;
      }
      if (e.isTrusted && (e.metaKey || e.ctrlKey) && e.key === "Enter") {
        e.preventDefault();
        void submitComment();
      }
    });
    popoverEl.addEventListener("mousedown", (e) => {
      e.stopPropagation();
    });

    toastEl = document.createElement("div");
    toastEl.className = "toast";
    toastEl.hidden = true;
    toastEl.setAttribute("role", "status");
    toastEl.setAttribute("aria-live", "polite");
    toastEl.setAttribute("data-persona-role", "sent-toast");
    toastEl.innerHTML = `<span class="toast-dot"></span><span class="toast-label"></span>`;
    toastLabelEl = toastEl.querySelector(".toast-label");

    shadow.appendChild(floatingBtn);
    shadow.appendChild(popoverEl);
    shadow.appendChild(toastEl);
    (document.documentElement || document.body).appendChild(hostEl);
  }

  function hideFloatingButton() {
    if (floatingBtn) floatingBtn.hidden = true;
  }

  function closePopover() {
    if (popoverEl) popoverEl.hidden = true;
    if (errorBox) {
      errorBox.hidden = true;
      errorBox.textContent = "";
    }
    sending = false;
    quickSend = drafts.sender();
    targetControl?.dispose();
    targetControl = null;
    if (sendBtn) {
      sendBtn.disabled = false;
      sendBtn.textContent = msg("popoverSend");
    }
    if (cancelBtn) cancelBtn.disabled = false;
    if (commentInput) commentInput.disabled = false;
  }

  function showToast(text) {
    ensureUI();
    toastLabelEl.textContent = text;
    toastEl.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      if (toastEl) toastEl.hidden = true;
    }, 2800);
  }

  function getActiveSelectionSnapshot() {
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null;
    const text = sel.toString().trim();
    if (!text) return null;
    if (isEditableTarget(sel.anchorNode) || isEditableTarget(sel.focusNode)) return null;
    const range = sel.getRangeAt(0);
    const rect = range.getBoundingClientRect();
    if (!rect || (rect.width === 0 && rect.height === 0)) return null;
    return { text, rect, range: range.cloneRange() };
  }

  function openPopover({ selectionText, rect, range, pageTitle, pageUrl }) {
    ensureUI();
    hideFloatingButton();
    const cleanText = String(selectionText || "").trim();
    if (!cleanText) return;

    currentSelection = cleanText;
    currentPageTitle = String(pageTitle || document.title || "").trim();
    currentPageUrl = String(pageUrl || location.href || "").trim();
    quickSend = drafts.sender();
    activeRange = range;
    targetControl?.dispose();
    targetControl = drafts.destinationControl();
    popoverEl.querySelector(".send-destination").replaceChildren(targetControl.section);
    addDraftBtn.disabled = false;
    sending = false;

    quoteTitleEl.textContent = currentPageTitle || currentPageUrl;
    quoteTextEl.textContent = selectionPreview(cleanText);
    commentInput.value = "";
    commentInput.disabled = false;
    errorBox.hidden = true;
    errorBox.textContent = "";
    sendBtn.disabled = false;
    sendBtn.textContent = msg("popoverSend");
    cancelBtn.disabled = false;

    const anchorRect = rect || {
      left: Math.round((window.innerWidth || 1024) / 2),
      top: 80,
      bottom: 80,
      width: 0,
      height: 0,
    };
    const pos = clampPosition(anchorRect, POPOVER_WIDTH, POPOVER_EST_HEIGHT, 10);
    popoverEl.style.left = `${pos.left}px`;
    popoverEl.style.top = `${pos.top}px`;
    popoverEl.hidden = false;

    requestAnimationFrame(() => {
      commentInput.focus();
    });
  }

  async function disableCurrentSite(btn) {
    const pageUrl = currentPageUrl || location.href;
    if (btn) btn.disabled = true;
    try {
      const res = await new Promise((resolve) => {
        chrome.runtime.sendMessage({ type: contextMenu.disableSite.message, url: pageUrl }, (r) => {
          if (chrome.runtime.lastError) resolve({ ok: false });
          else resolve(r || { ok: false });
        });
      });
      if (res?.ok) {
        // Apply the block immediately while storage.onChanged refreshes all tabs.
        if (settings) {
          settings.urlRules = res.rulesText;
          settings.urlRulesMode = res.mode;
        }
        closePopover();
        hideFloatingButton();
        showToast(msg("toastSiteDisabled"));
      } else if (btn) {
        btn.disabled = false;
      }
    } catch {
      if (btn) btn.disabled = false;
    }
  }

  async function submitComment() {
    if (sending) return;
    const sender = quickSend;
    sending = true;
    errorBox.hidden = true;
    sendBtn.disabled = true;
    sendBtn.textContent = msg("popoverSending");
    cancelBtn.disabled = true;
    addDraftBtn.disabled = true;
    targetControl.setDisabled(true);
    commentInput.disabled = true;
    const response = await sender.send(() => ({ selection: currentSelection, comment: commentInput.value,
      title: currentPageTitle, url: currentPageUrl }), drafts.destination());
    if (sender !== quickSend) return;
    if (response?.ok) {
      closePopover();
      showToast(msg("popoverSentToast"));
      return;
    }
    sending = false;
    errorBox.textContent = response?.error || msg("errorSendUncertain");
    errorBox.hidden = false;
    sendBtn.disabled = false;
    sendBtn.textContent = msg("popoverRetry");
    cancelBtn.disabled = false;
    const locked = sender.locked();
    targetControl.setDisabled(locked);
    addDraftBtn.disabled = commentInput.disabled = locked;
    if (!sender.locked()) commentInput.focus();
  }

  // Detects a first-party Persona Web page independently of the configured hub
  // origin (the same hub can be opened via 127.0.0.1, a LAN IP or a domain while
  // the stored hubUrl is another). Signals mirror web/index.html + App.tsx.
  function detectPersonaPageSignals() {
    let personaMeta = false;
    let appShell = false;
    try {
      document.querySelectorAll('meta[name="apple-mobile-web-app-title"]').forEach((m) => {
        if ((m.getAttribute("content") || "").trim() === "Persona") personaMeta = true;
      });
      // Static index.html marker: <title>Persona</title> together with its manifest link.
      if (!personaMeta && (document.title || "").trim() === "Persona" &&
          document.querySelector('link[rel="manifest"][href*="manifest.webmanifest"]')) {
        personaMeta = true;
      }
      appShell = Boolean(document.querySelector("[data-app-shell]"));
    } catch {
      // DOM unavailable mid-teardown: treat as no signal.
    }
    return { personaMeta, appShell };
  }

  function urlAllowedOnPage(pageUrl = location.href) {
    const rules = globalThis.PersonaUrlRules;
    if (!settings || !rules?.resolveSelectionGate) {
      return false;
    }
    const signals = detectPersonaPageSignals();
    return rules.resolveSelectionGate({
      ready: true,
      url: pageUrl,
      mode: settings.urlRulesMode,
      rules: settings.urlRules,
      hubUrl: settings.hubUrl,
      personaMeta: signals.personaMeta,
      appShell: signals.appShell,
    });
  }

  function scheduleSelectionCheck() {
    if (!tools.selection(settings)) return;
    clearTimeout(selectionTimer);
    selectionTimer = setTimeout(() => {
      if (!tools.selection(settings) || !urlAllowedOnPage()) {
        hideFloatingButton();
        return;
      }
      if (popoverEl && !popoverEl.hidden) return;
      const snap = getActiveSelectionSnapshot();
      if (!snap) {
        hideFloatingButton();
        return;
      }
      ensureUI();
      currentSelection = snap.text;
      currentRect = snap.rect;
      currentRange = snap.range;
      const pos = clampPosition(snap.rect, BUTTON_WIDTH, BUTTON_HEIGHT, 8);
      floatingBtn.style.left = `${pos.left}px`;
      floatingBtn.style.top = `${pos.top}px`;
      floatingBtn.hidden = false;
    }, 60);
  }

  document.addEventListener("mouseup", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    scheduleSelectionCheck();
  });

  document.addEventListener("keyup", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    if (e.key === "Escape") {
      hideFloatingButton();
      if (popoverEl && !popoverEl.hidden && !sending) closePopover();
      return;
    }
    scheduleSelectionCheck();
  });

  document.addEventListener("mousedown", (e) => {
    if (hostEl && e.composedPath().includes(hostEl)) return;
    hideFloatingButton();
    if (popoverEl && !popoverEl.hidden && !sending) {
      closePopover();
    }
  });

  window.addEventListener("scroll", () => {
    hideFloatingButton();
  }, { passive: true });

  // Only the isolated extension scripts can announce a successful send.
  globalThis.__personaAnnotationSent = () => showToast(msg("popoverSentToast"));

  chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
    if (!message || typeof message.type !== "string") return false;

    if (message.type === shortcuts.annotate.message || message.type === popup.pickElementBtn.message) {
      const shortcutOff = message.type === shortcuts.annotate.message && !shortcuts.annotate.enabled(settings);
      sendResponse(shortcutOff ? { ok: false, reason: "disabled" } : startAnnotationFromPage());
      return false;
    }

    // The popup can request a single comment without enabling automatic page tools.
    const fromMenu = message.type === contextMenu.comment.message;
    if (!fromMenu && message.type !== popup.commentForm.message) return false;
    if (fromMenu && !tools.menus(settings)) {
      sendResponse({ ok: false, reason: "disabled" });
      return false;
    }
    if (!urlAllowedOnPage()) {
      sendResponse({ ok: false, reason: settings ? "url-blocked" : "unavailable" });
      return false;
    }
    const snap = getActiveSelectionSnapshot();
    const text = (fromMenu && message.selectionText?.trim()) || snap?.text;
    if (!text) {
      sendResponse({ ok: false, reason: "no-selection" });
      return false;
    }
    openPopover({
      selectionText: text,
      rect: snap?.rect || null,
      range: snap?.text === text ? snap?.range : null,
      pageTitle: message.pageTitle || document.title || "",
      pageUrl: message.pageUrl || location.href,
    });
    sendResponse({ ok: true });
    return false;
  });

  // The picker is independent of the text-selection button.
  function annotationGateState() {
    const annotateEnabled = tools.picker(settings);
    const urlAllowed = annotateEnabled && urlAllowedOnPage();
    return globalThis.PersonaAnnotationLogic.annotationGate({ annotateEnabled, urlAllowed });
  }

  function annotationAllowedOnPage() {
    return annotationGateState().allowed;
  }

  // Structured result so the popup can show an actionable error instead of
  // closing and leaving the user with nothing (notably a stale content script
  // after the extension was reloaded, where sendMessage hits lastError).
  function startAnnotationFromPage() {
    if (!settings) return { ok: false, reason: "unavailable" };
    const gate = annotationGateState();
    if (!gate.allowed) return { ok: false, blocked: true, reason: gate.reason };
    if (!globalThis.__personaStartAnnotation?.()) return { ok: false, reason: "unavailable" };
    return { ok: true };
  }

  let hotkeyBindings;
  function refreshCommandBindings() {
    try {
      chrome.runtime?.sendMessage?.({ type: "persona.getCommandBindings" }, (res) => {
        if (chrome.runtime?.lastError || !res?.ok || !Array.isArray(res.commands)) return;
        hotkeyBindings = globalThis.PersonaHotkeys.commandBindings(res.commands);
      });
    } catch { /* extension context gone */ }
  }

  // In-page chord fallback: chrome.commands may be unbound or undelivered in some
  // Chromium shells (Dia). background de-duplicates the toggle if both paths fire;
  // startAnnotation's `active` guard makes annotation idempotent.
  async function onInPageHotkey(e) {
    if (!e.isTrusted || !tools.shortcuts(settings)) return;
    const action = globalThis.PersonaHotkeys.resolveHotkeyAction(e, {
      bindings: hotkeyBindings,
    });
    if (!Object.hasOwn(shortcuts, action) || !shortcuts[action].enabled(settings) || !urlAllowedOnPage()) return;
    e.preventDefault();
    e.stopPropagation();
    if (action === "annotate") {
      startAnnotationFromPage();
    } else if (action === "toggle") {
      // All tabs follow the same storage change, including this one.
      try {
        await chrome.runtime.sendMessage({ type: shortcuts.toggle.message });
      } catch { /* The extension was reloaded while this tab stayed open. */ }
    }
  }

  // The worker projects storage.js preferences without credentials. A newer
  // change must win even if the initial request is still in flight.
  let settingsVersion = 0;
  function refreshSettings() {
    const version = ++settingsVersion;
    settings = null;
    chrome.runtime.sendMessage({ type: "persona.getSettings" }, (res) => {
      if (version !== settingsVersion) return;
      // A cached worker from before the menu preference reports true even
      // for unset options. Only trust a reply with the new preference.
      settings = !chrome.runtime.lastError && typeof res?.contextMenusEnabled === "boolean" ? res : null;

      if (!tools.selection(settings) || !urlAllowedOnPage()) hideFloatingButton();
      const allowPicker = annotationAllowedOnPage();
      if (popoverEl) popoverEl.querySelector(".pick-element-btn").hidden = !allowPicker;
      if (!allowPicker) globalThis.__personaStopAnnotation?.();
      if (tools.shortcuts(settings)) {
        refreshCommandBindings();
        document.addEventListener("keydown", onInPageHotkey, true);
      } else {
        document.removeEventListener("keydown", onInPageHotkey, true);
      }
    });
  }

  chrome.storage.onChanged.addListener((_changes, area) => {
    if (area === "local") refreshSettings();
  });
  refreshSettings();
})();
