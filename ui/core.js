"use strict";
// Shared helpers. Everything from friends (names, file names, messages) goes
// into the page with textContent only.
const $ = (id) => document.getElementById(id);

// Inside the Android app the page is the whole app, and Java does a few things
// for it (file picker, share sheet, clipboard). Absent on PCs.
const ANDROID = !!window.CourierAndroid;
const wide = window.matchMedia("(min-width: 900px)");
const xwide = window.matchMedia("(min-width: 1200px)");
const isDesk = () => !ANDROID && wide.matches;

const store = {
  get(k, d) { try { const v = localStorage.getItem("courier." + k); return v === null ? d : v; } catch { return d; } },
  set(k, v) { try { localStorage.setItem("courier." + k, v); } catch { /* sandboxed */ } },
};

async function api(method, path, body) {
  const r = await fetch(path, {
    method,
    headers: { "X-Courier": "1", "Content-Type": "application/json" },
    body: body ? JSON.stringify(body) : undefined,
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) { const e = new Error(j.error || r.statusText); e.retry = !!j.retry; e.status = r.status; throw e; }
  return j;
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const qk = (key) => encodeURIComponent(key);

// ---------- words and numbers ----------
const fmtSize = (n) => {
  n = n || 0;
  if (n < 1024) return n + " B";
  const u = ["KB", "MB", "GB", "TB"]; let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return n.toFixed(n < 10 ? 1 : 0) + " " + u[i];
};
const fmtLeft = (sec) => {
  if (!isFinite(sec) || sec < 0) return "";
  if (sec < 60) return "less than a minute left";
  if (sec < 3600) return "about " + Math.round(sec / 60) + " min left";
  const h = Math.floor(sec / 3600), m = Math.round((sec % 3600) / 60);
  return "about " + h + " h" + (m ? " " + m + " min" : "") + " left";
};
const hhmm = (t) => new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
const dayKey = (t) => new Date(t).toDateString();
const dayName = (t) => {
  const d = new Date(t), y = new Date(); y.setDate(y.getDate() - 1);
  if (d.toDateString() === new Date().toDateString()) return "Today";
  if (d.toDateString() === y.toDateString()) return "Yesterday";
  return d.toLocaleDateString([], { weekday: "long", day: "numeric", month: "long" });
};
const plural = (n, w) => n + " " + w + (n === 1 ? "" : "s");

// ---------- DOM ----------
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const SVG = "http://www.w3.org/2000/svg";
function icon(name, cls) {
  const s = document.createElementNS(SVG, "svg"), u = document.createElementNS(SVG, "use");
  s.setAttribute("class", "ic" + (cls ? " " + cls : ""));
  s.setAttribute("aria-hidden", "true");
  u.setAttribute("href", "#i-" + name);
  s.append(u);
  return s;
}
function setIcon(svg, name) { const u = svg.firstElementChild, h = "#i-" + name; if (u.getAttribute("href") !== h) u.setAttribute("href", h); }
const setText = (e, t) => { t = t == null ? "" : String(t); if (e.textContent !== t) e.textContent = t; };
const show = (e, on) => e.classList.toggle("hidden", !on);
const setClass = (e, c) => { if (e.className !== c) e.className = c; };

// Keeps one node per item, updating in place so that focus, scroll position and
// the button under a finger survive a refresh.
function reconcile(box, items, keyOf, make, update) {
  const have = box._nodes || (box._nodes = new Map());
  const keys = new Set(items.map(keyOf));
  for (const [k, n] of have) if (!keys.has(k)) { n.remove(); have.delete(k); }
  let ref = box.firstElementChild;
  for (const it of items) {
    const k = keyOf(it);
    let n = have.get(k);
    if (!n) { n = make(it); have.set(k, n); }
    update(n, it);
    if (n === ref) ref = ref.nextElementSibling;
    else box.insertBefore(n, ref);
  }
}
// A row of buttons described by [{label, fn, cls}].
function actionRow(box, actions) {
  reconcile(box, actions, (a) => a.label, (a) => {
    const b = el("button", "btn small " + (a.cls || "ghost"), a.label);
    b.onclick = (e) => { e.stopPropagation(); b._fn(); };
    return b;
  }, (b, a) => { b._fn = a.fn; });
}

// Links in messages: http and https only, built as nodes.
function linkify(box, text) {
  if (box._text === text) return;
  box._text = text;
  box.replaceChildren();
  let last = 0;
  for (const m of text.matchAll(/\bhttps?:\/\/[^\s<>"']+/gi)) {
    const url = m[0].replace(/[.,;:!?)\]}]+$/, "");
    const a = el("a", "", url);
    a.href = url; a.target = "_blank"; a.rel = "noopener noreferrer";
    a.onclick = (e) => e.stopPropagation();
    box.append(text.slice(last, m.index), a);
    last = m.index + url.length;
  }
  box.append(text.slice(last));
}

// ---------- toasts and dialogs ----------
function toast(text, bad) {
  const box = $("toasts"), t = el("div", "toast" + (bad ? " bad" : ""), text);
  box.append(t);
  // Re-opening puts it above any modal dialog.
  try { if (box.matches(":popover-open")) box.hidePopover(); box.showPopover(); } catch { /* old web view */ }
  setTimeout(() => { t.remove(); if (!box.firstChild) { try { box.hidePopover(); } catch { } } }, bad ? 6000 : 2600);
}
const fail = (prefix) => (e) => toast(prefix ? prefix + e.message : e.message, true);

function openDialog(d) {
  if (d.open) return;
  d._from = document.activeElement;
  d.showModal();
}
function closeDialog(d) {
  if (!d.open) return;
  d.close();
  if (d._from && d._from.isConnected) d._from.focus({ preventScroll: true });
  d._from = null;
}

let askDone = null;
function answer(v) {
  const done = askDone; askDone = null;
  closeDialog($("ask"));
  if (done) done(v);
}
function askDialog({ title, body, ok, danger, input }) {
  if (askDone) answer(null);
  setText($("askTitle"), title);
  setText($("askBody"), body || "");
  setText($("askOk"), ok || "OK");
  setClass($("askOk"), "btn" + (danger ? " destructive" : ""));
  show($("askInput"), input !== undefined);
  $("askInput").value = input || "";
  openDialog($("ask"));
  (input !== undefined ? $("askInput") : danger ? $("askNo") : $("askOk")).focus();
  return new Promise((r) => (askDone = r));
}
const confirmDialog = async (o) => (await askDialog(o)) !== null;
$("askOk").onclick = () => answer($("askInput").value);
$("askNo").onclick = () => answer(null);
$("ask").oncancel = (e) => { e.preventDefault(); answer(null); };
$("askInput").onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); answer($("askInput").value); } };

// A sheet of free content (slides up on phones).
function openSheet(title, ...nodes) {
  const d = $("sheet"), head = el("div", "sheethead"), x = el("button", "iconbtn");
  x.setAttribute("aria-label", "Close"); x.append(icon("x")); x.onclick = closeSheet;
  head.append(el("h2", "", title), x);
  d.setAttribute("aria-label", title);
  d.replaceChildren(head, ...nodes);
  openDialog(d);
}
function closeSheet() { closeDialog($("sheet")); $("sheet").replaceChildren(); }
$("sheet").oncancel = (e) => { e.preventDefault(); closeSheet(); };
for (const id of ["sheet", "ask"]) $(id).addEventListener("click", (e) => {
  const d = $(id), r = d.getBoundingClientRect();
  if (e.target === d && (e.clientY < r.top || e.clientY > r.bottom || e.clientX < r.left || e.clientX > r.right)) id === "ask" ? answer(null) : closeSheet();
});

// ---------- clipboard ----------
async function writeClipboard(text) {
  if (ANDROID) return window.CourierAndroid.copy(text);
  try { await navigator.clipboard.writeText(text); }
  catch {
    const t = el("textarea", "offscreen", text); (document.querySelector("dialog[open]") || document.body).append(t); t.select();
    const ok = document.execCommand("copy"); t.remove();
    if (!ok) throw new Error("copy failed");
  }
}
const copyText = (text, what) => writeClipboard(text).then(() => toast((what || "Copied") + " to the clipboard"), () => toast("Couldn't copy", true));

// ---------- shared state ----------
let S = null;                    // last state from the engine
const hist = new Map();          // id -> history entry
let histRev = 0, histReset = null;
const view = { screen: "home", key: null, tab: "chat" };
const friend = (key) => (S && S.friends.find((f) => f.key === key)) || null;
// Pinned first, otherwise in the engine's order.
const friendsSorted = () => (S ? [...S.friends].sort((a, b) => !!b.pinned - !!a.pinned) : []);
const friendIcon = (f) => f.icon || "person";
const statusText = (f) => f.pending ? "Connecting…" : f.online ? (f.via === "relay" ? "Online through the relay" : "Online") : "Offline. Courier isn't open there.";
