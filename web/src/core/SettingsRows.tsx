// The module rows of a core Settings page (core/module-host.ts `settingsRows`, docs/web/web.md "Modules"): what enabled
// modules add to a section of a page the core draws, such as the Lark connector's section of Settings › Connectors
// (#13404). A module's code loads when the section first draws; until it is in, and for a module that is off, the place
// draws nothing, so with no module naming it the section is as it was. A module's row that throws is left out.
import { moduleSlots } from "../lib/ui-placements-module-slots";
import { SlotBoundary as RowBoundary } from "./SlotBoundary";
import { useLoadedParts, useModuleSlot } from "./module-contributions";
import { settingsRowFillers } from "./module-page-slots";
import { type SettingsRowPlace } from "./module-host";

/** The enabled modules' rows for `place`, each once its code is in. */
export function SettingsRows({ place }: { place: SettingsRowPlace }) {
  const fillers = useLoadedParts(useModuleSlot(place, moduleSlots[place], settingsRowFillers));
  return (
    <>
      {fillers.map(({ id, Component: Row }) =>
        Row ? (
          <RowBoundary key={id} id={id}>
            <Row />
          </RowBoundary>
        ) : null,
      )}
    </>
  );
}
