import { statSync } from "node:fs";
import { DatabaseSync, type StatementSync } from "node:sqlite";

const BASE_COLS = [
  "conversation_id",
  "status",
  "not_fully_idle",
  "killed",
  "step_count",
  "title",
  "workspace_uris",
  "last_modified_time",
] as const;

const OPT_COLS = ["parent_conversation_id", "nesting_depth", "agent_name"] as const;

// agy's summary of a conversation (the raw_summary column, a CascadeTrajectorySummary) records how agy ran it in
// trajectory_metadata (field 17): parent_conversation_id (field 5), root_conversation_id (field 6) and
// interaction_mode (field 25: 1 INTERACTIVE for the terminal UI and `agy acp`, 2 NON_INTERACTIVE for print mode
// `agy -p` and non-interactive workflow subagents).
const TRAJECTORY_METADATA = 17;
const PARENT_CONVERSATION_ID = 5;
const ROOT_CONVERSATION_ID = 6;
const INTERACTION_MODE = 25;
const NON_INTERACTIVE = 2;
const UUID_RE = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

export interface SummaryRawMeta {
  mode: number | undefined;
  parentId: string;
  rootId: string;
}

export interface SummaryLineage {
  parentId: string;
  rootId: string;
  printMode: boolean;
}

export interface TranscriptHeadStep {
  type?: unknown;
  source?: unknown;
  content?: unknown;
}

// ORCA_WORKER_PREAMBLE opens the first prompt of every worker an Orca coordinator dispatches (Orca's orchestration).
// Such a conversation reports to its coordinator, so the row lists it as a subagent (docs/integrations/orca.md
// "Mapping", #25242).
export const ORCA_WORKER_PREAMBLE = "You are working inside Orca, a multi-agent IDE. You are a dispatched worker.";

export interface RawSummaryRow {
  conversation_id: string;
  status?: string | number | null;
  not_fully_idle?: unknown;
  killed?: unknown;
  step_count?: number | null;
  title?: string | null;
  workspace_uris?: string | null;
  last_modified_time?: string | number | null;
  parent_conversation_id?: string | null;
  nesting_depth?: number | null;
  agent_name?: string | null;
  [key: string]: unknown;
}

export interface SummaryStateRow extends RawSummaryRow {
  WorkspaceURIs: string[];
}

export interface SummaryStoreStats {
  opens: number;
  closes: number;
  fullScans: number;
  pointLookups: number;
  cacheHits: number;
  reopens: number;
  probes: number;
  modeReads: number;
}

export interface SummaryStateStore {
  states(): Map<string, SummaryStateRow>;
  checkedStates(): Map<string, SummaryStateRow>;
  cachedStates(): Map<string, SummaryStateRow> | undefined;
  get(rawId: string): SummaryStateRow | undefined;
  point(rawId: string): SummaryStateRow | undefined;
  printMode(rawId: string, modified: unknown): boolean;
  lineage(rawId: string, modified: unknown): SummaryLineage | undefined;
  probe(): void;
  invalidate(rawId?: string): void;
  close(): void;
  stamp(): string;
  readonly stats: SummaryStoreStats;
  readonly connected: boolean;
}

export function isAgentIntroducedHead(steps: readonly unknown[] | null | undefined): boolean {
  if (!Array.isArray(steps)) return false;
  for (const step of steps) {
    if (!step || typeof step !== "object") continue;
    const typed = step as TranscriptHeadStep;
    const type = String(typed.type || "").trim().toUpperCase();
    const source = String(typed.source || "").trim().toUpperCase();
    if (!type && !source) continue;
    return (
      type === "SYSTEM_MESSAGE" ||
      type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" ||
      (type === "USER_INPUT" && Boolean(source) && source !== "USER_EXPLICIT" && source !== "SYSTEM")
    );
  }
  return false;
}

// USER_REQUEST_TAG wraps a prompt typed into agy as its transcript stores it: "<USER_REQUEST>\n<the prompt>…" (#25337).
const USER_REQUEST_TAG = "<USER_REQUEST>";

// isOrcaWorkerHead: the conversation's first prompt is Orca's dispatch preamble, bare or inside agy's USER_REQUEST tag.
export function isOrcaWorkerHead(steps: readonly unknown[] | null | undefined): boolean {
  if (!Array.isArray(steps)) return false;
  for (const step of steps) {
    if (!step || typeof step !== "object") continue;
    const typed = step as TranscriptHeadStep;
    if (String(typed.type || "").trim().toUpperCase() !== "USER_INPUT") continue;
    if (typeof typed.content !== "string") return false;
    let text = typed.content.trimStart();
    if (text.startsWith(USER_REQUEST_TAG)) text = text.slice(USER_REQUEST_TAG.length).trimStart();
    return text.startsWith(ORCA_WORKER_PREAMBLE);
  }
  return false;
}

function varint(buf: Uint8Array, at: number): [value: number, next: number] | undefined {
  let value = 0;
  for (let shift = 0, i = at; i < buf.length && shift < 64; shift += 7, i++) {
    const byte = buf[i] ?? 0;
    value += (byte & 0x7f) * 2 ** shift;
    if (byte < 0x80) return [value, i + 1];
  }
  return undefined;
}

// protoField is the last value of a top-level field of the protobuf message buf: a number for a varint field, the
// bytes of a length-delimited one. It is undefined when the field is absent or buf is not a well-formed message.
function protoField(buf: Uint8Array, field: number): number | Uint8Array | undefined {
  let found: number | Uint8Array | undefined;
  let i = 0;
  while (i < buf.length) {
    const key = varint(buf, i);
    if (!key) return undefined;
    const number = Math.floor(key[0] / 8);
    const wire = key[0] % 8;
    i = key[1];
    if (wire === 0) {
      const value = varint(buf, i);
      if (!value) return undefined;
      if (number === field) found = value[0];
      i = value[1];
    } else if (wire === 2) {
      const length = varint(buf, i);
      if (!length || length[1] + length[0] > buf.length) return undefined;
      if (number === field) found = buf.subarray(length[1], length[1] + length[0]);
      i = length[1] + length[0];
    } else if (wire === 1) {
      i += 8;
    } else if (wire === 5) {
      i += 4;
    } else {
      return undefined;
    }
  }
  return i === buf.length ? found : undefined;
}

function protoUuid(buf: Uint8Array, field: number): string {
  const raw = protoField(buf, field);
  if (!(raw instanceof Uint8Array) || raw.length === 0 || raw.length > 64) return "";
  const text = Buffer.from(raw.buffer, raw.byteOffset, raw.byteLength).toString("utf8").trim();
  return UUID_RE.test(text) ? text.toLowerCase() : "";
}

// summaryMetaOf reads interaction_mode, parent_conversation_id and root_conversation_id from raw_summary's
// trajectory_metadata (field 17). Missing or malformed fields stay empty/undefined.
export function summaryMetaOf(rawSummary: unknown): SummaryRawMeta {
  if (!(rawSummary instanceof Uint8Array)) return { mode: undefined, parentId: "", rootId: "" };
  const metadata = protoField(rawSummary, TRAJECTORY_METADATA);
  if (!(metadata instanceof Uint8Array)) return { mode: undefined, parentId: "", rootId: "" };
  const mode = protoField(metadata, INTERACTION_MODE);
  return {
    mode: typeof mode === "number" ? mode : undefined,
    parentId: protoUuid(metadata, PARENT_CONVERSATION_ID),
    rootId: protoUuid(metadata, ROOT_CONVERSATION_ID),
  };
}

// interactionModeOf is the interaction mode agy recorded in a conversation's raw_summary, or undefined when there is
// none (an older agy, a summary written before the conversation's metadata, a value that does not parse).
export function interactionModeOf(rawSummary: unknown): number | undefined {
  return summaryMetaOf(rawSummary).mode;
}

export function summaryFileSignature(target: string): string {
  try {
    const s = statSync(target, { bigint: true });
    return `${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}`;
  } catch {
    return "-";
  }
}

interface SummaryDbStat {
  id: string;
  exists: boolean;
  stamp: string;
}

function statSummaryDb(dbPath: string): SummaryDbStat {
  let id = "";
  let exists = false;
  let dbSig = "-";
  try {
    const s = statSync(dbPath, { bigint: true });
    id = `${s.dev}:${s.ino}`;
    exists = true;
    dbSig = `${id}:${s.size}:${s.mtimeNs}`;
  } catch {
    // Missing or unreadable DB keeps default sentinel signature.
  }
  return { id, exists, stamp: `${dbSig}|wal:${summaryFileSignature(`${dbPath}-wal`)}` };
}

export function summaryStamp(dbPath: string): string {
  return statSummaryDb(dbPath).stamp;
}

function shapedRow(row: RawSummaryRow): SummaryStateRow {
  let workspaceUris: string[] = [];
  if (typeof row.workspace_uris === "string") {
    try {
      const parsed: unknown = JSON.parse(row.workspace_uris);
      if (Array.isArray(parsed)) {
        workspaceUris = parsed.filter((uri): uri is string => typeof uri === "string" && Boolean(uri));
      }
    } catch {
      // Malformed workspace_uris falls back to an empty array.
    }
  }
  return { ...row, WorkspaceURIs: workspaceUris };
}

export function createSummaryStateStore(dbPath: string): SummaryStateStore {
  const stats: SummaryStoreStats = {
    opens: 0,
    closes: 0,
    fullScans: 0,
    pointLookups: 0,
    cacheHits: 0,
    reopens: 0,
    probes: 0,
    modeReads: 0,
  };
  let db: DatabaseSync | undefined;
  let identity: string | undefined;
  let allStmt: StatementSync | undefined;
  let oneStmt: StatementSync | undefined;
  let probeStmt: StatementSync | undefined;
  let modeStmt: StatementSync | undefined;
  let snapshot: Map<string, SummaryStateRow> | undefined;
  let snapshotStamp: string | undefined;
  // A conversation's raw_summary metadata by its last_modified_time: the list asks for every conversation on each
  // pass, and the summary blob is read again only for one agy has updated since.
  const modes = new Map<string, { modified: string; meta: SummaryRawMeta }>();

  function fileIdentity(): { id: string; exists: boolean } {
    try {
      const s = statSync(dbPath, { bigint: true });
      return { id: `${s.dev}:${s.ino}`, exists: true };
    } catch {
      return { id: "", exists: false };
    }
  }

  function closeConnection(): void {
    if (db) {
      try {
        db.close();
      } catch {
        // Ignore close errors while resetting stale handles.
      }
      stats.closes++;
    }
    db = undefined;
    allStmt = undefined;
    oneStmt = undefined;
    probeStmt = undefined;
    modeStmt = undefined;
    identity = undefined;
    modes.clear();
  }

  function connection(prefetched?: { id: string; exists: boolean }): DatabaseSync | undefined {
    const { id, exists } = prefetched ?? fileIdentity();
    if (!exists) {
      closeConnection();
      return undefined;
    }
    if (db && identity === id) return db;
    if (db) {
      closeConnection();
      stats.reopens++;
    }
    const opened = new DatabaseSync(dbPath, { readOnly: true });
    try {
      opened.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");
      const tableInfo = opened.prepare("PRAGMA table_info(conversation_summaries)").all() as Array<{ name?: string }>;
      const have = new Set(tableInfo.map((row) => row.name).filter((name): name is string => typeof name === "string"));
      const cols = [...BASE_COLS, ...OPT_COLS.filter((col) => have.has(col))];
      const allSql = `SELECT ${cols.join(", ")} FROM conversation_summaries`;
      const nextAll = opened.prepare(allSql);
      const nextOne = opened.prepare(`${allSql} WHERE conversation_id = ?`);
      const nextProbe = opened.prepare("SELECT 1 FROM conversation_summaries LIMIT 1");
      const nextMode = have.has("raw_summary")
        ? opened.prepare("SELECT raw_summary FROM conversation_summaries WHERE conversation_id = ?")
        : undefined;
      db = opened;
      identity = id;
      allStmt = nextAll;
      oneStmt = nextOne;
      probeStmt = nextProbe;
      modeStmt = nextMode;
      stats.opens++;
      return db;
    } catch (error) {
      try {
        opened.close();
      } catch {
        // Ignore cleanup close error before rethrowing probe failure.
      }
      throw error;
    }
  }

  function states(prefetched?: SummaryDbStat): Map<string, SummaryStateRow> {
    const info = prefetched ?? statSummaryDb(dbPath);
    const stamp = info.stamp;
    if (snapshot && stamp === snapshotStamp) {
      stats.cacheHits++;
      return snapshot;
    }
    try {
      const conn = connection(info);
      if (!conn || !allStmt) {
        snapshot = new Map();
        snapshotStamp = stamp;
        return snapshot;
      }
      const rows = allStmt.all() as unknown as RawSummaryRow[];
      const map = new Map(rows.map((row) => [row.conversation_id, shapedRow(row)]));
      for (const rawId of modes.keys()) if (!map.has(rawId)) modes.delete(rawId);
      stats.fullScans++;
      snapshot = map;
      snapshotStamp = stamp;
      return map;
    } catch (error) {
      snapshot = undefined;
      snapshotStamp = undefined;
      closeConnection();
      throw error;
    }
  }

  function cachedStates(): Map<string, SummaryStateRow> | undefined {
    if (snapshot && summaryStamp(dbPath) === snapshotStamp) return snapshot;
    return undefined;
  }

  function probe(prefetched?: { id: string; exists: boolean }): void {
    try {
      const conn = connection(prefetched);
      if (conn && probeStmt) {
        probeStmt.get();
        stats.probes++;
      }
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function checkedStates(): Map<string, SummaryStateRow> {
    const info = statSummaryDb(dbPath);
    const map = states(info);
    probe(info);
    return map;
  }

  function point(rawId: string): SummaryStateRow | undefined {
    try {
      const conn = connection();
      if (!conn || !oneStmt) return undefined;
      const row = oneStmt.get(rawId) as RawSummaryRow | undefined;
      stats.pointLookups++;
      return row ? shapedRow(row) : undefined;
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function get(rawId: string): SummaryStateRow | undefined {
    const fresh = cachedStates();
    return fresh ? fresh.get(rawId) : point(rawId);
  }

  function readRawMeta(rawId: string, modified: unknown): SummaryRawMeta | undefined {
    if (modified === undefined || modified === null) return undefined;
    const key = String(modified);
    let entry = modes.get(rawId);
    if (!entry || entry.modified !== key) {
      try {
        const conn = connection();
        if (!conn || !modeStmt) return undefined;
        const row = modeStmt.get(rawId) as { raw_summary?: unknown } | undefined;
        stats.modeReads++;
        entry = { modified: key, meta: summaryMetaOf(row?.raw_summary) };
        modes.set(rawId, entry);
      } catch {
        closeConnection();
        return undefined;
      }
    }
    return entry.meta;
  }

  // printMode says agy ran the conversation in print mode (`agy -p`); modified is its summary row's
  // last_modified_time, absent when it has no row. It is false whenever that is not known, including a database
  // without raw_summary and a failed read: a conversation is never left out of the list on a guess.
  function printMode(rawId: string, modified: unknown): boolean {
    return readRawMeta(rawId, modified)?.mode === NON_INTERACTIVE;
  }

  function lineage(rawId: string, modified: unknown): SummaryLineage | undefined {
    const meta = readRawMeta(rawId, modified);
    if (!meta) return undefined;
    return { parentId: meta.parentId, rootId: meta.rootId, printMode: meta.mode === NON_INTERACTIVE };
  }

  function invalidate(rawId?: string): void {
    snapshot = undefined;
    snapshotStamp = undefined;
    if (rawId === undefined) {
      modes.clear();
    } else {
      modes.delete(rawId);
    }
  }

  function close(): void {
    closeConnection();
    invalidate();
    modes.clear();
  }

  return {
    states,
    checkedStates,
    cachedStates,
    get,
    point,
    printMode,
    lineage,
    probe,
    invalidate,
    close,
    stamp: () => summaryStamp(dbPath),
    stats,
    get connected(): boolean {
      return db !== undefined;
    },
  };
}
