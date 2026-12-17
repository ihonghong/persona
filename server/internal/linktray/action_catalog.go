package linktray

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// action_catalog.go is the one declaration of the Windows Link user actions. The embedded WebView2 panel projects it as
// View.Actions (model.go Build) and the native Win32 context menu projects the same records as menuRows. Neither
// surface keeps its own action list, so a label, availability or switch state cannot drift between them. The Win32
// rendering of menuRows is in tray_panel_windows.go; everything here is platform-independent so the projection is
// tested on Linux without a GUI.

// Native-menu section order. The panel does not use groups: it lays the same actions out as rows and tools. Plain
// untyped constants keep the package's named-primitive baseline unchanged.
const (
	menuGroupConnect = iota // open the panel, redial, pair, rename
	menuGroupRecover        // install/restart the service, open the logs
	menuGroupSystem         // sign-in autostart and quit
)

// menuGroupOf says where an action sits in the native menu. It is presentation metadata only: the label and the
// availability come from the catalog action itself.
var menuGroupOf = map[string]int{
	ActPanel:     menuGroupConnect,
	ActReconnect: menuGroupConnect,
	ActPair:      menuGroupConnect,
	ActRename:    menuGroupConnect,
	ActInstall:   menuGroupRecover,
	ActRestart:   menuGroupRecover,
	ActLogs:      menuGroupRecover,
	ActAutostart: menuGroupSystem,
	ActQuit:      menuGroupSystem,
}

// webRequiredActions are the actions whose UI is an embedded page rather than a native Host/shell operation. Without
// WebView2 they stay in the menu and show the fallback notice; the rest run straight from the native menu.
var webRequiredActions = map[string]bool{
	ActPanel:  true,
	ActPair:   true,
	ActRename: true,
}

// requiresWebView reports whether opening id needs the embedded browser. Reconnect, service install/restart, the log
// folder, autostart and quit are native and remain usable with no WebView2 runtime.
func requiresWebView(id string) bool { return webRequiredActions[id] }

// webViewFallbackText is the prompt when the WebView2 runtime itself is missing.
func webViewFallbackText(l i18n.Lang) string {
	return i18n.T(l, "link-tray.no_webview")
}

// webViewOpenFailedText is the prompt when the runtime is present but the embedded window or its initialization fails:
// it must not tell the user to install a runtime they already have.
func webViewOpenFailedText(l i18n.Lang) string {
	return i18n.T(l, "link-tray.webview_open_failed")
}

// catalogActions is the ordered action catalog for the panel: every Windows Link action in the order the panel draws
// it, with its localized words, icon and current availability. This is the single source the menu projection reads.
func catalogActions(l i18n.Lang, s Snapshot, look Look) []Action {
	var out []Action
	if s.Mode() != link.ModePassive {
		// Only a running persona-link with a pairing can redial.
		out = append(out, Action{ID: ActReconnect, Label: i18n.T(l, "link-tray.action_reconnect"), Icon: "refresh",
			Disabled: s.live() == nil || look == LookUnpaired})
	}
	pair := Action{ID: ActPair, Label: i18n.T(l, "link-tray.action_pair_change"), Icon: "link"}
	if look == LookUnpaired {
		pair.Label = i18n.T(l, "link-tray.action_pair_paste")
	}
	out = append(out, pair)
	if renamable(s) {
		out = append(out, Action{ID: ActRename, Label: i18n.T(l, "link-tray.action_rename"), Icon: "pencil"})
	}
	switch {
	case !s.Task.Installed:
		out = append(out, Action{ID: ActInstall, Label: i18n.T(l, "link-tray.action_install"), Icon: "download"})
	case look == LookDown || look == LookNodeMissing:
		out = append(out, Action{ID: ActRestart, Label: i18n.T(l, "link-tray.action_restart"), Icon: "restart"})
	}
	on := s.Autostart
	out = append(out,
		Action{ID: ActLogs, Label: i18n.T(l, "link-tray.action_logs"), Icon: "folder"},
		Action{ID: ActAutostart, Label: i18n.T(l, "link-tray.action_autostart"), Icon: "sign_in", Checked: &on},
		Action{ID: ActQuit, Label: i18n.T(l, "link-tray.action_quit"), Icon: "power", Hint: i18n.T(l, "link-tray.quit_hint")})
	return out
}

// One row of the native menu model, as plain untyped constants (no new named primitive).
const (
	menuHeader    = iota // the grayed "Persona Link · state" title
	menuSeparator        // a native divider
	menuAction           // a clickable action
)

// menuRow is a platform-independent projection of one native menu row. The Windows renderer turns it into an
// AppendMenuW item; tests assert the model without Win32.
type menuRow struct {
	Kind     int
	ID       string
	Label    string
	Disabled bool
	Checked  bool
}

// menuModel projects the single catalog into the native right-click menu: the state header, the menu-only "open
// panel" action, then every catalog action in catalog order, grouped with separators. The action records are the same
// values View.Actions carries, so the two surfaces cannot disagree.
func menuModel(l i18n.Lang, s Snapshot) []menuRow {
	look := LookOf(s)
	actions := catalogActions(l, s, look)
	rows := []menuRow{{Kind: menuHeader, Label: "Persona Link · " + pill(l, look)}, {Kind: menuSeparator}}

	addAction := func(a Action) {
		rows = append(rows, menuRow{Kind: menuAction, ID: a.ID, Label: a.Label, Disabled: a.Disabled,
			Checked: a.Checked != nil && *a.Checked})
	}

	// The panel is already open when its own actions render; the menu needs the entry that opens it.
	lastGroup := menuGroupOf[ActPanel]
	rows = append(rows, menuRow{Kind: menuAction, ID: ActPanel, Label: i18n.T(l, "link-tray.action_panel")})
	for _, a := range actions {
		group := menuGroupOf[a.ID]
		if group != lastGroup {
			rows = append(rows, menuRow{Kind: menuSeparator})
			lastGroup = group
		}
		addAction(a)
	}
	return rows
}

// menuConsistencyProblems checks that the panel catalog and the native menu model describe the same actions. It
// returns one problem per drift; an empty slice means the projections agree. The positive test asserts the real
// projection is clean across states and languages; the negative tests mutate one side and assert this catches it.
func menuConsistencyProblems(actions []Action, rows []menuRow) []string {
	var problems []string
	byID := map[string]menuRow{}
	for _, r := range rows {
		if r.Kind != menuAction {
			continue
		}
		if _, dup := byID[r.ID]; dup {
			problems = append(problems, "duplicate menu action "+r.ID)
		}
		byID[r.ID] = r
	}
	catalogIDs := map[string]bool{}
	for _, a := range actions {
		catalogIDs[a.ID] = true
		r, ok := byID[a.ID]
		if !ok {
			problems = append(problems, "menu missing catalog action "+a.ID)
			continue
		}
		if r.Label != a.Label {
			problems = append(problems, a.ID+": menu label differs from the catalog")
		}
		if r.Disabled != a.Disabled {
			problems = append(problems, a.ID+": menu disabled state differs from the catalog")
		}
		wantChecked := a.Checked != nil && *a.Checked
		if r.Checked != wantChecked {
			problems = append(problems, a.ID+": menu checked state differs from the catalog")
		}
	}
	for id := range byID {
		if id != ActPanel && !catalogIDs[id] {
			problems = append(problems, "menu has action "+id+" absent from the catalog")
		}
	}
	return problems
}
