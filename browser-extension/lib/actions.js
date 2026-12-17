// Shared by the module worker, popup and classic scripts in the isolated page world.
// Only storage.js supplies preferences. A popup comment needs no automatic page tool.
(() => {
  const tools = {
    selection: state => state?.showSelectionButton === true,
    picker: state => state?.annotateEnabled === true,
    shortcuts: state => state?.inPageHotkeys === true,
    menus: state => state?.contextMenusEnabled === true,
  };

  // Manifest commands reserve no keys. Only opted-in pages use these fallback
  // keys with Shift and the platform modifier. Chromium reserves Shift+A.
  const shortcuts = {
    annotate: {
      command: "annotate-page", key: "e", label: "shortcut-annotate-keys",
      message: "persona.startAnnotation",
      enabled: state => tools.shortcuts(state) && tools.picker(state),
    },
    toggle: {
      command: "toggle-persona", key: "p", label: "shortcut-toggle-keys",
      message: "persona.toggleEnabled", enabled: tools.shortcuts,
    },
  };

  const contextMenu = {
    comment: {
      id: "persona-comment-selection", title: "contextMenuSend", contexts: ["selection"],
      message: "persona.openPopover",
    },
    disableSite: {
      id: "persona-disable-site", title: "contextMenuDisableSite", contexts: ["page", "selection", "action"],
      message: "persona.disableOnSite",
    },
  };

  // Submit buttons are native controls. The form owns each submit listener.
  const popup = {
    connectForm: { elementId: "connect-form", event: "submit" },
    connectBtn: { elementId: "connect-btn" },
    webAuthSetupBtn: { elementId: "web-auth-setup-btn", event: "click" },
    confirmForm: { elementId: "confirm-form", event: "submit" },
    confirmBtn: { elementId: "confirm-btn" },
    qrWebAuthBtn: { elementId: "qr-web-auth-btn", event: "click" },
    qrBackBtn: { elementId: "qr-back-btn", event: "click" },
    qrRefreshBtn: { elementId: "qr-refresh-btn", event: "click" },
    commentForm: { elementId: "comment-selection-form", event: "submit", message: "persona.commentSelection" },
    pickElementBtn: { elementId: "pick-element-btn", event: "click", message: "persona.startAnnotationFromPopup" },
    pickElementRetry: { elementId: "pick-element-retry", event: "click" },
    openPersonaBtn: { elementId: "open-persona-btn", event: "click" },
    shortcutsSettingsBtn: { elementId: "shortcuts-settings-btn", event: "click" },
    signOutBtn: { elementId: "signout-btn", event: "click" },
    signOutCancelBtn: { elementId: "signout-cancel-btn", event: "click" },
    signOutYesBtn: { elementId: "signout-yes-btn", event: "click" },
    toggleSelectionBtn: { elementId: "toggle-selection-btn", event: "change" },
    toggleContextMenus: { elementId: "toggle-context-menus", event: "change" },
    toggleAnnotateBtn: { elementId: "toggle-annotate-btn", event: "change" },
    toggleInPageHotkeys: { elementId: "toggle-inpage-hotkeys", event: "change" },
    urlRuleCurrentSiteBtn: { elementId: "url-rule-current-site", event: "click" },
  };

  globalThis.PersonaActions = { tools, shortcuts, contextMenu, popup };
})();
