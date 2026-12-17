import { t } from "../i18n";
import { LOOP_TEXT } from "./loop-command";
import { WORKFLOWS_COMMAND } from "./background-panel";
import { permissionsCommand } from "./permissions-command";
import type { ComposerCommand } from "./extension-prompts";

/** The static default command catalogue every composer starts with. Session-aware filtering (which rows apply to the
 *  current agent/machine) lives in ./composer-commands.ts `agentCommands`; task editors filter this same raw list. */
export const AGENT_COMMANDS: ComposerCommand[] = [
  { word: t("chat-composer.cmd_continue_word"), desc: t("chat-composer.cmd_continue_desc"), text: t("chat-composer.cmd_continue_text") },
  { word: t("chat-composer.cmd_commit_word"), desc: t("chat-composer.cmd_commit_desc"), text: t("chat-composer.cmd_commit_text") },
  { word: t("chat-composer.cmd_report_word"), desc: t("chat-composer.cmd_report_desc"), text: t("chat-composer.cmd_report_text") },
  // Persona's own (cindy's /workflows): the chat page opens the Background tasks panel instead of sending it (#5421)
  { word: WORKFLOWS_COMMAND, desc: t("chat-composer.cmd_workflows_desc"), text: WORKFLOWS_COMMAND },
  // the agent's own commands: the palette names it beside them (agentCommands)
  { word: "/compact", desc: t("chat-composer.cmd_compact_desc"), text: "/compact", agent: true },
  { word: "/context", desc: t("chat-composer.cmd_context_desc"), text: "/context", agent: true },
  { word: "/model", desc: t("chat-composer.cmd_model_desc"), text: "/model ", agent: true },
  // Persona's own: opens the permission picker with every mode instead of sending it (#6476, lib/permissions-command.ts)
  permissionsCommand(),
  { word: "/loop", desc: t("chat-composer.cmd_loop_desc"), text: LOOP_TEXT, agent: true },
  { word: "/clear", desc: t("chat-composer.cmd_clear_desc"), text: "/clear", confirm: t("chat-composer.cmd_clear_confirm"), agent: true },
];
