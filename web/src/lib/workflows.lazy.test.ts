/// <reference types="node" />
// First-screen and early-bundle workflow reads live in lib/workflow-reads.ts (#33240); lib/workflows.ts holds the
// lazy run-detail helpers (including phaseTitle -> lib-workflows.phase_untitled) so only WorkflowRun.tsx imports it
// on every platform, keeping lib-workflows.phase_untitled out of both startup-namespaces.json and early-namespaces.json.
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import early from "../i18n/early-namespaces.json";
import startup from "../i18n/startup-namespaces.json";
import * as reads from "./workflow-reads";
import * as workflows from "./workflows";

const src = fileURLToPath(new URL("..", import.meta.url));
const sources = (dir: string): string[] =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? sources(join(dir, e.name)) : /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name) ? [join(dir, e.name)] : []);
const workflowImport = /^\s*import\s+(?!type\b)[^;]*?from\s+["'][./]*(?:lib\/)?workflows["']/m;

describe("workflows lazy boundary", () => {
  it("imports lib/workflows.ts only from the lazy WorkflowRun detail chunk", () => {
    const importers = sources(src)
      .filter((f) => workflowImport.test(readFileSync(f, "utf8")))
      .map((f) => relative(src, f).split(sep).join("/"))
      .sort();
    expect(importers).toEqual(["views/chat/WorkflowRun.tsx"]);
  });

  it("keeps lib-workflows.phase_untitled out of startup and early i18n catalogs", () => {
    expect(startup).not.toContain("lib-workflows.phase_untitled");
    expect(early).not.toContain("lib-workflows.phase_untitled");
  });

  it("re-exports workflow-reads helpers from lib/workflows.ts unchanged", () => {
    expect(workflows.workflowCounts).toBe(reads.workflowCounts);
    expect(workflows.NO_WORKFLOW_CALLS).toBe(reads.NO_WORKFLOW_CALLS);
    expect(workflows.recentWorkflows).toBe(reads.recentWorkflows);
  });
});
