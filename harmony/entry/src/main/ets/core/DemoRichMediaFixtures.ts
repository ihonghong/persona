const BASE64_ALPHABET: string = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';

function encodeBase64(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i];
    const has1 = i + 1 < bytes.length;
    const has2 = i + 2 < bytes.length;
    const b1 = has1 ? bytes[i + 1] : 0;
    const b2 = has2 ? bytes[i + 2] : 0;
    const triplet = (b0 << 16) | (b1 << 8) | b2;
    out += BASE64_ALPHABET[(triplet >> 18) & 0x3f];
    out += BASE64_ALPHABET[(triplet >> 12) & 0x3f];
    out += has1 ? BASE64_ALPHABET[(triplet >> 6) & 0x3f] : '=';
    out += has2 ? BASE64_ALPHABET[triplet & 0x3f] : '=';
  }
  return out;
}

function writeUint32BE(buf: Uint8Array, offset: number, value: number): void {
  buf[offset] = (value >>> 24) & 0xff;
  buf[offset + 1] = (value >>> 16) & 0xff;
  buf[offset + 2] = (value >>> 8) & 0xff;
  buf[offset + 3] = value & 0xff;
}

function writeUint16LE(buf: Uint8Array, offset: number, value: number): void {
  buf[offset] = value & 0xff;
  buf[offset + 1] = (value >>> 8) & 0xff;
}

function writeUint32LE(buf: Uint8Array, offset: number, value: number): void {
  buf[offset] = value & 0xff;
  buf[offset + 1] = (value >>> 8) & 0xff;
  buf[offset + 2] = (value >>> 16) & 0xff;
  buf[offset + 3] = (value >>> 24) & 0xff;
}

function crc32(bytes: Uint8Array, start: number, length: number): number {
  let crc = 0xffffffff;
  for (let i = 0; i < length; i++) {
    crc ^= bytes[start + i];
    for (let bit = 0; bit < 8; bit++) {
      const mask = -(crc & 1);
      crc = (crc >>> 1) ^ (0xedb88320 & mask);
    }
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function adler32(bytes: Uint8Array): number {
  let s1 = 1;
  let s2 = 0;
  const mod = 65521;
  for (let i = 0; i < bytes.length; i++) {
    s1 = (s1 + bytes[i]) % mod;
    s2 = (s2 + s1) % mod;
  }
  return ((s2 << 16) | s1) >>> 0;
}

function makePngChunk(type: string, data: Uint8Array): Uint8Array {
  const chunk = new Uint8Array(12 + data.length);
  writeUint32BE(chunk, 0, data.length);
  for (let i = 0; i < 4; i++) {
    chunk[4 + i] = type.charCodeAt(i);
  }
  chunk.set(data, 8);
  const checksum = crc32(chunk, 4, 4 + data.length);
  writeUint32BE(chunk, 8 + data.length, checksum);
  return chunk;
}

/** Synthesizes a valid 16-bit mono 8 kHz PCM WAV chime. */
export function buildDemoWavBytes(): Uint8Array {
  const sampleRate = 8000;
  const numSamples = 4000;
  const dataSize = numSamples * 2;
  const bytes = new Uint8Array(44 + dataSize);

  const riff = 'RIFF';
  const wave = 'WAVE';
  const fmt = 'fmt ';
  const dataTag = 'data';
  for (let i = 0; i < 4; i++) {
    bytes[i] = riff.charCodeAt(i);
    bytes[8 + i] = wave.charCodeAt(i);
    bytes[12 + i] = fmt.charCodeAt(i);
    bytes[36 + i] = dataTag.charCodeAt(i);
  }
  writeUint32LE(bytes, 4, 36 + dataSize);
  writeUint32LE(bytes, 16, 16);
  writeUint16LE(bytes, 20, 1);
  writeUint16LE(bytes, 22, 1);
  writeUint32LE(bytes, 24, sampleRate);
  writeUint32LE(bytes, 28, sampleRate * 2);
  writeUint16LE(bytes, 32, 2);
  writeUint16LE(bytes, 34, 16);
  writeUint32LE(bytes, 40, dataSize);

  for (let i = 0; i < numSamples; i++) {
    const t = i / sampleRate;
    const freq = t < 0.25 ? 523.25 : 659.25;
    const localT = t < 0.25 ? t : t - 0.25;
    const env = Math.min(1, localT / 0.015) * Math.exp(-localT * 9.0);
    const sample = Math.round(Math.sin(2 * Math.PI * freq * t) * 11000 * env);
    writeUint16LE(bytes, 44 + i * 2, sample < 0 ? sample + 0x10000 : sample);
  }
  return bytes;
}

/** Synthesizes a valid 192x128 RGBA PNG preview card graphic. */
export function buildDemoPngBytes(): Uint8Array {
  const width = 192;
  const height = 128;
  const stride = 1 + width * 4;
  const raw = new Uint8Array(height * stride);

  for (let y = 0; y < height; y++) {
    const rowOffset = y * stride;
    raw[rowOffset] = 0;
    for (let x = 0; x < width; x++) {
      const px = rowOffset + 1 + x * 4;
      const inBar = y >= 28 && y <= 100 && x >= 24 && x <= 168;
      const barCol = Math.floor((x - 24) / 48);
      let r = 24 + Math.round((x / width) * 32);
      let g = 34 + Math.round((y / height) * 44);
      let b = 58 + Math.round((x / width) * 64);
      if (inBar) {
        if (barCol === 0 && y >= 56) { r = 56; g = 189; b = 248; }
        else if (barCol === 1 && y >= 38) { r = 34; g = 197; b = 94; }
        else if (barCol === 2 && y >= 68) { r = 250; g = 204; b = 21; }
      }
      raw[px] = r;
      raw[px + 1] = g;
      raw[px + 2] = b;
      raw[px + 3] = 255;
    }
  }

  const maxBlock = 65535;
  const blocks: Uint8Array[] = [];
  for (let offset = 0; offset < raw.length; offset += maxBlock) {
    const len = Math.min(maxBlock, raw.length - offset);
    const isFinal = offset + len >= raw.length ? 1 : 0;
    const block = new Uint8Array(5 + len);
    block[0] = isFinal;
    writeUint16LE(block, 1, len);
    writeUint16LE(block, 3, (~len) & 0xffff);
    block.set(raw.subarray(offset, offset + len), 5);
    blocks.push(block);
  }

  let zlibLen = 2 + 4;
  for (let i = 0; i < blocks.length; i++) zlibLen += blocks[i].length;
  const zlib = new Uint8Array(zlibLen);
  zlib[0] = 0x78;
  zlib[1] = 0x01;
  let pos = 2;
  for (let i = 0; i < blocks.length; i++) {
    zlib.set(blocks[i], pos);
    pos += blocks[i].length;
  }
  writeUint32BE(zlib, pos, adler32(raw));

  const ihdrData = new Uint8Array(13);
  writeUint32BE(ihdrData, 0, width);
  writeUint32BE(ihdrData, 4, height);
  ihdrData[8] = 8;
  ihdrData[9] = 6;
  ihdrData[10] = 0;
  ihdrData[11] = 0;
  ihdrData[12] = 0;

  const signature = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdr = makePngChunk('IHDR', ihdrData);
  const idat = makePngChunk('IDAT', zlib);
  const iend = makePngChunk('IEND', new Uint8Array(0));

  const out = new Uint8Array(signature.length + ihdr.length + idat.length + iend.length);
  let outPos = 0;
  out.set(signature, outPos); outPos += signature.length;
  out.set(ihdr, outPos); outPos += ihdr.length;
  out.set(idat, outPos); outPos += idat.length;
  out.set(iend, outPos);
  return out;
}

export const DEMO_WAV_BASE64: string = encodeBase64(buildDemoWavBytes());
export const DEMO_PNG_BASE64: string = encodeBase64(buildDemoPngBytes());

export const DEMO_METRICS_CSV: string = [
  'service,region,p50_ms,p95_ms,error_rate,status',
  'api-gateway,cn-east-1,14.2,38.6,0.02%,healthy',
  'session-relay,cn-east-1,21.5,54.1,0.05%,healthy',
  'file-streamer,cn-north-1,18.9,49.0,0.01%,healthy',
  'view-bridge,us-west-2,27.4,71.3,0.14%,watch',
  'audit-worker,eu-central-1,9.8,24.7,0.00%,healthy'
].join('\n') + '\n';

export const DEMO_BENCHMARKS_TSV: string = [
  'suite\tcases\tduration_ms\tmemory_mb\tresult',
  'assistant-view\t23\t42\t18.4\tpass',
  'rich-files\t16\t29\t22.1\tpass',
  'html-sandbox\t14\t31\t16.0\tpass',
  'core-replay\t39\t68\t24.8\tpass'
].join('\n') + '\n';

export const DEMO_NOTEBOOK_IPYNB: string = JSON.stringify({
  nbformat: 4,
  nbformat_minor: 5,
  metadata: {
    kernelspec: { name: 'python3', display_name: 'Python 3', language: 'python' },
    language_info: { name: 'python' }
  },
  cells: [
    {
      cell_type: 'markdown',
      source: ['# Release v2.4 Readiness\n', '\n', 'Latency and test suite summary across Harmony & Hub targets.']
    },
    {
      cell_type: 'code',
      execution_count: 1,
      source: [
        'import statistics\n',
        'latencies = [14.2, 21.5, 18.9, 27.4, 9.8]\n',
        'print(f"median={statistics.median(latencies):.1f}ms max={max(latencies):.1f}ms")'
      ],
      outputs: [
        {
          output_type: 'stream',
          name: 'stdout',
          text: ['median=18.9ms max=27.4ms\n']
        },
        {
          output_type: 'execute_result',
          execution_count: 1,
          data: {
            'text/html': '<table><thead><tr><th>Metric</th><th>Value</th></tr></thead><tbody><tr><td>Suites Passing</td><td>42 / 42</td></tr><tr><td>P95 Latency</td><td>71.3 ms</td></tr></tbody></table>',
            'text/plain': 'Suites Passing: 42/42, P95 Latency: 71.3 ms'
          }
        },
        {
          output_type: 'display_data',
          data: {
            'image/png': DEMO_PNG_BASE64,
            'text/plain': '<Figure 192x128>'
          }
        }
      ]
    },
    {
      cell_type: 'code',
      execution_count: 2,
      source: ['verify_release_gate(strict=True)'],
      outputs: [
        {
          output_type: 'error',
          ename: 'GateWarning',
          evalue: 'watch status on view-bridge',
          traceback: ['\u001b[31mGateWarning\u001b[0m: view-bridge p95=71.3ms exceeds 65ms target']
        }
      ]
    }
  ]
}, null, 2);

export const DEMO_REPORT_CSS: string = [
  'body { font-family: system-ui, sans-serif; padding: 16px; line-height: 1.5; }',
  '.card { border: 1px solid rgba(128,128,128,0.28); border-radius: 12px; padding: 14px; margin-bottom: 12px; }',
  '.badge { display: inline-block; padding: 2px 8px; border-radius: 999px; font-size: 12px; background: rgba(34,197,94,0.16); }'
].join('\n');

export const DEMO_DIAGRAM_SVG: string = [
  '<svg xmlns="http://www.w3.org/2000/svg" width="240" height="80" viewBox="0 0 240 80">',
  '<rect x="2" y="2" width="236" height="76" rx="12" fill="#0f172a" stroke="#38bdf8" stroke-width="2"/>',
  '<text x="120" y="45" text-anchor="middle" fill="#e2e8f0" font-family="sans-serif" font-size="14">ReleaseDesk v2.4</text>',
  '</svg>'
].join('');

export const DEMO_REPORT_HTML: string = [
  '<!doctype html>',
  '<html><head><meta charset="utf-8"><title>ReleaseDesk Report</title>',
  '<link rel="stylesheet" href="report.css">',
  '</head><body>',
  '<div class="card"><h2>ReleaseDesk v2.4 Report <span class="badge">Green</span></h2>',
  '<p>All host verification suites passed with zero regressions.</p>',
  '<img src="diagram.svg" alt="ReleaseDesk diagram" style="max-width:100%;height:auto">',
  '<p><a href="https://example.com/releasedesk/v2.4">Open release notes</a></p></div>',
  '</body></html>'
].join('\n');

export const DEMO_HTML_VIEW_INNER_HTML: string = [
  '<div style="font-family:system-ui,sans-serif;display:flex;flex-direction:column;gap:8px;width:100%;box-sizing:border-box">',
  '<div style="font-weight:600;font-size:14px">Release Candidate Scorecard</div>',
  '<div style="display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:6px">',
  '<div style="padding:6px;border-radius:8px;background:rgba(56,189,248,0.14);font-size:12px"><div>Option A</div><strong>62 pts</strong></div>',
  '<div style="padding:6px;border-radius:8px;background:rgba(34,197,94,0.18);font-size:12px"><div>Option B</div><strong>88 pts</strong></div>',
  '<div style="padding:6px;border-radius:8px;background:rgba(250,204,21,0.16);font-size:12px"><div>Option C</div><strong>45 pts</strong></div>',
  '</div>',
  '<div style="display:flex;gap:8px;flex-wrap:wrap">',
  '<button id="approve-b" onclick="window.persona && window.persona.reply(\'Approve Option B for v2.4\')" ',
  'style="padding:7px 11px;border-radius:8px;border:none;background:#2563eb;color:#fff;font-size:12px;font-weight:600;cursor:pointer">Approve Option B</button>',
  '<button id="open-notes" onclick="window.persona && window.persona.open(\'https://example.com/release-notes\')" ',
  'style="padding:7px 11px;border-radius:8px;border:1px solid rgba(128,128,128,0.4);background:transparent;color:inherit;font-size:12px;cursor:pointer">Open Release Notes</button>',
  '</div></div>'
].join('');

export const DEMO_HTML_VIEW_BLOCK: Record<string, Object> = {
  title: 'Release Scorecard',
  fallback: 'Option A: 62 pts · Option B: 88 pts (Recommended) · Option C: 45 pts.',
  sections: [
    {
      items: [
        {
          type: 'html',
          key: 'release_scorecard',
          title: 'Interactive Scorecard',
          height: 220,
          html: DEMO_HTML_VIEW_INNER_HTML
        }
      ]
    }
  ]
};

export const DEMO_V17_HEALTH_CHART_BLOCK: Record<string, Object> = {
  title: 'Weekly Steps & Resting HR',
  fallback: '7-day steps (avg 8,943) vs resting heart rate (avg 55.7 bpm).',
  sections: [
    {
      items: [
        {
          type: 'header',
          title: 'Weekly Steps & Resting HR',
          subtitle: '7-day HarmonyOS Health summary',
          thumbnail: {
            path: '/demo/ReleaseDesk/preview-card.png',
            aspect: 'wide'
          }
        },
        {
          type: 'chart',
          kind: 'bar',
          title: 'Steps vs Resting HR',
          unit: 'steps',
          right_unit: 'bpm',
          series: [
            {
              name: 'Steps',
              kind: 'bar',
              axis: 'left',
              tone: 'positive',
              points: [
                { label: 'Mon', value: 7200, display: '7,200' },
                { label: 'Tue', value: 8900, display: '8,900' },
                { label: 'Wed', value: 9400, display: '9,400' },
                { label: 'Thu', value: 6800, display: '6,800' },
                { label: 'Fri', value: 10200, display: '10,200' },
                { label: 'Sat', value: 11500, display: '11,500' },
                { label: 'Sun', value: 8600, display: '8,600' }
              ]
            },
            {
              name: 'Resting HR',
              kind: 'line',
              axis: 'right',
              tone: 'caution',
              points: [
                { label: 'Mon', value: 58, display: '58 bpm' },
                { label: 'Tue', value: 56, display: '56 bpm' },
                { label: 'Wed', value: 55, display: '55 bpm' },
                { label: 'Thu', value: 59, display: '59 bpm' },
                { label: 'Fri', value: 54, display: '54 bpm' },
                { label: 'Sat', value: 53, display: '53 bpm' },
                { label: 'Sun', value: 55, display: '55 bpm' }
              ]
            }
          ],
          reference_lines: [
            { value: 8000, label: 'Daily goal', tone: 'positive', axis: 'left' }
          ]
        }
      ]
    }
  ]
};

export const DEMO_ACTION_BATCH_SUMMARY: string = [
  'Review 2 personal Lark messages before 2026-12-31 23:59:59 UTC.',
  '1. Send as Demo User via lark.send\nTo: "Release Team" oc_demo_release\nText: "Wave 55 demo build passed on all targets."',
  '2. Send as Demo User via lark.reply\nTo: "Design QA" oc_demo_qa\nIn reply to om_qa_42 ("Mina": "Ready for visual pass?")\nText: "Yes, ready on Phone, Foldable, and Mate XT 2."'
].join('\n\n');

export function utf8Bytes(value: string): number {
  let bytes = 0;
  for (let index = 0; index < value.length; index++) {
    const code = value.charCodeAt(index);
    if (code <= 0x7f) bytes++;
    else if (code <= 0x7ff) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && index + 1 < value.length) {
      const next = value.charCodeAt(index + 1);
      if (next >= 0xdc00 && next <= 0xdfff) { bytes += 4; index++; }
      else bytes += 3;
    } else bytes += 3;
  }
  return bytes;
}

export function demoNormalizeInboxFolder(raw: string): string {
  const segs: string[] = [];
  let bytes = 0;
  for (const part of (raw || '').replace(/\\/g, '/').split('/')) {
    let cleaned = '';
    for (let i = 0; i < part.length; i++) {
      const code = part.charCodeAt(i);
      cleaned += (code <= 0x1f || (code >= 0x7f && code <= 0x9f)) ? ' ' : part.charAt(i);
    }
    let seg = cleaned.trim().replace(/\s+/g, ' ');
    if (!seg || seg === '.' || seg === '..') continue;
    const runes = Array.from(seg);
    if (runes.length > 40) seg = runes.slice(0, 40).join('').trim();
    const segBytes = utf8Bytes(seg);
    if (segs.length >= 6 || bytes + segBytes + segs.length > 200) break;
    segs.push(seg);
    bytes += segBytes;
  }
  return segs.join('/');
}

export const DEMO_ASIDE_ORIGIN: string = 'aside';
export const DEMO_SIDE_TEXT_MAX: number = 32000;
export const DEMO_ENGINE_SWITCH_KIND: string = 'engine-switch';
export function demoAsideSupportedEngine(agent: string, launcher: string, sourceKind: string): boolean {
  if ((sourceKind || '').trim() === 'runtime') return false;
  const candidate = (agent || launcher || '').trim().toLowerCase().replace(/[\s._-]+/g, '');
  return !candidate || candidate.startsWith('claude') || candidate.startsWith('codex');
}

export const DEMO_TODOS_V2_AUTO_SEEN: string[] = ['off', 'subtasks', 'all_autonomous'];
export const DEMO_TODOS_V2_REVIEW_SLA: number[] = [0, 12, 24, 48];
export const DEMO_TODOS_V2_CAN_WAIT_SLA: number[] = [0, 24, 48, 72];
export const DEMO_TODOS_V2_DIGEST_WINDOW: number[] = [0, 30, 60, 120];
export const DEMO_QUIET_RE: RegExp = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/;

export interface DemoCronCheck {
  valid: boolean;
  normalized: string;
  error: string;
}

export interface DemoTodosV2AttentionPrefs {
  readonly todos_v2_auto_seen: string;
  readonly todos_v2_pending_review_sla_hours: number;
  readonly todos_v2_can_wait_sla_hours: number;
  readonly todos_v2_fold_children: boolean;
  readonly todos_v2_quiet_hours: string;
  readonly todos_v2_digest_window_minutes: number;
}

export function validDemoQuietHours(raw: string): boolean {
  if (raw === '') return true;
  const m = DEMO_QUIET_RE.exec(raw);
  return !!m && `${m[1]}:${m[2]}` !== `${m[3]}:${m[4]}`;
}

export function mergeDemoLabsSeen(existing: string[], additions: string[]): string[] {
  const out = existing.slice();
  for (const id of additions) {
    const clean = id.trim();
    if (clean && !out.includes(clean)) out.push(clean);
  }
  return out;
}

export function demoValidSpaceSlug(slug: string): boolean {
  if (!slug || slug.length < 2 || slug.length > 32) return false;
  if (!/^[a-z][a-z0-9-]{1,31}$/.test(slug)) return false;
  return !['main', 'health', 'assistant', 'guest', 'spaces', 'tracks'].includes(slug);
}

export function demoManagedBlocks(content: string): string[] {
  const blocks: string[] = [];
  const head = '<!-- persona:managed:';
  const tail = ':begin -->';
  let search = 0;
  while (true) {
    const begin = content.indexOf(head, search);
    if (begin < 0) break;
    let i = begin + head.length;
    while (i < content.length && /[a-z0-9_-]/.test(content.charAt(i))) i++;
    if (i <= begin + head.length || !content.startsWith(tail, i)) {
      search = begin + 1;
      continue;
    }
    const name = content.slice(begin + head.length, i);
    const endMarker = '<!-- persona:managed:' + name + ':end -->';
    const endAt = content.indexOf(endMarker, i + tail.length);
    const stop = endAt >= 0 ? endAt + endMarker.length : content.length;
    blocks.push(content.slice(begin, stop));
    search = stop;
  }
  return blocks;
}

export function demoSameManagedBlocks(before: string, after: string): boolean {
  const a = demoManagedBlocks(before);
  const b = demoManagedBlocks(after);
  return a.length === b.length && a.every((v: string, idx: number) => v === b[idx]);
}

export function demoValidApprovalPhrases(phrases: string[]): boolean {
  if (phrases.length > 8) return false;
  const seen = new Set<string>();
  for (const phrase of phrases) {
    if (!phrase || phrase.trim() !== phrase || Array.from(phrase).length > 32 || seen.has(phrase)) return false;
    seen.add(phrase);
  }
  return true;
}

export const DEMO_PERSONAL_TODO_FIELDS: string[] = [
  'id', 'title', 'notes', 'created_at', 'updated_at', 'done_at', 'due_at', 'due_date', 'remind_at', 'reminded_at',
  'priority', 'someday_until', 'restored_at', 'schedule_only', 'section', 'checklist', 'handoffs', 'linked_tasks'
];

export const DEMO_INFO_CATEGORIES: readonly string[] = ['health', 'finance', 'relationships', 'emotion', 'legal_id'];

const DEMO_SHA256_K: readonly number[] = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
];

export function demoSha256Hex(text: string): string {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) { cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00); i++; }
    }
    if (cp < 0x80) bytes.push(cp);
    else if (cp < 0x800) bytes.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    else if (cp < 0x10000) bytes.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    else bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
  }
  const input = new Uint8Array(bytes);
  const paddedLen = Math.ceil((input.length + 9) / 64) * 64;
  const msg = new Uint8Array(paddedLen);
  msg.set(input, 0);
  msg[input.length] = 0x80;
  const dv = new DataView(msg.buffer);
  dv.setUint32(paddedLen - 8, Math.floor((input.length * 8) / 0x100000000) >>> 0, false);
  dv.setUint32(paddedLen - 4, (input.length * 8) >>> 0, false);
  let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a;
  let h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19;
  const w = new Uint32Array(64);
  const rotr = (v: number, b: number): number => ((v >>> b) | (v << (32 - b))) >>> 0;
  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) w[i] = dv.getUint32(offset + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = (rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3)) >>> 0;
      const s1 = (rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10)) >>> 0;
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
    for (let i = 0; i < 64; i++) {
      const s1 = (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) >>> 0;
      const ch = ((e & f) ^ (~e & g)) >>> 0;
      const t1 = (h + s1 + ch + DEMO_SHA256_K[i] + w[i]) >>> 0;
      const s0 = (rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) >>> 0;
      const maj = ((a & b) ^ (a & c) ^ (b & c)) >>> 0;
      const t2 = (s0 + maj) >>> 0;
      h = g; g = f; f = e; e = (d + t1) >>> 0; d = c; c = b; b = a; a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
  }
  return [h0, h1, h2, h3, h4, h5, h6, h7].map((v: number): string => v.toString(16).padStart(8, '0')).join('');
}

export function demoWatchWordsMap(lang: string): Record<string, string> {
  if (lang === 'zh-Hans') {
    return {
      't1': 'Alice 发来的发票邮件',
      't2': '团队群里的账单问题',
      't3': '发布 PR 的检查结果',
      't4': '旅行订阅里的降价',
      'mail': '邮件 · 收件箱',
      'lark': '飞书聊天 · 团队群',
      'github': 'GitHub · example/weather-app · PR #42',
      'sub': '订阅 · feeds.example.com',
      'from': '发件人：{value}',
      'kw': '关键词：{value}',
      'notify': '直接发通知',
      'wake': '让助手读了再跟进',
      'standing': '一直有效，直到关掉',
      'once': '只触发一次',
      'active': '正在盯',
      'paused': '已暂停',
      'completed': '已触发',
      'travel': '旅行',
      'do': '总结是谁问的、需要什么'
    };
  }
  if (lang === 'ja') {
    return {
      't1': 'Aliceからの請求書メール',
      't2': 'チームチャットの請求に関する質問',
      't3': 'リリースPRのチェック結果',
      't4': '旅行フィードの値下げ情報',
      'mail': 'メール · 受信トレイ',
      'lark': 'Larkチャット · チーム',
      'github': 'GitHub · example/weather-app · PR #42',
      'sub': '購読 · feeds.example.com',
      'from': '送信元：{value}',
      'kw': 'キーワード：{value}',
      'notify': '直接通知する',
      'wake': 'アシスタントが確認して対応する',
      'standing': 'オフにするまでずっと有効',
      'once': '1 回のみ',
      'active': '見守り中',
      'paused': '一時停止',
      'completed': '通知済み',
      'travel': '旅行',
      'do': '誰が何を求めているかをまとめる'
    };
  }
  return {
    't1': 'Mail from Alice about invoices',
    't2': 'Billing questions in the team chat',
    't3': 'Checks on the release pull request',
    't4': 'Price drops on the travel feed',
    'mail': 'Mail · Inbox',
    'lark': 'Lark chat · Team chat',
    'github': 'GitHub · example/weather-app · PR #42',
    'sub': 'Subscription · feeds.example.com',
    'from': 'From {value}',
    'kw': 'Keywords: {value}',
    'notify': 'Notify me directly',
    'wake': 'Ask Persona to read and follow up',
    'standing': 'Always on until turned off',
    'once': 'Once',
    'active': 'Watching',
    'paused': 'Paused',
    'completed': 'Triggered',
    'travel': 'Travel',
    'do': 'Summarize who asked and what they need'
  };
}

export function demoTranslateSegmentText(source: string, target: string): string {
  const family = target.split(/[-_]/)[0].toLowerCase();
  const mapZh: Record<string, string> = {
    'Ready to explore the local Persona demo. Messages stay on this device and do not reach an agent or service.':
      '已准备好体验本地 Persona 演示。消息仅保留在此设备上，不会发送至任何智能体或服务。',
    'What you can preview offline': '离线可预览的功能',
    '**Agents & Live Workbench** — inspect rich Markdown reports, code blocks, diffs, files, and terminal output':
      '**智能体与实时工作台** — 查看富文本 Markdown 报告、代码块、Diff、文件与终端输出',
    '**Needs You Queue** — approve or decline the open release plan in *Review release checks*':
      '**待你处理队列** — 在「核对发布检查」中批准或拒绝待定发布计划',
    '**Machines & Quota** — browse live-shaped CPU, memory, per-core load, and subscription windows':
      '**机器与配额** — 浏览实时形态的 CPU、内存、每核负载与订阅窗口',
    '**Inbox & To-Dos** — reply to sample threads, hand off items, or complete tasks':
      '**收件箱与待办** — 回复示例线索、转交事项或完成任务',
    'Start with the release checks, then confirm the changelog and open issues.':
      '先检查发布验证项，再确认更新日志与未关闭问题。',
    'Area': '领域', 'Status': '状态', 'Notes': '说明',
    'Host tests': '主机测试', 'Pass': '通过', '42/42 suites green': '42/42 套件全部通过',
    'Diff review': '变更审查', 'Needs You': '待你处理', 'Awaiting plan sign-off': '等待计划签核',
    'Docs': '文档', 'Working': '处理中', 'Changelog draft in progress': '更新日志草稿编写中'
  };
  const mapJa: Record<string, string> = {
    'Ready to explore the local Persona demo. Messages stay on this device and do not reach an agent or service.':
      'ローカルの Persona デモを始める準備が整いました。メッセージはこの端末内に留まり、外部には送信されません。',
    'What you can preview offline': 'オフラインで確認できる項目',
    'Start with the release checks, then confirm the changelog and open issues.':
      'リリースチェックから始め、変更履歴と未解決課題を確認してください。'
  };
  if (family === 'zh' && mapZh[source]) return mapZh[source];
  if (family === 'ja' && mapJa[source]) return mapJa[source];
  if (family === 'zh') return '[译 · ' + target + '] ' + source;
  if (family === 'ja') return '[訳 · ' + target + '] ' + source;
  return '[' + target + '] ' + source;
}
