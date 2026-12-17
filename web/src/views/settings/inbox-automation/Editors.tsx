import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { Button, cx, Dialog } from "../../../ui/atoms";
import { settingsInputClass } from "../../../views/settings/SettingsParts";
import {
  validateArgs,
  validateId,
  validateInterval,
  validateRule,
  validateScript,
  validateTimeout,
  validateAbsPath,
  type FieldErrors,
} from "./validation";
import {
  RULE_SOURCES,
  SOURCE_FORMATS,
  TAG_KEYS,
  TIERS,
  type AutomationRule,
  type CommandSource,
  type WhitelistedScript,
} from "./types";

// Explicit full key literals so the catalog "uses every key" scan sees each
// validation message; the server remains the authoritative validator.
const ERROR_KEYS: Record<string, string> = {
  id_required: "settings-inbox-automation.err_id_required",
  id_pattern: "settings-inbox-automation.err_id_pattern",
  path_required: "settings-inbox-automation.err_path_required",
  path_too_long: "settings-inbox-automation.err_path_too_long",
  path_must_be_absolute: "settings-inbox-automation.err_path_must_be_absolute",
  path_shell_meta: "settings-inbox-automation.err_path_shell_meta",
  path_invalid_char: "settings-inbox-automation.err_path_invalid_char",
  interval_range: "settings-inbox-automation.err_interval_range",
  timeout_range: "settings-inbox-automation.err_timeout_range",
  args_max: "settings-inbox-automation.err_args_max",
  arg_invalid: "settings-inbox-automation.err_arg_invalid",
  tag_invalid: "settings-inbox-automation.err_tag_invalid",
  format_invalid: "settings-inbox-automation.err_format_invalid",
  tier_invalid: "settings-inbox-automation.err_tier_invalid",
  source_required: "settings-inbox-automation.err_source_required",
  value_required: "settings-inbox-automation.err_value_required",
  script_unknown: "settings-inbox-automation.err_script_unknown",
};

function errText(key: string | undefined): string {
  if (!key) return "";
  return t(ERROR_KEYS[key] ?? "settings-inbox-automation.err_id_required");
}

const TIER_LABEL_KEYS: Record<string, string> = {
  action: "settings-inbox-automation.tier_action",
  fyi: "settings-inbox-automation.tier_fyi",
  noise: "settings-inbox-automation.tier_noise",
};

const SOURCE_LABEL_KEYS: Record<string, string> = {
  command: "settings-inbox-automation.source_command_option",
  github: "settings-inbox-automation.source_github_option",
  lark: "settings-inbox-automation.source_lark_option",
  mail: "settings-inbox-automation.source_mail_option",
};

function Field({
  label,
  htmlFor,
  error,
  hint,
  children,
  wide,
}: {
  label: string;
  htmlFor?: string;
  error?: string;
  hint?: React.ReactNode;
  children: React.ReactNode;
  wide?: boolean;
}) {
  return (
    <div className={cx("flex min-w-0 flex-col gap-1", wide && "sm:col-span-2")}>
      <label htmlFor={htmlFor} className="text-label font-medium text-ink-2">{label}</label>
      {children}
      {error ? (
        <p role="alert" className="text-submeta leading-snug text-red">{errText(error)}</p>
      ) : hint ? (
        <p className="text-submeta leading-snug text-ink-3">{hint}</p>
      ) : null}
    </div>
  );
}

const inputCls = (invalid?: string) => cx(settingsInputClass, invalid && "ring-1 ring-red");

function parseArgsText(text: string): string[] {
  return text.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
}

export interface EditorDialogProps<T> {
  open: boolean;
  initial: T | null;
  onClose: () => void;
  onSubmit: (value: T) => void;
}

// ── Command source ──────────────────────────────────────────────────────────

export function SourceEditorDialog({ open, initial, onClose, onSubmit }: EditorDialogProps<CommandSource>) {
  const isEdit = Boolean(initial);
  const [name, setName] = useState("");
  const [id, setId] = useState("");
  const [command, setCommand] = useState("");
  const [argsText, setArgsText] = useState("");
  const [interval, setInterval] = useState("300");
  const [timeout, setTimeoutValue] = useState("30");
  const [format, setFormat] = useState<string>("jsonl");
  const [tier, setTier] = useState<string>("action");
  const [tagKey, setTagKey] = useState<string>("repo");
  const [tagValue, setTagValue] = useState("");
  const [errors, setErrors] = useState<FieldErrors>({});

  useEffect(() => {
    if (!open) return;
    setName(initial?.name ?? "");
    setId(initial?.id ?? "");
    setCommand(initial?.command ?? "");
    setArgsText((initial?.args ?? []).join("\n"));
    setInterval(String(initial?.interval_seconds ?? 300));
    setTimeoutValue(String(initial?.timeout_seconds ?? 30));
    setFormat(initial?.format ?? "jsonl");
    setTier(initial?.tier ?? "action");
    setTagKey(initial?.tags?.[0]?.key ?? "repo");
    setTagValue(initial?.tags?.[0]?.value ?? "");
    setErrors({});
  }, [open, initial]);

  const preview: CommandSource = useMemo(() => ({
    id: id.trim(),
    name: name.trim() || id.trim(),
    enabled: initial?.enabled ?? true,
    command: command.trim(),
    args: parseArgsText(argsText),
    interval_seconds: Number(interval),
    timeout_seconds: Number(timeout),
    format,
    tier,
    tags: tagValue.trim() ? [{ key: tagKey, value: tagValue.trim() }] : [],
  }), [id, name, initial, command, argsText, interval, timeout, format, tier, tagKey, tagValue]);

  const validate = (): boolean => {
    const next: FieldErrors = {};
    const idErr = validateId(id);
    if (idErr) next.id = idErr;
    const pathErr = validateAbsPath(command, "command");
    if (pathErr) next.command = pathErr;
    const iv = Number(interval);
    const ivErr = validateInterval(iv);
    if (ivErr) next.interval_seconds = ivErr;
    const tv = Number(timeout);
    const tvErr = validateTimeout(tv);
    if (tvErr) next.timeout_seconds = tvErr;
    const argsErr = validateArgs(parseArgsText(argsText));
    if (argsErr) next.args = argsErr;
    if (tagValue.trim() && !TAG_KEYS.includes(tagKey as (typeof TAG_KEYS)[number])) next["tags.0"] = "tag_invalid";
    setErrors(next);
    return Object.keys(next).length === 0;
  };

  const submit = () => {
    if (!validate()) return;
    const finalId = id.trim() || `source-${Date.now()}`;
    onSubmit({ ...preview, id: finalId, name: name.trim() || finalId });
  };

  return (
    <Dialog open={open} onClose={onClose} title={isEdit ? t("settings-inbox-automation.edit_source") : t("settings-inbox-automation.add_source")} width={560}
      footer={<>
        <Button tone="quiet" onClick={onClose}>{t("settings-inbox-automation.cancel")}</Button>
        <Button tone="primary" onClick={submit}>{t("settings-inbox-automation.save_to_draft")}</Button>
      </>}>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field label={t("settings-inbox-automation.field_name")} htmlFor="src-name">
          <input id="src-name" className={inputCls()} value={name} onChange={(e) => setName(e.target.value)} placeholder={t("settings-inbox-automation.ph_source_name")} />
        </Field>
        <Field label={t("settings-inbox-automation.field_id")} htmlFor="src-id" error={errors.id}>
          <input id="src-id" className={cx(inputCls(errors.id), "font-mono")} value={id} disabled={isEdit} onChange={(e) => setId(e.target.value)} placeholder="ci-pr-poll" />
        </Field>
        <Field label={t("settings-inbox-automation.field_command")} htmlFor="src-cmd" error={errors.command} wide
          hint={<span className="inline-flex items-center gap-1">{t("settings-inbox-automation.form_direct_exec")}</span>}>
          <input id="src-cmd" className={cx(inputCls(errors.command), "font-mono")} value={command} onChange={(e) => setCommand(e.target.value)} placeholder="/usr/local/bin/persona-ci-poll" spellCheck={false} />
        </Field>
        <Field label={t("settings-inbox-automation.field_argv")} htmlFor="src-args" error={errors.args} wide>
          <textarea id="src-args" className={cx(settingsInputClass, "h-16 resize-y py-1.5 font-mono")} value={argsText} onChange={(e) => setArgsText(e.target.value)} placeholder={"--repo\nnwverse/persona"} spellCheck={false} />
        </Field>
        <Field label={t("settings-inbox-automation.field_interval")} htmlFor="src-interval" error={errors.interval_seconds}>
          <input id="src-interval" type="number" min={60} max={86400} className={cx(inputCls(errors.interval_seconds), "tabular-nums")} value={interval} onChange={(e) => setInterval(e.target.value)} />
        </Field>
        <Field label={t("settings-inbox-automation.field_timeout")} htmlFor="src-timeout" error={errors.timeout_seconds}>
          <input id="src-timeout" type="number" min={1} max={300} className={cx(inputCls(errors.timeout_seconds), "tabular-nums")} value={timeout} onChange={(e) => setTimeoutValue(e.target.value)} />
        </Field>
        <Field label={t("settings-inbox-automation.field_format")} htmlFor="src-format">
          <select id="src-format" className={inputCls()} value={format} onChange={(e) => setFormat(e.target.value)}>
            {SOURCE_FORMATS.map((f) => <option key={f} value={f}>{f === "jsonl" ? t("settings-inbox-automation.format_jsonl") : t("settings-inbox-automation.format_lines")}</option>)}
          </select>
        </Field>
        <Field label={t("settings-inbox-automation.field_tier")} htmlFor="src-tier">
          <select id="src-tier" className={inputCls()} value={tier} onChange={(e) => setTier(e.target.value)}>
            {TIERS.map((tr) => <option key={tr} value={tr}>{t(TIER_LABEL_KEYS[tr] ?? "settings-inbox-automation.tier_action")}</option>)}
          </select>
        </Field>
        <Field label={t("settings-inbox-automation.field_tag_key")} htmlFor="src-tag-key">
          <select id="src-tag-key" className={cx(inputCls(), "font-mono")} value={tagKey} onChange={(e) => setTagKey(e.target.value)}>
            {TAG_KEYS.map((k) => <option key={k} value={k}>{k}</option>)}
          </select>
        </Field>
        <Field label={t("settings-inbox-automation.field_tag_value")} htmlFor="src-tag-value" error={errors["tags.0"]}>
          <input id="src-tag-value" className={cx(inputCls(errors["tags.0"]), "font-mono")} value={tagValue} onChange={(e) => setTagValue(e.target.value)} placeholder="nwverse/persona" spellCheck={false} />
        </Field>
      </div>
      <p className="mt-3 rounded-control bg-orange-tint px-3 py-2 text-submeta leading-relaxed text-orange">{t("settings-inbox-automation.form_alert_draft")}</p>
    </Dialog>
  );
}

// ── Script ───────────────────────────────────────────────────────────────────

export function ScriptEditorDialog({ open, initial, onClose, onSubmit }: EditorDialogProps<WhitelistedScript>) {
  const isEdit = Boolean(initial);
  const [name, setName] = useState("");
  const [id, setId] = useState("");
  const [path, setPath] = useState("");
  const [argsText, setArgsText] = useState("");
  const [timeout, setTimeoutValue] = useState("30");
  const [errors, setErrors] = useState<FieldErrors>({});

  useEffect(() => {
    if (!open) return;
    setName(initial?.name ?? "");
    setId(initial?.id ?? "");
    setPath(initial?.path ?? "");
    setArgsText((initial?.args ?? []).join("\n"));
    setTimeoutValue(String(initial?.timeout_seconds ?? 30));
    setErrors({});
  }, [open, initial]);

  const submit = () => {
    const candidate: WhitelistedScript = {
      id: id.trim(),
      name: name.trim() || id.trim(),
      enabled: initial?.enabled ?? true,
      path: path.trim(),
      args: parseArgsText(argsText),
      timeout_seconds: Number(timeout),
    };
    const errs = validateScript(candidate);
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    const finalId = id.trim() || `script-${Date.now()}`;
    onSubmit({ ...candidate, id: finalId, name: name.trim() || finalId });
  };

  return (
    <Dialog open={open} onClose={onClose} title={isEdit ? t("settings-inbox-automation.edit_script") : t("settings-inbox-automation.add_script")} width={560}
      footer={<>
        <Button tone="quiet" onClick={onClose}>{t("settings-inbox-automation.cancel")}</Button>
        <Button tone="primary" onClick={submit}>{t("settings-inbox-automation.save_to_draft")}</Button>
      </>}>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field label={t("settings-inbox-automation.field_name")} htmlFor="sc-name">
          <input id="sc-name" className={inputCls()} value={name} onChange={(e) => setName(e.target.value)} placeholder={t("settings-inbox-automation.ph_script_name")} />
        </Field>
        <Field label={t("settings-inbox-automation.field_id")} htmlFor="sc-id" error={errors.id}>
          <input id="sc-id" className={cx(inputCls(errors.id), "font-mono")} value={id} disabled={isEdit} onChange={(e) => setId(e.target.value)} />
        </Field>
        <Field label={t("settings-inbox-automation.field_path")} htmlFor="sc-path" error={errors.path} wide>
          <input id="sc-path" className={cx(inputCls(errors.path), "font-mono")} value={path} onChange={(e) => setPath(e.target.value)} placeholder="/home/me/.persona/scripts/handle.py" spellCheck={false} />
        </Field>
        <Field label={t("settings-inbox-automation.field_argv_optional")} htmlFor="sc-args" error={errors.args} wide>
          <textarea id="sc-args" className={cx(settingsInputClass, "h-16 resize-y py-1.5 font-mono")} value={argsText} onChange={(e) => setArgsText(e.target.value)} placeholder={"--max-retry\n1"} spellCheck={false} />
        </Field>
        <Field label={t("settings-inbox-automation.field_timeout_default")} htmlFor="sc-timeout" error={errors.timeout_seconds}
          hint={<span className="text-ink-3">{t("settings-inbox-automation.form_help_timeout")}</span>}>
          <input id="sc-timeout" type="number" min={1} max={300} className={cx(inputCls(errors.timeout_seconds), "tabular-nums")} value={timeout} onChange={(e) => setTimeoutValue(e.target.value)} />
        </Field>
      </div>
    </Dialog>
  );
}

// ── Rule ─────────────────────────────────────────────────────────────────────

export function RuleEditorDialog({ open, initial, scripts, onClose, onSubmit }: {
  open: boolean;
  initial: AutomationRule | null;
  scripts: WhitelistedScript[];
  onClose: () => void;
  onSubmit: (value: AutomationRule) => void;
}) {
  const isEdit = Boolean(initial);
  const [name, setName] = useState("");
  const [id, setId] = useState("");
  const [source, setSource] = useState<string>("command");
  const [tag, setTag] = useState<string>("repo");
  const [value, setValue] = useState("");
  const [scriptId, setScriptId] = useState("");
  const [errors, setErrors] = useState<FieldErrors>({});

  useEffect(() => {
    if (!open) return;
    setName(initial?.name ?? "");
    setId(initial?.id ?? "");
    setSource(initial?.source ?? "command");
    setTag(initial?.tag ?? "repo");
    setValue(initial?.value ?? "");
    setScriptId(initial?.script_id ?? scripts[0]?.id ?? "");
    setErrors({});
  }, [open, initial, scripts]);

  const submit = () => {
    const candidate: AutomationRule = {
      id: id.trim(),
      name: name.trim() || id.trim(),
      source,
      tag,
      value: value.trim(),
      script_id: scriptId,
    };
    const errs = validateRule(candidate, new Set(scripts.map((s) => s.id)));
    const idErr = validateId(id);
    if (idErr) errs.id = idErr;
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    const finalId = id.trim() || `rule-${Date.now()}`;
    onSubmit({ ...candidate, id: finalId, name: name.trim() || finalId });
  };

  return (
    <Dialog open={open} onClose={onClose} title={isEdit ? t("settings-inbox-automation.edit_rule") : t("settings-inbox-automation.add_rule")} width={560}
      footer={<>
        <Button tone="quiet" onClick={onClose}>{t("settings-inbox-automation.cancel")}</Button>
        <Button tone="primary" onClick={submit} disabled={scripts.length === 0}>{t("settings-inbox-automation.save_to_draft")}</Button>
      </>}>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field label={t("settings-inbox-automation.field_rule_name")} htmlFor="rl-name">
          <input id="rl-name" className={inputCls()} value={name} onChange={(e) => setName(e.target.value)} placeholder={t("settings-inbox-automation.ph_rule_name")} />
        </Field>
        <Field label={t("settings-inbox-automation.field_rule_id")} htmlFor="rl-id" error={errors.id}>
          <input id="rl-id" className={cx(inputCls(errors.id), "font-mono")} value={id} disabled={isEdit} onChange={(e) => setId(e.target.value)} />
        </Field>
        <Field label={t("settings-inbox-automation.field_source")} htmlFor="rl-source" wide>
          <select id="rl-source" className={inputCls()} value={source} onChange={(e) => setSource(e.target.value)}>
            {RULE_SOURCES.map((src) => (
              <option key={src} value={src}>{t(SOURCE_LABEL_KEYS[src] ?? "settings-inbox-automation.source_command_option")}</option>
            ))}
          </select>
          <span className={cx("mt-0.5 text-submeta leading-snug", source === "command" ? "text-green" : "text-orange")}>
            {source === "command" ? t("settings-inbox-automation.source_note_command") : t("settings-inbox-automation.source_note_other")}
          </span>
        </Field>
        <Field label={t("settings-inbox-automation.field_tag")} htmlFor="rl-tag">
          <select id="rl-tag" className={cx(inputCls(), "font-mono")} value={tag} onChange={(e) => setTag(e.target.value)}>
            {TAG_KEYS.map((k) => <option key={k} value={k}>{k}</option>)}
          </select>
        </Field>
        <Field label={t("settings-inbox-automation.field_value")} htmlFor="rl-value" error={errors.value}>
          <input id="rl-value" className={cx(inputCls(errors.value), "font-mono")} value={value} onChange={(e) => setValue(e.target.value)} placeholder="nwverse/persona" spellCheck={false} />
        </Field>
        <Field label={t("settings-inbox-automation.field_script")} htmlFor="rl-script" error={errors.script_id} wide>
          <select id="rl-script" className={inputCls()} value={scriptId} onChange={(e) => setScriptId(e.target.value)}>
            {scripts.length === 0 && <option value="">{t("settings-inbox-automation.add_rule_disabled")}</option>}
            {scripts.map((sc) => (
              <option key={sc.id} value={sc.id}>{sc.name} ({sc.id}){sc.enabled ? "" : t("settings-inbox-automation.script_disabled_suffix")}</option>
            ))}
          </select>
        </Field>
      </div>
    </Dialog>
  );
}
