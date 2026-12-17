// Settings categories contributed by enabled feature modules (core/module-host.ts `settingsTabs`): loaded with Settings
// rather than on the first screen.
import type { State } from "../lib/store";
import { enabledModules, modulePagesVisible, type HubState, type ModuleModelsPage, type ModuleSettingsSearch, type SettingsContribution, registeredModules, type ModuleSettingsTab } from "./module-host";

/** The enabled modules' Settings categories for the named (or selected) assistant. */
export function enabledSettingsTabs(s?: Pick<State, "features" | "loaded">, manager?: string): (ModuleSettingsTab & { module: string })[] {
  return registeredModules().filter((d) => modulePagesVisible(d, s, manager)).flatMap((d) => (d.settingsTabs ?? []).map((tab) => ({ ...tab, module: d.id })));
}

/** Project the enabled descriptors on read. The registry and its module loaders still own the mounts. */
export function enabledSettingsContributions(s?: HubState): readonly SettingsContribution[] {
  return enabledModules(s).flatMap((d) => [
    ...(d.settingsTabs ?? []).map((tab) => ({ kind: "tab" as const, module: d.id, tab })),
    ...(d.settingsRows ?? []).map((place) => ({ kind: "row" as const, module: d.id, place })),
    ...(d.modelsPages ?? []).map((page) => ({ kind: "models-page" as const, module: d.id, page })),
    ...(d.settingsSearch ?? []).map((entry) => ({ kind: "search" as const, module: d.id, entry })),
  ]);
}

/** The enabled modules' Settings › Models sub-pages. */
export function enabledModelsPages(s?: Pick<State, "features" | "loaded">): (ModuleModelsPage & { module: string })[] {
  return enabledModules(s).flatMap((d) => (d.modelsPages ?? []).map((p) => ({ ...p, module: d.id })));
}

/** Fragment and group anchors registered by enabled modules for Settings › Models, mapped to their sub-page key. */
export function enabledModelsPageAnchors(s?: Pick<State, "features" | "loaded">): Map<string, string> {
  const map = new Map<string, string>();
  for (const d of enabledModules(s)) {
    for (const p of d.modelsPages ?? []) {
      for (const a of p.anchors ?? []) map.set(a, p.key);
    }
    for (const entry of d.settingsSearch ?? []) {
      if (!entry.modelsPage) continue;
      map.set(entry.anchor, entry.modelsPage);
      for (const a of entry.anchors ?? []) map.set(a, entry.modelsPage);
    }
  }
  return map;
}

/** The enabled modules' Settings search entries inside core Settings categories. */
export function enabledSettingsSearch(s?: Pick<State, "features" | "loaded">): ModuleSettingsSearch[] {
  return enabledModules(s).flatMap((d) => d.settingsSearch ?? []);
}
