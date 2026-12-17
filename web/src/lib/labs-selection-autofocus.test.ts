// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { type ConfigurationDocument } from "./configuration/contract";
import { SELECTION_AUTOFOCUS_KEY, selectionAutofocusLab } from "./labs";
import { selectionAutofocusLabsSource } from "./labs-selection-autofocus";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.removeItem(SELECTION_AUTOFOCUS_KEY);
});

it("keeps selection autofocus off until enabled in this browser and supports reset", async () => {
  const source = selectionAutofocusLabsSource();
  const changed = vi.fn();
  const unsubscribe = source.subscribe!(changed);
  try {
    const doc = await source.read() as ConfigurationDocument;
    expect(doc.title).toBe(t("settings-labs.area_selection"));
    expect(doc.groups[0].fields[0]).toMatchObject({
      id: "selection_autofocus", kind: "toggle", default: false,
      details: [{ description: t("settings-labs.scope_browser") }, { title: t("settings-labs.activation") }, { title: t("settings-labs.rollback") }],
    });
    expect(doc.values.selection_autofocus).toBe(false);
    const { id, schema_version, revision } = doc;
    const on = await source.update({ id, schema_version, revision, changes: { selection_autofocus: true } }) as ConfigurationDocument;
    expect(selectionAutofocusLab()).toBe(true);
    expect(localStorage.getItem("persona.labs.selection_autofocus")).toBe("1");
    expect(changed).toHaveBeenCalledOnce();
    await source.update({ id, schema_version, revision: on.revision, reset: ["selection_autofocus"] });
    expect(selectionAutofocusLab()).toBe(false);
    expect(localStorage.getItem(SELECTION_AUTOFOCUS_KEY)).toBeNull();
    window.dispatchEvent(new StorageEvent("storage", { key: SELECTION_AUTOFOCUS_KEY }));
    expect(changed).toHaveBeenCalledTimes(3);
  } finally {
    unsubscribe();
  }
});

it("fails closed when browser storage cannot be read", () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("Storage blocked"); });
  expect(selectionAutofocusLab()).toBe(false);
});
