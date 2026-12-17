import { describe, expect, it } from "vitest";
import {
  computeDiffs,
  parseAudit,
  parseConfig,
  referencedScriptIds,
  validateConfig,
  validateInterval,
  validateAbsPath,
  validateRule,
  validateScript,
  validateSource,
  validateTimeout,
  type InboxAutomationConfig,
} from "./index";

function baseConfig(): InboxAutomationConfig {
  return {
    enabled: false,
    sources: [
      {
        id: "ci-poll",
        name: "CI poll",
        enabled: true,
        command: "/usr/local/bin/poll",
        args: ["--repo", "nwverse/persona"],
        interval_seconds: 300,
        timeout_seconds: 30,
        format: "jsonl",
        tier: "action",
        tags: [{ key: "repo", value: "nwverse/persona" }],
      },
    ],
    scripts: [
      { id: "rerun", name: "Rerun", enabled: true, path: "/home/me/run.py", args: [], timeout_seconds: 25 },
    ],
    rules: [
      { id: "r1", name: "Rule 1", source: "command", tag: "repo", value: "nwverse/persona", script_id: "rerun" },
    ],
  };
}

describe("path validation mirrors config.go", () => {
  it("accepts absolute paths and rejects empty / relative / too long / shell meta", () => {
    expect(validateAbsPath("/usr/local/bin/poll", "command")).toBe("");
    expect(validateAbsPath("", "command")).toBe("path_required");
    expect(validateAbsPath("   ", "command")).toBe("path_required");
    expect(validateAbsPath("./scripts/poll.sh", "command")).toBe("path_must_be_absolute");
    expect(validateAbsPath("scripts/poll.sh", "command")).toBe("path_must_be_absolute");
    expect(validateAbsPath("/x; rm -rf /", "command")).toBe("path_shell_meta");
    expect(validateAbsPath("/x && echo hi", "command")).toBe("path_shell_meta");
    expect(validateAbsPath("/x | cat", "command")).toBe("path_shell_meta");
    expect(validateAbsPath("/".repeat(1025), "command")).toBe("path_too_long");
    expect(validateAbsPath("/".repeat(1024), "command")).toBe("");
  });

  it("enforces interval 60..86400 and timeout 1..300 integers", () => {
    expect(validateInterval(60)).toBe("");
    expect(validateInterval(86400)).toBe("");
    expect(validateInterval(59)).toBe("interval_range");
    expect(validateInterval(86401)).toBe("interval_range");
    expect(validateInterval(15.5)).toBe("interval_range");
    expect(validateInterval(Number.NaN)).toBe("interval_range");
    expect(validateTimeout(1)).toBe("");
    expect(validateTimeout(300)).toBe("");
    expect(validateTimeout(0)).toBe("timeout_range");
    expect(validateTimeout(301)).toBe("timeout_range");
    expect(validateTimeout(450)).toBe("timeout_range");
  });
});

describe("entity validation", () => {
  it("accepts a well-formed source", () => {
    expect(Object.keys(validateSource(baseConfig().sources[0]!))).toEqual([]);
  });

  it("reports every bad field on a source", () => {
    const errs = validateSource({
      id: "",
      name: "",
      enabled: true,
      command: "./poll",
      args: [],
      interval_seconds: 10,
      timeout_seconds: 500,
      format: "xml" as never,
      tier: "bogus" as never,
      tags: [{ key: "owner" as never, value: "" }],
    });
    expect(errs.id).toBe("id_required");
    expect(errs.command).toBe("path_must_be_absolute");
    expect(errs.interval_seconds).toBe("interval_range");
    expect(errs.timeout_seconds).toBe("timeout_range");
    expect(errs.format).toBe("format_invalid");
    expect(errs.tier).toBe("tier_invalid");
    expect(errs["tags.0"]).toBe("tag_invalid");
  });

  it("rejects a script timeout out of range", () => {
    const errs = validateScript({ id: "s", name: "s", enabled: true, path: "/x", timeout_seconds: 301 });
    expect(errs.timeout_seconds).toBe("timeout_range");
  });

  it("rejects a rule whose script is unknown and whose tag is invalid", () => {
    const errs = validateRule(
      { id: "r", source: "command", tag: "owner", value: "v", script_id: "missing" },
      new Set(["rerun"]),
    );
    expect(errs.tag).toBe("tag_invalid");
    expect(errs.script_id).toBe("script_unknown");
  });
});

describe("validateConfig whole document", () => {
  it("accepts the canonical valid config", () => {
    expect(validateConfig(baseConfig())).toEqual([]);
  });

  it("detects duplicate ids and returns an indexed problem", () => {
    const cfg = baseConfig();
    cfg.scripts.push({ ...cfg.scripts[0]! });
    expect(validateConfig(cfg).join(" ")).toContain("script_duplicate:rerun");
  });

  it("enforces registration caps", () => {
    const cfg = baseConfig();
    cfg.sources = Array.from({ length: 33 }, (_, i) => ({
      ...cfg.sources[0]!,
      id: `s${i}`,
    }));
    expect(validateConfig(cfg)).toContain("too_many_sources");
  });
});

describe("reference protection", () => {
  it("counts rules referencing each script", () => {
    const cfg = baseConfig();
    cfg.rules.push({ ...cfg.rules[0]!, id: "r2" });
    const counts = referencedScriptIds(cfg.rules);
    expect(counts.get("rerun")).toBe(2);
  });
});

describe("parse helpers", () => {
  it("parses an object, a JSON string and null", () => {
    const cfg = parseConfig('{"enabled":true,"sources":[],"scripts":[],"rules":[]}');
    expect(cfg.enabled).toBe(true);
    expect(parseConfig(null).enabled).toBe(false);
    expect(parseConfig("not-json").sources).toEqual([]);
  });

  it("parses audit entries from array or {entries}", () => {
    expect(parseAudit([{ id: "a" }])).toHaveLength(1);
    expect(parseAudit({ entries: [{ id: "b" }] })).toHaveLength(1);
    expect(parseAudit('{"entries":[]}')).toEqual([]);
  });
});

describe("computeDiffs", () => {
  it("reports the master switch and each entity add/modify/remove", () => {
    const committed = baseConfig();
    const draft: InboxAutomationConfig = JSON.parse(JSON.stringify(committed));
    draft.enabled = true;
    draft.sources[0]!.interval_seconds = 600;
    draft.scripts.push({ id: "new", name: "New", enabled: true, path: "/home/me/new", timeout_seconds: 30 });
    draft.rules = draft.rules.filter((r) => r.id !== "r1");
    const diffs = computeDiffs(committed, draft);
    expect(diffs.some((d) => d.entity === "enabled" && d.kind === "modify")).toBe(true);
    expect(diffs.some((d) => d.entity === "source" && d.kind === "modify")).toBe(true);
    expect(diffs.some((d) => d.entity === "script" && d.kind === "add")).toBe(true);
    expect(diffs.some((d) => d.entity === "rule" && d.kind === "remove")).toBe(true);
  });

  it("produces no diff for equal documents", () => {
    const cfg = baseConfig();
    expect(computeDiffs(cfg, JSON.parse(JSON.stringify(cfg)))).toEqual([]);
  });
});
