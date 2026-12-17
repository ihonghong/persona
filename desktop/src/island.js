// The island page (#7669): draws what the shell sends (island-model.ts islandView) and reports the pointer, a clicked
// row and a live row's action (#21418). Words come already in the person's language; they are set as text, never as
// markup.
const SVG = "http://www.w3.org/2000/svg";
const root = document.querySelector("#island");
const sides = [document.querySelector("#left"), document.querySelector("#right")];
const list = document.querySelector("#list");

function mark(state) {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("class", "mark");
  svg.setAttribute("aria-hidden", "true");
  const use = document.createElementNS(SVG, "use");
  use.setAttribute("href", `#${state}`);
  svg.append(use);
  return svg;
}

function drawSide(element, side) {
  element.replaceChildren();
  element.hidden = !side;
  if (!side) return;
  element.dataset.state = side.category;
  const count = document.createElement("span");
  count.className = "count";
  count.textContent = side.count > 9999 ? "9999+" : String(side.count);
  element.append(mark(side.category), count);
}

/** @param {import("./island-model.js").IslandRow} item */
function row(item) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "row";
  button.dataset.state = item.state;
  button.setAttribute("aria-label", [item.title, item.label, item.line].filter(Boolean).join(", "));
  const words = document.createElement("span");
  words.className = "words";
  const title = document.createElement("span");
  title.className = "title";
  title.textContent = item.title;
  const meta = document.createElement("span");
  meta.className = "meta";
  const label = document.createElement("span");
  label.className = "label";
  label.textContent = item.label;
  meta.append(label);
  if (item.line) meta.append(` · ${item.line}`);
  words.append(title, meta);
  button.append(mark(item.state), words);
  button.addEventListener("click", () => window.islandShell.open(item.route));
  return button;
}

// Calls and meetings (#21418): a call's clock is the page's own, ticking from when the call started; every element
// with data-since shows it.
function clock(since) {
  const all = Math.max(0, Math.floor((Date.now() - since) / 1000));
  const two = n => String(n).padStart(2, "0");
  const rest = `${two(Math.floor((all % 3600) / 60))}:${two(all % 60)}`;
  return all >= 3600 ? `${Math.floor(all / 3600)}:${rest}` : rest;
}
function tick() {
  for (const element of document.querySelectorAll("[data-since]")) element.textContent = clock(Number(element.dataset.since));
}
setInterval(tick, 1000);

const LIVE_MARK = { ring: "call", call: "call", recording: "rec" };

function drawLiveSide(element, live) {
  element.replaceChildren();
  element.hidden = false;
  element.dataset.state = live.kind;
  element.append(mark(LIVE_MARK[live.kind]));
  if (live.since) {
    const time = document.createElement("span");
    time.className = "count";
    time.dataset.since = String(live.since);
    time.textContent = clock(live.since);
    element.append(time);
  }
}

/** @param {import("./island-model.js").IslandLiveRow} item */
function liveRow(item) {
  const box = document.createElement("div");
  box.className = "row live";
  box.dataset.state = item.kind;
  const open = document.createElement("button");
  open.type = "button";
  open.className = "open";
  open.setAttribute("aria-label", [item.title, item.line].filter(Boolean).join(", "));
  const words = document.createElement("span");
  words.className = "words";
  const title = document.createElement("span");
  title.className = "title";
  title.textContent = item.title;
  const meta = document.createElement("span");
  meta.className = "meta";
  if (item.since) {
    meta.dataset.since = String(item.since);
    meta.textContent = clock(item.since);
  } else meta.textContent = item.line;
  words.append(title, meta);
  open.append(mark(LIVE_MARK[item.kind]), words);
  open.addEventListener("click", () => window.islandShell.live("open"));
  const acts = document.createElement("span");
  acts.className = "acts";
  for (const { action, label, tone } of item.buttons) {
    const button = document.createElement("button");
    button.type = "button";
    button.className = "act";
    button.dataset.tone = tone;
    button.textContent = label;
    button.addEventListener("click", () => window.islandShell.live(action));
    acts.append(button);
  }
  box.append(open, acts);
  return box;
}

window.islandShell.onView(view => {
  root.dataset.notch = view.notch ? "yes" : "no";
  root.dataset.open = view.open ? "yes" : "no";
  root.style.setProperty("--bar", `${view.bar}px`);
  root.setAttribute("aria-label", view.summary || "Persona");
  if (view.liveSide) drawLiveSide(sides[0], view.liveSide);
  else drawSide(sides[0], view.sides[0]);
  drawSide(sides[1], view.sides[1]);
  list.hidden = !view.open;
  list.replaceChildren(...(view.open ? [...(view.live ?? []).map(liveRow), ...view.rows.map(row)] : []));
});

root.addEventListener("mouseenter", () => window.islandShell.hover(true));
root.addEventListener("mouseleave", () => window.islandShell.hover(false));
