// Settings › Labs › Selected words (#34290). Only the browser that handles the selection owns this choice.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { selectionAutofocusLab, subscribeSelectionAutofocusLab, writeSelectionAutofocusLab } from "./labs";

export const SELECTION_AUTOFOCUS_ID = "selection-autofocus";
const FIELD = "selection_autofocus";

function document_(): ConfigurationDocument {
  const enabled = selectionAutofocusLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SELECTION_AUTOFOCUS_ID,
    revision: String(enabled),
    title: t("settings-labs.area_selection"),
    groups: [{ id: "selection", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.selection_autofocus_title"), description: t("settings-labs.selection_autofocus_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.selection_autofocus_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.selection_autofocus_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function selectionAutofocusLabsSource(): ConfigurationSource {
  return {
    key: `labs:${SELECTION_AUTOFOCUS_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? null : u.changes?.[FIELD] === true;
      if (!writeSelectionAutofocusLab(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeSelectionAutofocusLab,
  };
}
