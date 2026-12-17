package admissionline

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What the approval card says when assistant.admission is replaced: one line per line of the gate that changes, the
// old value and the new one in words. The card is all the user reads before allowing the change, so it names what each
// number bounds and on which computer, shows a value that is not set as the line it falls back to, and is not clipped.
// The setting itself stays under the card's "Show input". Time windows are summarized one per row, never as raw JSON.

// admissionLines are the resolved lines of one setting that do not depend on a name.
type admissionLines struct {
	gate, load, direction  CardSide
	swap                   CardSide
	memory, working        CardSide
	hubMemory, hubWorking  CardSide
	hubAsWorker            CardSide
	freeDisk               CardSide
	runtimeBusyWait        CardSide
	machines               map[string]assistantwire.MachineAdmission
	byDirection, byProject map[string]int
	groups                 map[string]models.LauncherGroup // by trimmed name
	hubMachine             string
	lang                   i18n.Lang
}

func resolveAdmissionLines(l i18n.Lang, cfg assistantwire.AdmissionSettings, hubMachine string) admissionLines {
	builtIn := func(value string) CardSide { return CardBuiltIn(l, value) }
	directionDefault := builtIn(i18n.T(l, "assistant-settings_tool.admission_unlimited"))
	if DefaultDirectionCap > 0 {
		directionDefault = builtIn(strconv.Itoa(DefaultDirectionCap))
	}
	v := admissionLines{
		gate:        builtIn(i18n.T(l, "assistant-settings_tool.on")),
		load:        CardLoadSide(cfg.LoadPerCore, builtIn(CardLoadText(DefaultLoadPerCore))),
		swap:        CardSwapSide(cfg.MaxSwapPercent, builtIn(CardSwapText(DefaultMaxSwapPercent))),
		direction:   CardCountSide(cfg.DirectionCap, directionDefault),
		memory:      CardBytesSide(cfg.MinMemoryBytes, CardBuiltInBytes(l, DefaultMinMemoryBytes)),
		working:     CardCountSide(cfg.MaxClaudeProcs, builtIn(strconv.Itoa(DefaultMaxClaudeProcs))),
		hubMemory:   CardBytesSide(cfg.HubMinMemoryBytes, CardBuiltInBytes(l, DefaultHubMinMemoryBytes)),
		hubWorking:  CardCountSide(cfg.HubMaxClaudeProcs, builtIn(strconv.Itoa(DefaultHubMaxClaudeProcs))),
		freeDisk:    CardBytesSide(cfg.MinFreeDiskBytes, CardAbsent(i18n.T(l, "assistant-settings_tool.admission_disk_none"))),
		machines:    cfg.Machines,
		byDirection: cfg.DirectionCapByDirection,
		byProject:   cfg.DirectionCapByProject,
		groups:      map[string]models.LauncherGroup{},
		hubMachine:  hubMachine,
		lang:        l,
	}
	switch cfg.HubAsWorker {
	case proto.BoolTrue:
		v.hubAsWorker = CardOwn(i18n.T(l, "assistant-settings_tool.on"))
	case proto.BoolFalse:
		v.hubAsWorker = CardOwn(i18n.T(l, "assistant-settings_tool.off"))
	default:
		v.hubAsWorker = builtIn(i18n.T(l, "assistant-settings_tool.off"))
	}
	v.runtimeBusyWait = CardCountSide(cfg.RuntimeBusyMaxWaitMinutes, builtIn(strconv.Itoa(DefaultRuntimeBusyWaitMinutes)))
	if cfg.Enabled != nil {
		v.gate = CardOwn(i18n.T(l, "assistant-settings_tool.on"))
		if !*cfg.Enabled {
			v.gate = CardOwn(i18n.T(l, "assistant-settings_tool.off"))
		}
	}
	for _, g := range cfg.LauncherGroups {
		v.groups[strings.TrimSpace(g.Name)] = g
	}
	return v
}

// machine is one computer's four lines. A line its entry does not set follows limitsFor: the hub's computer takes the
// hub lines for memory and working Agents, every other computer the general ones, and load and swap are general
// everywhere.
func (v admissionLines) machine(id string) (memory, working, load, swap CardSide) {
	over := v.machines[id]
	memoryFrom, workingFrom := v.memory.AsGeneral(v.lang), v.working.AsGeneral(v.lang)
	if id == v.hubMachine && id != "" {
		memoryFrom, workingFrom = v.hubMemory.AsHub(v.lang), v.hubWorking.AsHub(v.lang)
	}
	return CardBytesSide(over.MinMemoryBytes, memoryFrom), CardCountSide(over.MaxClaudeProcs, workingFrom),
		CardLoadSide(over.LoadPerCore, v.load.AsGeneral(v.lang)),
		CardSwapSide(over.MaxSwapPercent, v.swap.AsGeneral(v.lang))
}

// machineDisk is one computer's free-disk line: its own (including an explicit 0 opt-out), or the line for every computer.
func (v admissionLines) machineDisk(id string) CardSide {
	if disk := v.machines[id].MinFreeDiskBytes; disk != nil && *disk == 0 {
		return CardOwnExact(i18n.T(v.lang, "assistant-settings_tool.admission_disk_exempt"), "0 B")
	}
	return CardBytesSide(v.machines[id].MinFreeDiskBytes, v.freeDisk.AsGeneral(v.lang))
}

// machineDedicated is one computer's dedicated capability list on the approval card.
func (v admissionLines) machineDedicated(id string) CardSide {
	tags := NormalizeDedicatedCapabilities(v.machines[id].DedicatedCapabilities)
	if len(tags) == 0 {
		return CardAbsent(i18n.T(v.lang, "assistant-settings_tool.admission_dedicated_none"))
	}
	shown, written := make([]string, 0, len(tags)), make([]string, 0, len(v.machines[id].DedicatedCapabilities))
	for _, tag := range tags {
		shown = append(shown, textfmt.OneLine(tag))
	}
	for _, raw := range v.machines[id].DedicatedCapabilities {
		written = append(written, strconv.Quote(raw))
	}
	return CardOwnExact(strings.Join(shown, ", "), strings.Join(written, ", "))
}

// projectCap is one project's own cap. A project the setting does not name takes the cap for every direction.
func (v admissionLines) projectCap(project string) CardSide {
	if cap, ok := v.byProject[project]; ok && cap > 0 {
		return CardOwn(strconv.Itoa(cap))
	}
	return v.direction.AsEveryDirection(v.lang)
}

// directionCap is one direction's own cap. A direction the setting does not name takes its task's project cap when the
// setting carries any (directionCap), so only without project caps is there one number to show for it.
func (v admissionLines) directionCap(direction string) CardSide {
	if cap, ok := v.byDirection[direction]; ok && cap > 0 {
		return CardOwn(strconv.Itoa(cap))
	}
	if len(v.byProject) > 0 {
		return CardAbsent(i18n.T(v.lang, "assistant-settings_tool.admission_own_none"))
	}
	return v.direction.AsEveryDirection(v.lang)
}

// group is one launcher group's cap, members and quota pool; a group the setting does not name has none of them.
func (v admissionLines) group(name string) (cap, launchers, pool CardSide) {
	none := CardAbsent(i18n.T(v.lang, "assistant-settings_tool.none"))
	g, ok := v.groups[name]
	if !ok {
		return none, none, none
	}
	// Two lists are told apart as the setting stores them, quoted, white space included, while the card writes each
	// name on one line.
	members, written := make([]string, 0, len(g.Launchers)), make([]string, 0, len(g.Launchers))
	for _, launcher := range g.Launchers {
		members = append(members, textfmt.OneLine(launcher))
		written = append(written, strconv.Quote(launcher))
	}
	cap = CardOwn(strconv.Itoa(g.Cap))
	launchers = CardOwnExact(strings.Join(members, ", "), strings.Join(written, ", "))
	pool = none
	if g.QuotaPool != nil {
		pool = CardOwn(i18n.T(v.lang, "assistant-settings_tool.admission_pool",
			i18n.Args{"source": i18n.Verbatim(g.QuotaPool.Source), "provider": g.QuotaPool.Provider}))
	}
	return cap, launchers, pool
}

// ChangeCard is the card's text in l for replacing before with after. hubMachine is the computer the hub lines apply
// to. Names are listed in sorted order: the card is rebuilt when it is answered and must read the same.
func ChangeCard(l i18n.Lang, before, after assistantwire.AdmissionSettings, hubMachine string) string {
	return NamedChangeCard(l, before, after, hubMachine, nil, nil, nil)
}

// NamedChangeCard uses display names while resolving limits against the original identifiers.
func NamedChangeCard(l i18n.Lang, before, after assistantwire.AdmissionSettings, hubMachine string, computers, directions, projects map[string]string) string {
	label := func(names map[string]string, id string) string {
		if name := names[id]; name != "" {
			return name
		}
		return id
	}
	was, now := resolveAdmissionLines(l, before, hubMachine), resolveAdmissionLines(l, after, hubMachine)
	var lines []string
	line := func(what string, was, now CardSide) {
		if was.Changed(now) {
			before, after := CardSidesShown(l, was, now)
			lines = append(lines, i18n.T(l, "assistant-settings_tool.admission_line",
				i18n.Args{"what": what, "before": before, "after": after}))
		}
	}
	both := func(a, b []string) []string {
		names := append(slices.Clone(a), b...)
		slices.Sort(names)
		return slices.Compact(names)
	}

	line(i18n.T(l, "assistant-settings_tool.admission_gate"), was.gate, now.gate)
	line(i18n.T(l, "assistant-settings_tool.admission_load"), was.load, now.load)
	line(i18n.T(l, "assistant-settings_tool.admission_swap"), was.swap, now.swap)
	line(i18n.T(l, "assistant-settings_tool.admission_memory"), was.memory, now.memory)
	line(i18n.T(l, "assistant-settings_tool.admission_working"), was.working, now.working)
	line(i18n.T(l, "assistant-settings_tool.admission_hub_memory"), was.hubMemory, now.hubMemory)
	line(i18n.T(l, "assistant-settings_tool.admission_hub_working"), was.hubWorking, now.hubWorking)
	line(i18n.T(l, "assistant-settings_tool.admission_hub_as_worker"), was.hubAsWorker, now.hubAsWorker)
	line(i18n.T(l, "assistant-settings_tool.admission_disk"), was.freeDisk, now.freeDisk)
	line(i18n.T(l, "assistant-settings_tool.admission_runtime_busy_wait"), was.runtimeBusyWait, now.runtimeBusyWait)
	for _, id := range both(slices.Collect(maps.Keys(was.machines)), slices.Collect(maps.Keys(now.machines))) {
		wasMemory, wasWorking, wasLoad, wasSwap := was.machine(id)
		nowMemory, nowWorking, nowLoad, nowSwap := now.machine(id)
		machine := i18n.Args{"machine": CardName(label(computers, id))}
		line(i18n.T(l, "assistant-settings_tool.admission_machine_memory", machine), wasMemory, nowMemory)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_working", machine), wasWorking, nowWorking)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_load", machine), wasLoad, nowLoad)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_swap", machine), wasSwap, nowSwap)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_disk", machine), was.machineDisk(id), now.machineDisk(id))
		line(i18n.T(l, "assistant-settings_tool.admission_machine_dedicated", machine), was.machineDedicated(id), now.machineDedicated(id))
	}
	windowLines(l, before, after, computers, &lines)
	line(i18n.T(l, "assistant-settings_tool.admission_direction"), was.direction, now.direction)
	for _, key := range both(slices.Collect(maps.Keys(was.byDirection)), slices.Collect(maps.Keys(now.byDirection))) {
		line(i18n.T(l, "assistant-settings_tool.admission_direction_named", i18n.Args{"name": CardName(label(directions, key))}),
			was.directionCap(key), now.directionCap(key))
	}
	for _, key := range both(slices.Collect(maps.Keys(was.byProject)), slices.Collect(maps.Keys(now.byProject))) {
		line(i18n.T(l, "assistant-settings_tool.admission_direction_project", i18n.Args{"name": CardName(label(projects, key))}),
			was.projectCap(key), now.projectCap(key))
	}
	for _, name := range both(slices.Collect(maps.Keys(was.groups)), slices.Collect(maps.Keys(now.groups))) {
		wasCap, wasLaunchers, wasPool := was.group(name)
		nowCap, nowLaunchers, nowPool := now.group(name)
		group := i18n.Args{"name": CardName(name)}
		line(i18n.T(l, "assistant-settings_tool.admission_group_cap", group), wasCap, nowCap)
		line(i18n.T(l, "assistant-settings_tool.admission_group_launchers", group), wasLaunchers, nowLaunchers)
		line(i18n.T(l, "assistant-settings_tool.admission_group_pool", group), wasPool, nowPool)
	}
	if len(lines) == 0 {
		lines = append(lines, i18n.T(l, "assistant-settings_tool.admission_same_lines"))
	}
	return i18n.T(l, "assistant-settings_tool.change_admission", i18n.Args{"lines": i18n.Verbatim(strings.Join(lines, "\n"))})
}

// windowLines adds one row per time window or time zone that changes, global first and then each computer in sorted
// order. A window is named by its name, else by its place in the list, so an unnamed list that only moves still reads
// as a change rather than as a removal and an addition.
func windowLines(l i18n.Lang, before, after assistantwire.AdmissionSettings, computers map[string]string, lines *[]string) {
	add := func(what string, was, now CardSide) {
		if was.Changed(now) {
			before, after := CardSidesShown(l, was, now)
			*lines = append(*lines, i18n.T(l, "assistant-settings_tool.admission_line",
				i18n.Args{"what": what, "before": before, "after": after}))
		}
	}
	none := CardAbsent(i18n.T(l, "assistant-settings_tool.admission_window_none"))
	timezoneSide := func(tz string) CardSide {
		if strings.TrimSpace(tz) == "" {
			return none
		}
		return CardOwn(tz)
	}
	wasWindows := map[string][]assistantwire.AdmissionWindow{"": before.Windows}
	nowWindows := map[string][]assistantwire.AdmissionWindow{"": after.Windows}
	wasTZ := map[string]string{"": before.Timezone}
	nowTZ := map[string]string{"": after.Timezone}
	for id, m := range before.Machines {
		wasWindows[id], wasTZ[id] = m.Windows, m.Timezone
	}
	for id, m := range after.Machines {
		nowWindows[id], nowTZ[id] = m.Windows, m.Timezone
	}
	ids := map[string]bool{}
	for id := range wasWindows {
		ids[id] = true
	}
	for id := range nowWindows {
		ids[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		name := computers[id]
		if name == "" {
			name = id
		}
		var tzWhat string
		if id == "" {
			tzWhat = i18n.T(l, "assistant-settings_tool.admission_timezone_global")
		} else {
			tzWhat = i18n.T(l, "assistant-settings_tool.admission_timezone_machine", i18n.Args{"machine": CardName(name)})
		}
		add(tzWhat, timezoneSide(wasTZ[id]), timezoneSide(nowTZ[id]))
		wasList, nowList := wasWindows[id], nowWindows[id]
		keys := map[string]bool{}
		for i := range wasList {
			keys[windowKey(&wasList[i], i)] = true
		}
		for i := range nowList {
			keys[windowKey(&nowList[i], i)] = true
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			wasWin, wasOK := findWindow(wasList, key)
			nowWin, nowOK := findWindow(nowList, key)
			what := i18n.T(l, "assistant-settings_tool.admission_window", i18n.Args{
				"window": CardName(key), "where": i18n.Verbatim(windowWhere(l, name))})
			wasSide, nowSide := none, none
			if wasOK {
				wasSide = CardOwn(windowText(l, &wasWin))
			}
			if nowOK {
				nowSide = CardOwn(windowText(l, &nowWin))
			}
			add(what, wasSide, nowSide)
		}
	}
}

func windowWhere(l i18n.Lang, id string) string {
	if id == "" {
		return i18n.T(l, "assistant-settings_tool.admission_window_every_computer")
	}
	return i18n.T(l, "assistant-settings_tool.admission_window_one_computer", i18n.Args{"machine": CardName(id)})
}

func windowKey(w *assistantwire.AdmissionWindow, i int) string {
	if name := strings.TrimSpace(w.Name); name != "" {
		return name
	}
	return fmt.Sprintf("#%d", i+1)
}

func findWindow(list []assistantwire.AdmissionWindow, key string) (assistantwire.AdmissionWindow, bool) {
	for i := range list {
		if windowKey(&list[i], i) == key {
			return list[i], true
		}
	}
	return assistantwire.AdmissionWindow{}, false
}

// dayKeys are the card's weekday names, ISO order (1 Monday through 7 Sunday).
var dayKeys = [...]string{
	"assistant-settings_tool.admission_day_1",
	"assistant-settings_tool.admission_day_2",
	"assistant-settings_tool.admission_day_3",
	"assistant-settings_tool.admission_day_4",
	"assistant-settings_tool.admission_day_5",
	"assistant-settings_tool.admission_day_6",
	"assistant-settings_tool.admission_day_7",
}

// windowText summarizes one window on one card row: its span, days, optional zone and the lines it overrides.
func windowText(l i18n.Lang, w *assistantwire.AdmissionWindow) string {
	days := i18n.T(l, "assistant-settings_tool.admission_window_every_day")
	if len(w.Days) > 0 {
		names := make([]string, 0, len(w.Days))
		for _, d := range w.Days {
			if d >= 1 && d <= 7 {
				names = append(names, i18n.T(l, dayKeys[d-1]))
			}
		}
		days = strings.Join(names, ", ")
	}
	var limits []string
	limit := func(key, value string) {
		if value != "" {
			limits = append(limits, i18n.T(l, key, i18n.Args{"value": i18n.Verbatim(value)}))
		}
	}
	if w.MinMemoryBytes != nil && *w.MinMemoryBytes > 0 {
		limit("assistant-settings_tool.admission_window_limit_memory", HumanBytes(*w.MinMemoryBytes))
	}
	if w.MaxClaudeProcs != nil && *w.MaxClaudeProcs > 0 {
		limit("assistant-settings_tool.admission_window_limit_working", strconv.Itoa(*w.MaxClaudeProcs))
	}
	if w.LoadPerCore != nil && *w.LoadPerCore > 0 {
		limit("assistant-settings_tool.admission_window_limit_load", CardLoadText(*w.LoadPerCore))
	}
	if w.MaxSwapPercent != nil && *w.MaxSwapPercent > 0 && *w.MaxSwapPercent <= 100 {
		limit("assistant-settings_tool.admission_window_limit_swap", CardSwapText(*w.MaxSwapPercent))
	}
	if w.MinFreeDiskBytes != nil && *w.MinFreeDiskBytes > 0 {
		limit("assistant-settings_tool.admission_window_limit_disk", HumanBytes(*w.MinFreeDiskBytes))
	}
	limitsText := ""
	if len(limits) > 0 {
		limitsText = "; " + strings.Join(limits, "; ")
	}
	tz := ""
	if strings.TrimSpace(w.Timezone) != "" {
		tz = i18n.T(l, "assistant-settings_tool.admission_window_timezone", i18n.Args{"timezone": i18n.Verbatim(w.Timezone)})
	}
	return i18n.T(l, "assistant-settings_tool.admission_window_text", i18n.Args{
		"start": i18n.Verbatim(w.Start), "end": i18n.Verbatim(w.End), "days": i18n.Verbatim(days),
		"timezone": i18n.Verbatim(tz), "limits": i18n.Verbatim(limitsText)})
}
