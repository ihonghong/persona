package herdr

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// Starting sessions in the Herdr app (#2532, docs/integrations/herdr-core.md "herdr-core host"). A new terminal opens the
// way the app opens one — the machine's shell, kept, with the app's terminal identity and labels — and goes into the
// app's layout document as a tab of its own, so the app shows it like a tab the user opened. The document is the app's:
// the node edits it as typed nodes, only adding a space or a tab and renaming, so whatever else the app keeps there is
// written back as it was (unknown keys are held as raw JSON), and writes it only at the version it read (doc.set),
// redoing the change after a conflict. A document the node does not recognize, or none (the app never ran on this
// core), is never written: the terminal then starts unplaced, grouped by its directory like one `hc run` started.

// herdrSeenLabel is the turn the app last showed of a terminal; a new one has shown none.
const herdrSeenLabel = "herdr.seen"

// hcAppTerminalEnv is the terminal identity the Herdr app gives the shells it opens (its viewer is Ghostty's).
var hcAppTerminalEnv = map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor", "TERM_PROGRAM": "ghostty"}

// ShellEnv is what a new terminal's shell gets: hcAppTerminalEnv, with env ("KEY=VALUE", what a start's tab is opened
// with: host.EnvLauncher) added. terminal.run takes env on every herdr-core, so nothing is probed; the app's own
// variables are never replaced.
func ShellEnv(env []string) map[string]string {
	if len(env) == 0 {
		return hcAppTerminalEnv
	}
	out := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	maps.Copy(out, hcAppTerminalEnv)
	return out
}

// shellEnv is the in-package name for ShellEnv.
func shellEnv(env []string) map[string]string { return ShellEnv(env) }

// layoutTries bounds one change of the layout document: each conflict (the app wrote it meanwhile) reads it again.
const layoutTries = 4

// errUnknownLayout: there is no layout document, or not one in the form the node edits.
var errUnknownLayout = fmt.Errorf("%w: Herdr App 的布局不是 Persona 认识的格式，没有改动", host.ErrUnsupported)

// errHerdrCoreDirSpace: a terminal the app does not place (started with hc run) is grouped by its directory, which has
// no name to change.
var errHerdrCoreDirSpace = fmt.Errorf("%w: 这些终端不在 Herdr App 的空间里（按目录归组），不能改名", host.ErrUnsupported)

// layoutDoc is the app's layout document. The modeled keys are strongly typed; every other top-level key is kept as
// raw JSON and written back verbatim.
type layoutDoc struct {
	Spaces []*layoutSpace `json:"spaces"`
	rest   map[string]json.RawMessage
}

// layoutSpace is one app space: its id, optional name/folder and tabs.
type layoutSpace struct {
	ID     string          `json:"id"`
	Name   json.RawMessage `json:"name"`
	Folder json.RawMessage `json:"folder"`
	Tabs   []*layoutTab    `json:"tabs"`
	rest   map[string]json.RawMessage
}

// layoutTab is one app tab: its id, optional name and an opaque root tree the node never edits in place.
type layoutTab struct {
	ID   string          `json:"id"`
	Name json.RawMessage `json:"name"`
	Root json.RawMessage `json:"root"`
	rest map[string]json.RawMessage
}

// layoutRoot is the row/column tree root a new tab is shaped with.
type layoutRoot struct {
	ID       string        `json:"id"`
	Type     string        `json:"type"`
	Children []layoutBlock `json:"children"`
}

// layoutBlock is a block in the root tree naming one terminal.
type layoutBlock struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Content layoutTerminal `json:"content"`
}

// layoutTerminal is the block content that names the terminal address.
type layoutTerminal struct {
	Terminal string `json:"terminal"`
}

// appLayout is a parsed layout document plus its modeled spaces.
type appLayout struct {
	doc *layoutDoc
}

var (
	layoutDocKnown   = map[string]bool{"spaces": true}
	layoutSpaceKnown = map[string]bool{"id": true, "name": true, "folder": true, "tabs": true}
	layoutTabKnown   = map[string]bool{"id": true, "name": true, "root": true}
)

// parseAppLayout decodes the document, keeping numbers as raw JSON (a split's weights), and checks the parts the node
// edits: errUnknownLayout when it is missing or anything there is not as expected.
func parseAppLayout(raw json.RawMessage) (*appLayout, error) {
	if len(raw) == 0 {
		return nil, errUnknownLayout
	}
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&top) != nil {
		return nil, errUnknownLayout
	}
	spacesRaw, ok := top["spaces"]
	if !ok || !jsonIsArray(spacesRaw) {
		return nil, errUnknownLayout
	}
	var spaceRaws []json.RawMessage
	if err := json.Unmarshal(spacesRaw, &spaceRaws); err != nil {
		return nil, errUnknownLayout
	}
	spaces := make([]*layoutSpace, 0, len(spaceRaws))
	for _, sr := range spaceRaws {
		s, err := parseLayoutSpace(sr)
		if err != nil {
			return nil, err
		}
		spaces = append(spaces, s)
	}
	doc := &layoutDoc{Spaces: spaces, rest: copyRest(top, layoutDocKnown)}
	return &appLayout{doc: doc}, nil
}

func parseLayoutSpace(raw json.RawMessage) (*layoutSpace, error) {
	if !jsonIsObject(raw) {
		return nil, errUnknownLayout
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errUnknownLayout
	}
	id, ok := layoutNonEmptyString(m["id"])
	if !ok || !layoutIsOptString(m["name"]) || !layoutIsOptString(m["folder"]) {
		return nil, errUnknownLayout
	}
	tabsRaw, ok := m["tabs"]
	if !ok || !jsonIsArray(tabsRaw) {
		return nil, errUnknownLayout
	}
	var tabRaws []json.RawMessage
	if err := json.Unmarshal(tabsRaw, &tabRaws); err != nil {
		return nil, errUnknownLayout
	}
	tabs := make([]*layoutTab, 0, len(tabRaws))
	for _, tr := range tabRaws {
		t, err := parseLayoutTab(tr)
		if err != nil {
			return nil, err
		}
		tabs = append(tabs, t)
	}
	return &layoutSpace{ID: id, Name: m["name"], Folder: m["folder"], Tabs: tabs, rest: copyRest(m, layoutSpaceKnown)}, nil
}

func parseLayoutTab(raw json.RawMessage) (*layoutTab, error) {
	if !jsonIsObject(raw) {
		return nil, errUnknownLayout
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errUnknownLayout
	}
	id, ok := layoutNonEmptyString(m["id"])
	if !ok || !layoutIsOptString(m["name"]) {
		return nil, errUnknownLayout
	}
	root, hasRoot := m["root"]
	if !hasRoot || !jsonIsObject(root) {
		return nil, errUnknownLayout
	}
	return &layoutTab{ID: id, Name: m["name"], Root: root, rest: copyRest(m, layoutTabKnown)}, nil
}

func copyRest(m map[string]json.RawMessage, known map[string]bool) map[string]json.RawMessage {
	rest := map[string]json.RawMessage{}
	for k, v := range m {
		if !known[k] {
			rest[k] = v
		}
	}
	return rest
}

func jsonIsObject(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '{'
}

func jsonIsArray(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '['
}

// layoutNonEmptyString reports raw as a non-empty JSON string.
func layoutNonEmptyString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || s == "" {
		return "", false
	}
	return s, true
}

// layoutIsOptString reports raw as absent, JSON null or a string.
func layoutIsOptString(raw json.RawMessage) bool {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return true
	}
	var s string
	return json.Unmarshal(raw, &s) == nil
}

// layoutString reads an optional JSON string, "" for null/absent/non-string.
func layoutString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func rawString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// MarshalJSON writes the modeled keys plus the verbatim unknown keys.
func (d *layoutDoc) MarshalJSON() ([]byte, error) {
	m := map[string]json.RawMessage{}
	for k, v := range d.rest {
		m[k] = v
	}
	spaces, err := json.Marshal(d.Spaces)
	if err != nil {
		return nil, err
	}
	m["spaces"] = spaces
	return json.Marshal(m)
}

func (s *layoutSpace) MarshalJSON() ([]byte, error) {
	m := map[string]json.RawMessage{}
	for k, v := range s.rest {
		m[k] = v
	}
	m["id"] = rawString(s.ID)
	if len(s.Name) > 0 {
		m["name"] = s.Name
	}
	if len(s.Folder) > 0 {
		m["folder"] = s.Folder
	}
	tabs, err := json.Marshal(s.Tabs)
	if err != nil {
		return nil, err
	}
	m["tabs"] = tabs
	return json.Marshal(m)
}

func (t *layoutTab) MarshalJSON() ([]byte, error) {
	m := map[string]json.RawMessage{}
	for k, v := range t.rest {
		m[k] = v
	}
	m["id"] = rawString(t.ID)
	if len(t.Name) > 0 {
		m["name"] = t.Name
	}
	if len(t.Root) > 0 {
		m["root"] = t.Root
	}
	return json.Marshal(m)
}

// value is the document to write back.
func (l *appLayout) value() any { return l.doc }

func (l *appLayout) space(id string) *layoutSpace {
	for _, s := range l.doc.Spaces {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// folderSpace finds the app space for this directory regardless of its displayed name.
func (l *appLayout) folderSpace(cwd string) *layoutSpace {
	for _, s := range l.doc.Spaces {
		if folder := layoutString(s.Folder); folder != "" && filepath.Clean(folder) == filepath.Clean(cwd) {
			return s
		}
	}
	return nil
}

func (l *appLayout) tab(id string) *layoutTab {
	for _, s := range l.doc.Spaces {
		for _, t := range s.Tabs {
			if t.ID == id {
				return t
			}
		}
	}
	return nil
}

// addSpace appends a space for folder, as the app makes one for a folder: no name of its own unless given one.
func (l *appLayout) addSpace(id, folder, name string) *layoutSpace {
	s := &layoutSpace{ID: id, Name: rawString(name), Folder: rawString(folder), Tabs: []*layoutTab{}}
	l.doc.Spaces = append(l.doc.Spaces, s)
	return s
}

// addTab appends a tab holding one block with the terminal, shaped as the app's own (the root row shares the tab's id).
func addTab(space *layoutSpace, id, block, name, terminal string) {
	root := layoutRoot{ID: id, Type: "row", Children: []layoutBlock{{
		ID: block, Type: "block", Content: layoutTerminal{Terminal: terminal},
	}}}
	rootRaw, _ := json.Marshal(root)
	tab := &layoutTab{ID: id, Name: rawString(name), Root: rootRaw}
	space.Tabs = append(space.Tabs, tab)
}

// spaceTitle is what the app shows for a space: its name, else its folder's.
func spaceTitle(space *layoutSpace) string {
	return firstOf(layoutString(space.Name), filepath.Base(layoutString(space.Folder)))
}

// layoutID is a new id in the app's form: its kind's prefix and 32 hex digits.
func layoutID(prefix string) string { return prefix + strings.ReplaceAll(newUUID(), "-", "") }

// newUUID is the node's crypto/rand UUID v4 implementation, copied so the
// layout ids keep the exact same form.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// editLayout reads the layout document, applies change and writes it at the version read; after a conflict it does
// it again on the new document, so change must work from what it is given.
func (h *CoreHost) editLayout(ctx context.Context, change func(*appLayout) error) error {
	for try := 1; ; try++ {
		raw, version, err := h.c.DocRaw(ctx, herdrAppDoc)
		if err != nil {
			return hcErr(err)
		}
		l, err := parseAppLayout(raw)
		if err != nil {
			return err
		}
		if err := change(l); err != nil {
			return err
		}
		err = h.c.DocSet(ctx, herdrAppDoc, l.value(), version)
		if !herdrcore.IsKind(err, "conflict") || try == layoutTries {
			return hcErr(err)
		}
	}
}

func (h *CoreHost) CreateSpace(ctx context.Context, cwd, label string) (*host.Created, error) {
	return h.CreateSpaceEnv(ctx, cwd, label, nil)
}

func (h *CoreHost) CreateSlot(ctx context.Context, space, cwd, label string) (*host.Created, error) {
	return h.CreateSlotEnv(ctx, space, cwd, label, nil)
}

// CreateSpaceEnv is CreateSpace whose shell starts with env added (host.EnvLauncher: terminal.run's env, shellEnv).
func (h *CoreHost) CreateSpaceEnv(ctx context.Context, cwd, label string, env []string) (*host.Created, error) {
	return h.createTerminal(ctx, "", cwd, label, "", env)
}

// CreateSlotEnv is CreateSlot whose shell starts with env added (host.EnvLauncher: terminal.run's env, shellEnv).
func (h *CoreHost) CreateSlotEnv(ctx context.Context, space, cwd, label string, env []string) (*host.Created, error) {
	return h.createTerminal(ctx, space, cwd, "", label, env)
}

// createTerminal opens a shell in cwd as a new tab named tabName of the app's space. An automatic or directory-group
// start reuses the space for cwd, else adds one named spaceName unless that is its folder's name. Nothing is typed. A
// terminal the layout document did not take is ended, not left running where the app does not show it. The shell
// starts with env added (shellEnv).
func (h *CoreHost) createTerminal(ctx context.Context, space, cwd, spaceName, tabName string, env []string) (*host.Created, error) {
	inSpace := space != "" && !strings.HasPrefix(space, dirSpace)
	raw, _, err := h.c.DocRaw(ctx, herdrAppDoc)
	if err != nil {
		return nil, hcErr(err)
	}
	l, err := parseAppLayout(raw)
	if err != nil {
		if inSpace {
			return nil, host.Mark(fmt.Errorf("herdr-core: cannot resolve app space %s: %w", space, err), host.ErrNotDelivered)
		}
		return h.createUnplaced(ctx, cwd, env)
	}
	if spaceName == filepath.Base(cwd) {
		spaceName = ""
	}
	newSpaceID := layoutID("sp")
	chooseSpace := func(l *appLayout) (*layoutSpace, error) {
		if inSpace {
			if s := l.space(space); s != nil {
				return s, nil
			}
			return nil, errNoAppSpace(space)
		}
		if s := l.folderSpace(cwd); s != nil {
			return s, nil
		}
		return l.addSpace(newSpaceID, cwd, spaceName), nil
	}
	s, err := chooseSpace(l)
	if err != nil {
		return nil, err
	}
	spaceID := s.ID
	tabID, block := layoutID("tb"), layoutID("p")
	where := func(s *layoutSpace) string {
		return spaceTitle(s) + " / " + firstOf(tabName, strconv.Itoa(len(s.Tabs)+1))
	}
	labels := map[string]string{
		herdrSpaceLabel: spaceID, herdrTabLabel: tabID, herdrSeenLabel: "0",
		herdrWhereLabel: where(s),
	}
	t, err := h.openShell(ctx, cwd, labels, env)
	if err != nil {
		return nil, hcErr(err)
	}
	err = h.editLayout(ctx, func(l *appLayout) error {
		s, err := chooseSpace(l)
		if err != nil {
			return err
		}
		spaceID = s.ID
		if labels[herdrSpaceLabel] != spaceID || labels[herdrWhereLabel] != where(s) {
			labels[herdrSpaceLabel], labels[herdrWhereLabel] = spaceID, where(s)
			if err := h.c.Label(ctx, t.Address, map[string]string{
				herdrSpaceLabel: spaceID, herdrWhereLabel: labels[herdrWhereLabel],
			}); err != nil {
				return hcErr(err)
			}
		}
		addTab(s, tabID, block, tabName, t.Address)
		return nil
	})
	if err != nil {
		return nil, h.failedTerminal(ctx, t, fmt.Errorf("herdr-core: add the new terminal to the Herdr app: %w", err))
	}
	return &host.Created{SpaceID: spaceID, SlotID: tabID, Pane: host.PaneRef{Kind: host.HerdrCore, ID: t.Address}, Shell: t.Argv[0]}, nil
}

// createUnplaced opens the shell outside the app's layout, in the directory group of an `hc run` terminal.
func (h *CoreHost) createUnplaced(ctx context.Context, cwd string, env []string) (*host.Created, error) {
	t, err := h.openShell(ctx, cwd, nil, env)
	if err != nil {
		return nil, hcErr(err)
	}
	return &host.Created{SpaceID: dirSpace + t.Cwd, Pane: host.PaneRef{Kind: host.HerdrCore, ID: t.Address}, Shell: t.Argv[0]}, nil
}

// openShell starts a prepared Windows program, or records the core's actual shell, which can differ from the node's login shell. An unknown program
// cannot safely select command syntax, even if a later terminal.get happens to show a shell in front. The shell gets
// the app's terminal identity and env (for a start's tab, startShellEnv: shellEnv).
func (h *CoreHost) openShell(ctx context.Context, cwd string, labels map[string]string, env []string) (*herdrcore.Terminal, error) {
	opts := herdrcore.RunOpts{Cwd: cwd, Env: shellEnv(env), Keep: true, NoParent: true, Labels: labels}
	program := CoreProgramFromContext(ctx)
	if runtime.GOOS == "windows" && program == nil {
		if h.windowsLoginShell == nil {
			return nil, host.Mark(errors.New("windows login shell is not configured"), host.ErrNotDelivered)
		}
		ps, err := h.windowsLoginShell()
		if err != nil {
			return nil, host.Mark(err, host.ErrNotDelivered)
		}
		opts.Argv = []string{ps, "-NoLogo"}
	}
	if program != nil {
		opts.Argv, opts.Keep = program.opts.Argv, false
		if program.opts.Cwd != "" {
			opts.Cwd = program.opts.Cwd
		}
		opts.Env = maps.Clone(opts.Env)
		maps.Copy(opts.Env, program.opts.Env)
		// For a native start, terminal.run dispatches the agent before typeStart can run.
		if backend := localws.LaunchFrom(ctx); backend != nil {
			if err := backend.BeforeDispatch(program.expectedSessionID); err != nil {
				return nil, err
			}
		}
	}
	t, err := h.c.Run(ctx, opts)
	if err != nil {
		return nil, hcErr(err)
	}
	if len(t.Argv) == 0 || program == nil && !hcShell(t.Argv[0]) {
		err := host.Mark(fmt.Errorf("herdr-core: %s did not report its shell", t.Address), host.ErrNotDelivered)
		return nil, h.failedTerminal(ctx, t, err)
	}
	return t, nil
}

// failedTerminal closes an owned terminal after a failed start and preserves both the start and cleanup errors.
func (h *CoreHost) failedTerminal(ctx context.Context, t *herdrcore.Terminal, err error) error {
	if closeErr := h.Close(context.WithoutCancel(ctx), host.PaneRef{Kind: host.HerdrCore, ID: t.Address}, "", ""); closeErr != nil {
		return errors.Join(err, fmt.Errorf("herdr-core: cleanup of %s failed: %w", t.Address, closeErr))
	}
	return err
}

// errNoAppSpace: the space a start was to open in is not in the app any more; nothing was started in it.
func errNoAppSpace(space string) error {
	return host.Mark(fmt.Errorf("herdr-core: the Herdr app has no space %s", space), host.ErrNotDelivered)
}

// Run submits command to the shell in the pane (terminal.send: a paste, then enter). It is refused, with nothing
// typed, unless the shell is what runs there: anything else in front would take the command as its input.
func (h *CoreHost) Run(ctx context.Context, pane host.PaneRef, command string) error {
	t, err := h.get(ctx, pane.ID)
	if err != nil {
		return inputErr(err)
	}
	if t.State != "live" || t.Foreground == nil || !isShell(t.Foreground) {
		return host.Mark(fmt.Errorf("herdr-core: %s does not show its shell", pane.ID), host.ErrNotDelivered)
	}
	return inputErr(h.c.Send(ctx, pane.ID, command))
}

// NameAgent: herdr-core names a terminal only as it starts (terminal.run's name); the node keeps its own name for the
// agent.
func (h *CoreHost) NameAgent(context.Context, host.PaneRef, string) error { return nil }

// RenameSpace names the app's space in its layout document.
func (h *CoreHost) RenameSpace(ctx context.Context, space, name string) error {
	if strings.HasPrefix(space, dirSpace) {
		return errHerdrCoreDirSpace
	}
	return h.editLayout(ctx, func(l *appLayout) error {
		s := l.space(space)
		if s == nil {
			return fmt.Errorf("herdr-core: the Herdr app has no space %s", space)
		}
		s.Name = rawString(name)
		return nil
	})
}

// RenameSlot names the app's tab in its layout document.
func (h *CoreHost) RenameSlot(ctx context.Context, slot, name string) error {
	return h.editLayout(ctx, func(l *appLayout) error {
		t := l.tab(slot)
		if t == nil {
			return fmt.Errorf("herdr-core: the Herdr app has no tab %s", slot)
		}
		t.Name = rawString(name)
		return nil
	})
}
