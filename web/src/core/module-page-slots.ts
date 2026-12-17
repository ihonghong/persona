// Only the lazy Settings, New Agent and Tasks pages read these descriptors.
import type { ComponentType } from "react";
import type { State } from "../lib/store";
import {
  enabledModules, loadedModule, loadModule, type AnsweredCall, type NewAgentSlot, type NewAgentSlotComponents,
  type SettingsRowPlace, type TasksSlot, type TasksSlotComponents,
} from "./module-host";

/** The enabled modules that add rows to a Settings place, each with what its code draws there once it is in. */
export function settingsRowFillers(place: SettingsRowPlace, s?: Pick<State, "features" | "loaded">): { id: string; Component: ComponentType | undefined }[] {
  return enabledModules(s)
    .filter((d) => d.settingsRows?.includes(place))
    .map((d) => ({ id: d.id, Component: loadedModule(d.id)?.settingsRows?.[place] }));
}

/** The enabled modules that fill a New Agent slot, each with what its code draws there once it is in. */
export function newAgentSlotFillers<S extends NewAgentSlot>(
  slot: S,
  s?: Pick<State, "features" | "loaded">,
): { id: string; Component: NonNullable<NewAgentSlotComponents[S]> | undefined }[] {
  return enabledModules(s)
    .filter((d) => d.newAgentSlots?.includes(slot))
    .map((d) => ({ id: d.id, Component: loadedModule(d.id)?.newAgent?.[slot] as NonNullable<NewAgentSlotComponents[S]> | undefined }));
}

/** The enabled modules that fill a Tasks slot, each with what its code draws there once it is in. */
export function tasksSlotFillers<S extends TasksSlot>(
  slot: S,
  s?: Pick<State, "features" | "loaded">,
): { id: string; Component: NonNullable<TasksSlotComponents[S]> | undefined }[] {
  return enabledModules(s)
    .filter((d) => d.tasksSlots?.includes(slot))
    .map((d) => ({ id: d.id, Component: loadedModule(d.id)?.tasks?.[slot] as NonNullable<TasksSlotComponents[S]> | undefined }));
}

/** Hands `call`, just answered here, to the enabled module that takes its kind, loading its code: false when none does,
 *  it declines, or its code cannot load, and the call goes on as the shell's own (#19127, as the iPhone's core hands a
 *  review call to the module's ReviewMeetingCall). */
export async function takeAnsweredCall(call: AnsweredCall, s?: Pick<State, "features" | "loaded">): Promise<boolean> {
  const d = enabledModules(s).find((m) => m.callKinds?.includes(call.kind));
  if (!d) return false;
  try {
    const code = await loadModule(d.id);
    return code.calls?.[call.kind]?.(call) ?? false;
  } catch {
    return false;
  }
}
