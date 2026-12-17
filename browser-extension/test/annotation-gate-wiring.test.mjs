import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

// Source-level wiring guards for the Dia/Mac regression that pure logic tests
// cannot reach: the content gate was AND-ing the unrelated text-selection
// floating-button switch, and the popup CTA closed unconditionally so a blocked
// or undelivered start looked like "button does nothing".
const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const content = readFileSync(join(root, "content.js"), "utf8");
const popup = readFileSync(join(root, "popup.js"), "utf8");
const annotationMode = readFileSync(join(root, "annotation-mode.js"), "utf8");

test("picker gate is independent of the text-selection floating-button switch", () => {
  // Slice the actual gate function body and forbid ANY reference to the
  // unrelated selection-button flag, so both the old `&& showSelectionButton
  // !== false` form and an equivalent `|| showSelectionButton === false` are
  // caught (mutation-verified).
  const start = content.indexOf("function annotationGateState()");
  assert.ok(start >= 0, "annotationGateState must exist");
  const body = content.slice(start, content.indexOf("function annotationAllowedOnPage", start));
  assert.ok(body.length > 0);
  assert.doesNotMatch(body, /showSelectionButton/);
  // The gate feeds only its own switch plus the URL decision (called directly or
  // through a local `gate` alias of PersonaAnnotationLogic.annotationGate).
  assert.match(body, /\b(?:annotationGate|gate)\(\{\s*annotateEnabled,\s*urlAllowed\s*\}\)/);
});

test("popup CTA closes only after res.ok and renders a retryable failure otherwise", () => {
  assert.match(popup, /if\s*\(\s*res\.ok\s*\)\s*\{[\s\S]{0,120}?window\.close\(\)/);
  assert.match(popup, /showPickerStatus/);
  assert.match(popup, /pickElementRetry/);
  // The old unconditional close inside the sendMessage callback is gone: there
  // must be no `() => { ... window.close() }` that ignores the response.
  assert.doesNotMatch(popup, /sendMessage\([^)]*popup\.pickElementBtn\.message[\s\S]{0,200}?\(\)\s*=>\s*\{[^}]*window\.close\(\)/);
});

test("popup starts with no page tool selected or advertised and keeps one-shot comments available", () => {
  const html = readFileSync(join(root, "popup.html"), "utf8");
  assert.doesNotMatch(html, /type="checkbox"[^>]*\bchecked/);
  assert.match(html, /id="pick-element-btn"[^>]*\bhidden/);
  assert.doesNotMatch(html, /class="shortcut(?:-line|s-hint)"(?![^>]*\bhidden)/);
  assert.match(html, /id="comment-selection-form"[\s\S]*?type="submit"/);
  assert.match(popup, /pickElementBtn.hidden = !toggleAnnotateBtn.checked/);
  assert.match(popup, /const enabled = toggleInPageHotkeys.checked/);
  assert.match(popup, /shortcutToggleKeys.closest\(".shortcut-line"\).hidden = !enabled/);
});

test("quick annotation and text selection use the same frozen delivery as drafts", () => {
  assert.match(annotationMode, /const sender = drafts\.sender\(\)/);
  assert.match(content, /let quickSend = drafts\.sender\(\)/);
});

test("health capability treats a missing features list as unknown (P1 public /health)", async () => {
  // Behavioral guard via the real ESM hub-client, not just source text.
  const { checkHubHealth } = await import("../lib/hub-client.js");
  const noFeatures = await checkHubHealth("https://persona.example.com", {
    fetchFn: async () => new Response(JSON.stringify({ ok: true }), { status: 200 }),
  });
  assert.equal(noFeatures.browserQrLogin, "unknown");
  assert.equal(noFeatures.supportsBrowserQrLogin, true);
  const explicitNo = await checkHubHealth("http://lan-hub:18660", {
    fetchFn: async () => new Response(JSON.stringify({ ok: true, features: ["x"] }), { status: 200 }),
  });
  assert.equal(explicitNo.supportsBrowserQrLogin, false);
});
