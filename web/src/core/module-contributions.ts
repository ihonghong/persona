import { useEffect, useMemo } from "react";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { ONE_PANE, PHONE, useMedia } from "../lib/viewport";
import { loadModule, useModuleStates } from "./module-host";
import { shellProjection, type ModuleSlot, type ModuleBinding } from "./ui-contracts";

type Part<C> = { id: string; Component: C | undefined };

/** Only declared, enabled parts reach this point. Filter before testing presence or scheduling loads. */
export function useModuleSlot<S extends ModuleSlot, C>(
  slot: S, { region, id }: ModuleBinding, read: (slot: S) => Part<C>[], active = true, requested = false,
) {
  const states = useModuleStates();
  const snapshot = usePublicUIPlacements();
  const compact = useMedia(slot.startsWith("tasks.") ? ONE_PANE : PHONE);
  return useMemo(() => {
    if (!active) return [];
    const bucket = shellProjection(snapshot, compact ? "compact" : "regular", region);
    const entry = bucket?.entries?.find(e => e.id === id && e.binding?.hosts.includes("web"));
    // Unadopted slots retain their shipped visibility, including on older hubs.
    const visible = !entry || entry.visibility === "pinned" || entry.visibility === "more";
    return read(slot).flatMap(part => {
      if (!id.startsWith(`module/${part.id}/`)) return [];
      // A loaded call bar can still recover or end the call.
      return visible || (requested && slot === "composer.trailingAction") || (slot === "chat.bar" && part.Component) ? [{ ...part, visible }] : [];
    });
    // The host revision invalidates descriptor and loaded-code reads.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [slot, region, id, read, active, requested, snapshot, compact, states]);
}

export function useLoadedParts<C>(parts: (Part<C> & { visible: boolean })[]) {
  const missing = parts.filter(part => !part.Component).map(part => part.id).join(",");
  useEffect(() => {
    if (!missing) return;
    for (const id of missing.split(",")) loadModule(id).catch((e: unknown) => console.error(`module "${id}" could not load`, e));
  }, [missing]);
  return useMemo(() => parts.filter((part): part is typeof part & { Component: C } => Boolean(part.Component)), [parts]);
}
