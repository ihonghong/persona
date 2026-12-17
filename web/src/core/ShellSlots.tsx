// The shell slots (core/module-host.ts ShellSlotComponents, docs/web/web.md "Modules"): where the shell draws what a module
// keeps live away from the page that started it (a voice call, #20622): the sidebar's foot, the folded rail and a strip
// over a narrow screen's page. A shell slot never loads a module: only code a page already loaded draws, so a shell with
// nothing live draws nothing and fetches nothing. A module's part that throws is left out, never the shell. A module
// switched off while its part is in still draws it (#22594): what it keeps live stays in reach until it ends.
import { Component, type ReactNode } from "react";
import type { LiveSlot } from "./ui-contracts";
import { shellSlotFillers, useModuleStates, type ShellLivePlace } from "./module-host";

class ShellSlotBoundary extends Component<{ id: string; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(error: unknown) {
    console.error(`module "${this.props.id}" failed in a shell slot`, error);
  }
  render() {
    return this.state.failed ? null : this.props.children;
  }
}

/** `shell.live` at `place`: what the modules whose code is in keep live away from their page, on or off. */
export function ShellLive({ place }: { place: ShellLivePlace }) {
  useModuleStates();
  return (
    <>
      {shellSlotFillers("shell.live" satisfies keyof LiveSlot).map(({ id, Component: Part }) => (
        <ShellSlotBoundary key={id} id={id}>
          <Part place={place} />
        </ShellSlotBoundary>
      ))}
    </>
  );
}
