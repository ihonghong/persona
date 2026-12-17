import { createElement, Suspense } from "react";
import type { Interaction } from "../lib/types";
import { lazyPage, type LazyPageComponent } from "../lib/lazy-page";
import { cardRendererOf, loadModule, useModuleStates, type ModuleCardProps } from "./module-host";
import { SlotBoundary } from "./SlotBoundary";

const cards = new Map<string, LazyPageComponent<ModuleCardProps>>();

function cardOf(module: string, kind: string): LazyPageComponent<ModuleCardProps> {
  const key = `${module}/${kind}`;
  let card = cards.get(key);
  if (!card) {
    card = lazyPage(() => loadModule(module).then((code) => code.cards![kind]!), { listed: false });
    cards.set(key, card);
  }
  return card;
}

/** The enabled module that draws a card of this kind, if one does (core/module-host.ts `cardRenderers`). */
export function useCardRenderer(kind: string): string | undefined {
  useModuleStates();
  return cardRendererOf(kind)?.id;
}

/** A pending card of a kind a module draws: its module's card, loaded on first use. */
export function ModuleCard({ module, interaction }: { module: string; interaction: Interaction }) {
  return (
    <SlotBoundary id={module}>
      <Suspense fallback={null}>{createElement(cardOf(module, interaction.kind), { interaction })}</Suspense>
    </SlotBoundary>
  );
}

/** Tests only. */
export function forgetModuleCards(): void {
  cards.clear();
}
