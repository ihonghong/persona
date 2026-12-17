import type { ModuleCode, ModuleDescriptor } from "./module-host";

/** What `code` must fill for `d`: every chat slot, Settings category and card kind the descriptor names. */
export function checkCode(d: ModuleDescriptor, code: ModuleCode): ModuleCode {
  const miss = (keys: readonly string[] | undefined, have: Readonly<Record<string, unknown>> | undefined, what: string) =>
    (keys ?? []).filter((x) => !have?.[x]).map((x) => `the ${what} "${x}"`);
  const missing = [
    ...(d.mailbox && !code.mailbox ? ["the mailbox"] : []),
    ...miss(d.chatSlots, code.chat as Readonly<Record<string, unknown>> | undefined, "chat slot"),
    ...miss(d.shellSlots, code.shell as Readonly<Record<string, unknown>> | undefined, "shell slot"),
    ...miss(d.callKinds, code.calls, "call kind"),
    ...(d.filePreviews?.length && !code.FilePreview ? ["the file preview"] : []),
    ...miss(d.settingsTabs?.map((x) => x.key), code.settings, "Settings category"),
    ...miss(d.modelsPages?.map((x) => x.key), code.modelsPages, "Models page"),
    ...miss(d.settingsRows, code.settingsRows, "Settings rows"),
    ...miss(d.newAgentSlots, code.newAgent as Readonly<Record<string, unknown>> | undefined, "New Agent slot"),
    ...miss(d.tasksSlots, code.tasks as Readonly<Record<string, unknown>> | undefined, "Tasks slot"),
    ...miss(d.cardRenderers, code.cards, "card kind"),
    ...(d.kbKinds?.length && !code.KBDetail ? [`the knowledge kind "${d.kbKinds[0]}"`] : []),
    ...(d.standalonePages?.length && !code.Standalone ? [`the page of its own /${d.standalonePages[0]}`] : []),
  ];
  if (missing.length) throw new Error(`module "${d.id}" names ${missing.join(", ")}, which its code does not draw`);
  return code;
}
