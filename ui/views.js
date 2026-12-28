"use strict";
// Connections list, one connection, its details, history and settings.

// ---------- what a history entry looks like ----------
const canOpenEntry = (it) => it.kind === "file" && it.dir === "in" && it.ok && (ANDROID ? true : it.canOpen);
function openEntry(it) {
  if (ANDROID) {
    const a = window.CourierAndroid;
    return a.openFile && it.path ? a.openFile(it.path) : a.openReceived();
  }
  api("POST", "/api/history/open?id=" + it.id).catch(fail());
}
const entryTitle = (it) => it.kind === "text" ? it.text || it.name
  : it.kind === "pair" ? "Connected" : it.kind === "sync" ? "Shared folder: " + it.name : it.name;
const entrySize = (it) => it.kind !== "file" ? "" : (it.count > 1 ? plural(it.count, "file") + " · " : "") + fmtSize(it.size);
const failText = (it) => (it.dir === "in" ? "Didn't arrive" : "Not sent") + (it.error ? ": " + it.error : "");
const entryIcon = (it) => it.kind === "text" ? (it.dir === "in" ? "down" : "up") : it.kind === "pair" ? "people" : it.kind === "sync" ? "sync" : it.name.endsWith("/") ? "folder" : "file";
const sortedHistory = () => [...hist.values()].sort((a, b) => (a.time < b.time ? -1 : a.time > b.time ? 1 : a.id - b.id));

// ---------- connections list (phone screen and desktop sidebar) ----------
function makeRow(f) {
  const li = el("li", "conn"), main = el("button", "connmain"), av = el("span", "avatar"), who = el("span", "who");
  li._av = icon("person"); li._dot = el("i", "dot");
  av.append(li._av, li._dot);
  li._name = el("span", "name"); li._sub = el("span", "meta");
  li._bar = el("span", "bar"); li._fill = el("span", "fill"); li._bar.append(li._fill);
  who.append(li._name, li._sub, li._bar);
  li._pct = el("span", "pct"); li._badge = el("i", "badge"); li._pin = icon("pin", "pinmark");
  main.append(av, who, li._pin, li._pct, li._badge);
  main.onclick = () => go("conn", li._key);
  li._send = el("button", "iconbtn quick"); li._send.append(icon("send"));
  li._send.onclick = () => pickFiles(li._key);
  li.append(main, li._send);
  li._main = main;
  wireRowDrop(li);
  return li;
}
function updateRow(li, f) {
  li._key = f.key;
  li.classList.toggle("pinned", !!f.pinned);
  li.classList.toggle("current", view.screen === "conn" && view.key === f.key);
  setIcon(li._av, friendIcon(f));
  li._dot.classList.toggle("on", !!f.online && !f.pending);
  setText(li._name, f.name);
  const t = transferSummary(f.key);
  let sub = statusText(f);
  if (!f.pending) {
    const last = lastByKey.get(f.key);
    if (t) sub = t.label;
    else if (f.online && last && last.kind !== "pair") sub = (last.dir === "out" ? "You: " : "") + entryTitle(last).split("\n")[0];
    else if (!f.online) sub = "Offline. Courier isn't open there.";
  }
  setText(li._sub, sub);
  show(li._bar, !!t);
  if (t) paintBar(li._bar, li._fill, t.pct, t.dir, t.moving);
  setText(li._pct, t && t.pct != null ? Math.floor(t.pct * 100) + "%" : "");
  setText(li._badge, f.unread || "");
  show(li._badge, f.unread > 0);
  show(li._pin, !!f.pinned);
  li._main.setAttribute("aria-label", `${f.name}. ${sub}${f.unread ? `. ${f.unread} new` : ""}`);
  li._send.setAttribute("aria-label", "Send files to " + f.name);
  li._send.disabled = ANDROID && f.pending;
}
let lastByKey = new Map();
function renderLists() {
  const all = friendsSorted();
  lastByKey = new Map();
  for (const it of sortedHistory()) lastByKey.set(it.key, it);
  const search = $("sideSearch");
  show(search, all.length > 8);
  const q = all.length > 8 ? search.value.trim().toLowerCase() : "";
  reconcile($("list"), all, (f) => f.key, makeRow, updateRow);
  reconcile($("sideList"), all.filter((f) => !q || f.name.toLowerCase().includes(q)), (f) => f.key, makeRow, updateRow);
  show($("noFriends"), !all.length);
}
$("sideSearch").oninput = () => S && renderLists();

// ---------- one connection ----------
const PAGE = 150;
let shown = PAGE, tlKey = null, tlLastId = 0;
const drafts = new Map(), sendErrors = new Map();
const nearBottom = () => { const t = $("timeline"); return t.scrollHeight - t.scrollTop - t.clientHeight < 80; };
const toBottom = () => { const t = $("timeline"); t.scrollTop = t.scrollHeight; show($("jump"), false); };

function makeEntry(x) {
  if (x.day) return el("div", "day", x.day);
  const it = x.it, n = el("article");
  if (it.kind === "pair") {
    n.className = "note";
    n._title = el("p");
    const b = el("button", "btn ghost", "Rename and pick an icon");
    b.onclick = () => openDetails(n._it.key);
    n.append(n._title, b);
    return n;
  }
  const bubble = el("div", "bubble");
  n._ic = icon("file"); n._body = el("div", "body"); n._title = el("div", it.kind === "text" ? "text" : "title");
  n._meta = el("div", "meta"); n._fail = el("div", "failtext"); n._acts = el("div", "btnrow");
  n._body.append(n._title, n._meta, n._fail, n._acts);
  bubble.append(n._ic, n._body);
  if (it.kind !== "text") bubble.onclick = () => { if (canOpenEntry(n._it)) openEntry(n._it); };
  n.append(bubble);
  return n;
}
function updateEntry(n, x) {
  if (x.day) return;
  const it = (n._it = x.it);
  if (it.kind === "pair") { setText(n._title, `You're connected with ${friend(it.key)?.name || it.friend}. Give them a name you'll recognize.`); return; }
  setClass(n, `entry ${it.dir === "out" ? "out" : "in"} ${it.kind}${it.ok ? "" : " failed"}${canOpenEntry(it) ? " openable" : ""}`);
  setIcon(n._ic, entryIcon(it));
  show(n._ic, it.kind !== "text");
  if (it.kind === "text") linkify(n._title, entryTitle(it)); else setText(n._title, entryTitle(it));
  setText(n._meta, [entrySize(it), hhmm(it.time)].filter(Boolean).join(" · "));
  setText(n._fail, it.ok ? "" : failText(it));
  show(n._fail, !it.ok);
  const acts = [];
  if (it.kind === "text") acts.push({ label: "Copy", fn: () => copyText(n._it.text || n._it.name, "Message copied") });
  else if (canOpenEntry(it)) acts.push({ label: ANDROID ? "Open" : "Show in folder", fn: () => openEntry(n._it) });
  actionRow(n._acts, acts);
  show(n._acts, acts.length > 0);
}

function renderTimeline(f) {
  const t = $("timeline"), fresh = tlKey !== f.key, stick = fresh || nearBottom();
  const all = sortedHistory().filter((it) => it.key === f.key);
  if (fresh) { tlKey = f.key; shown = PAGE; tlLastId = 0; $("tlItems").replaceChildren(); $("tlItems")._nodes = null; }
  const rows = [];
  let day = "";
  for (const it of all.slice(-shown)) {
    const d = dayKey(it.time);
    if (d !== day) { day = d; rows.push({ id: "day" + d, day: dayName(it.time) }); }
    rows.push({ id: it.id, it });
  }
  reconcile($("tlItems"), rows, (r) => r.id, makeEntry, updateEntry);
  show($("tlEmpty"), !all.length);
  const last = all.length ? all[all.length - 1].id : 0;
  if (stick) toBottom();
  else if (last !== tlLastId) show($("jump"), true);
  tlLastId = last;
}
$("timeline").onscroll = () => {
  const t = $("timeline");
  if (nearBottom()) show($("jump"), false);
  if (t.scrollTop < 80 && tlKey && [...hist.values()].filter((it) => it.key === tlKey).length > shown) {
    const from = t.scrollHeight - t.scrollTop;
    shown += PAGE;
    renderTimeline(friend(tlKey));
    t.scrollTop = t.scrollHeight - from;
  }
};
$("jump").onclick = toBottom;

function renderConn() {
  const f = friend(view.key);
  if (!f) return;
  setIcon($("cAvatar").firstElementChild || $("cAvatar").appendChild(icon("person")), friendIcon(f));
  setText($("cName"), f.name);
  setText($("cStatus"), statusText(f));
  setClass($("cStatus"), "meta" + (f.online && !f.pending ? " online" : ""));
  const tab = ANDROID ? "chat" : view.tab;
  show($("tabs"), !ANDROID);
  $("tabChat").setAttribute("aria-selected", String(tab === "chat"));
  $("tabShared").setAttribute("aria-selected", String(tab === "shared"));
  show($("pChat"), tab === "chat");
  show($("pShared"), tab === "shared");

  const sy = f.sync || {}, banner = [];
  if (f.pending) banner.push(`Waiting for ${f.name} to open Courier to finish connecting…`);
  if (ANDROID && (f.share || sy.remoteShare)) banner.push(`${f.name} shared a folder with you. Shared folders only work on PCs for now.`);
  if (!ANDROID && tab === "chat" && !f.share && sy.remoteShare) banner.push(`${f.name} shared a folder with you. See the Shared folder tab.`);
  setText($("cBanner"), banner.join(" "));
  show($("cBanner"), banner.length > 0);
  for (const b of document.querySelectorAll(".sendFiles, #plus")) b.disabled = ANDROID && f.pending;
  for (const b of document.querySelectorAll(".sendFolder")) show(b, !ANDROID);
  if (tab === "chat") renderTimeline(f);
  renderShare(f);
  setText($("sendErr"), sendErrors.get(f.key) || "");
  show($("sendErr"), sendErrors.has(f.key));
}

// Swaps the composer over to another connection without losing what was typed.
let draftKey = null;
function useDraft(key) {
  if (key === draftKey) return;
  draftKey = key;
  $("msg").value = drafts.get(key) || "";
  growMsg();
}
function growMsg() {
  const m = $("msg");
  m.style.height = "auto";
  if (m.value) m.style.height = Math.min(160, m.scrollHeight + 2) + "px";
  $("msgSend").disabled = !m.value.trim() || msgBusy;
}
let msgBusy = false;
async function sendMsg() {
  const key = draftKey, text = $("msg").value;
  if (!key || !text.trim() || msgBusy) return;
  msgBusy = true; $("msgSend").disabled = true;
  sendErrors.delete(key);
  try {
    await api("POST", "/api/text", { key, text });
    if (drafts.get(key) === text) drafts.delete(key);
    if (draftKey === key && $("msg").value === text) $("msg").value = "";
    await refresh();
    if (view.key === key) toBottom();
  } catch (e) { sendErrors.set(key, "Not sent: " + e.message); }
  msgBusy = false; growMsg(); changed();
}
$("msg").oninput = () => {
  if ($("msg").value.trim()) drafts.set(draftKey, $("msg").value); else drafts.delete(draftKey);
  if (sendErrors.delete(draftKey)) show($("sendErr"), false);
  growMsg();
};
$("msg").onkeydown = (e) => {
  // PCs: Enter sends, Shift+Enter makes a new line. Phones: Enter is a new line.
  if (e.key === "Enter" && (e.ctrlKey || e.metaKey || (isDesk() && !e.shiftKey && !e.isComposing))) { e.preventDefault(); sendMsg(); }
};
$("msgSend").onpointerdown = (e) => e.preventDefault(); // keep the keyboard up
$("msgSend").onclick = sendMsg;
$("plus").onclick = () => {
  const key = view.key;
  if (ANDROID) return pickFiles(key);
  const opt = (name, ic, fn) => {
    const b = el("button", "btn ghost big"); b.append(icon(ic), name);
    b.onclick = () => { closeSheet(); fn(key); };
    return b;
  };
  openSheet("Send", opt("Files", "file", pickFiles), opt("A folder", "folder", pickFolder));
};
for (const b of document.querySelectorAll(".sendFiles")) b.onclick = () => pickFiles(view.key);
for (const b of document.querySelectorAll(".sendFolder")) b.onclick = () => pickFolder(view.key);
$("back").onclick = () => go("home");
$("cInfo").onclick = () => openDetails(view.key);
for (const b of $("tabs").children) b.onclick = () => { view.tab = b.dataset.tab; changed(); };

// ---------- drag and drop (PCs) ----------
const hasFiles = (e) => !ANDROID && [...(e.dataTransfer?.types || [])].includes("Files");
async function takeDrop(e, key) { enqueue(key, filterJunk(await filesFromDrop(e.dataTransfer))); }
let dragDepth = 0;
const pane = $("scr-conn");
const overlay = (on) => { show($("dropOverlay"), on); if (on) setText($("dropText"), "Drop to send to " + (friend(view.key)?.name || "")); };
pane.addEventListener("dragenter", (e) => { if (!hasFiles(e)) return; e.preventDefault(); dragDepth++; overlay(true); });
pane.addEventListener("dragover", (e) => { if (hasFiles(e)) e.preventDefault(); });
pane.addEventListener("dragleave", (e) => { if (hasFiles(e) && --dragDepth <= 0) { dragDepth = 0; overlay(false); } });
pane.addEventListener("drop", (e) => { if (!hasFiles(e)) return; e.preventDefault(); e.stopPropagation(); dragDepth = 0; overlay(false); takeDrop(e, view.key); });
function wireRowDrop(li) {
  li.ondragover = (e) => { if (!hasFiles(e)) return; e.preventDefault(); li.classList.add("over"); };
  li.ondragleave = (e) => { if (!li.contains(e.relatedTarget)) li.classList.remove("over"); };
  li.ondrop = (e) => { if (!hasFiles(e)) return; e.preventDefault(); e.stopPropagation(); li.classList.remove("over"); takeDrop(e, li._key); go("conn", li._key); };
}
// Stop the browser from opening files dropped outside a drop zone.
window.addEventListener("dragover", (e) => e.preventDefault());
window.addEventListener("drop", (e) => { e.preventDefault(); dragDepth = 0; overlay(false); });

// ---------- shared folder ----------
function shareState(f) {
  const sy = f.sync || {};
  if (!f.share) return { label: "Not set up", cls: "", text: sy.remoteShare
    ? `${f.name} shared a folder with you. Choose where it should live on your PC (any folder or drive) and it'll fill up automatically.`
    : `Keep a folder (or a whole drive) mirrored with ${f.name}. They choose their own folder on their PC.` };
  let text = sy.message || "";
  switch (sy.state) {
    case "ok": return { label: "In sync", cls: "ok", text: plural(sy.files, "file") + (sy.lastSync ? ` · checked ${hhmm(sy.lastSync)}` : "") + (sy.conflicts ? ` · ${plural(sy.conflicts, "conflict")} kept as copies` : "") };
    case "syncing": return { label: "Syncing", cls: "busy", text };
    case "confirm": return { label: "Needs your OK", cls: "warn", text };
    case "error": return { label: "Paused", cls: "err", text };
    default: return { label: "Waiting", cls: "warn", text: text || "Starting…" };
  }
}
function renderShare(f) {
  if (ANDROID) return;
  const sy = f.sync || {}, s = shareState(f), on = !!f.share;
  setText($("shState"), s.label); setClass($("shState"), "pill " + s.cls);
  setText($("shMsg"), s.text);
  setText($("shPath"), on ? f.share.path : "");
  setText($("shChoose"), on ? "Change…" : sy.remoteShare ? "Choose where to put it…" : "Choose folder…");
  show($("shOpen"), on); show($("shStop"), on);
  show($("shNow"), on && sy.state !== "syncing"); show($("shConfirm"), on && sy.state === "confirm");
}

async function chooseShare(f) {
  const current = f.share ? f.share.path : "";
  let path;
  try {
    if (S.me.picker) {
      const r = await api("POST", "/api/pick-folder", { start: current || S.me.home, title: `Choose the folder or drive to keep in sync with ${f.name}` });
      if (r.cancelled) return;
      path = r.path;
    } else {
      const sep = S.me.home.includes("\\") ? "\\" : "/";
      path = await askDialog({ title: `Folder to keep in sync with ${f.name}`, body: "Type the full path.", ok: "Next", input: current || `${S.me.home}${sep}Courier Shared${sep}${f.name}` });
      if (!path) return;
    }
  } catch (e) { fail()(e); return; }
  if (/^[A-Za-z]:\\?$/.test(path) || path === "/") {
    if (!(await confirmDialog({ title: `Sync the whole drive ${path}?`, body: `Everything on it (except system folders) will be mirrored with ${f.name}, and their changes will be written to it.`, ok: "Continue", danger: true }))) return;
  }
  if (!(await confirmDialog({ title: `Keep this folder in sync with ${f.name}?`, body: `${path}\n\n• Files added, changed or deleted there will change on their PC too, and theirs on yours.\n• Deleted files go to a .courier-trash folder, never erased.\n• If you both edit the same file, both versions are kept.`, ok: "Keep in sync" }))) return;
  try { await api("POST", "/api/share", { key: f.key, path, ignore: (f.share && f.share.ignore) || [] }); refresh(); }
  catch (e) { toast("Can't use that folder: " + e.message, true); }
}
$("shChoose").onclick = () => { const f = friend(view.key); if (f) chooseShare(f); };
$("shOpen").onclick = () => api("POST", "/api/share/open?key=" + qk(view.key)).catch(fail());
$("shNow").onclick = async () => { await api("POST", "/api/share/sync?key=" + qk(view.key)).catch(fail()); setTimeout(refresh, 800); };
$("shConfirm").onclick = async () => {
  const key = view.key;
  if (!(await confirmDialog({ title: "Apply the deletions?", body: "The files will be moved to the .courier-trash folder inside your shared folder, so you can still get them back.", ok: "Apply deletions", danger: true }))) return;
  await api("POST", "/api/share/confirm?key=" + qk(key)).catch(fail()); refresh();
};
$("shStop").onclick = async () => {
  const f = friend(view.key);
  if (!f || !(await confirmDialog({ title: `Stop syncing with ${f.name}?`, body: "Your files stay where they are; changes just stop flowing. You can choose a folder again later.", ok: "Stop syncing", danger: true }))) return;
  await api("POST", "/api/share", { key: f.key, path: "" }).catch(fail()); refresh();
};

// ---------- details: a sheet on phones, a column on wide PCs ----------
function buildDetails(key) {
  const box = el("div", "details");
  const label = el("label", "", "Name"), name = el("input", "field"), err = el("div", "fieldmsg bad");
  name.maxLength = 60; name.autocomplete = "off"; label.append(name);
  let dirty = false;
  const edit = async (change) => { await api("POST", "/api/friends/edit", { key, ...change }); await refresh(); };
  const save = async () => {
    const v = name.value.trim(), f = friend(key);
    if (!dirty || !f) return;
    if (!v) { err.textContent = "Give this connection a name."; return; }
    dirty = false; err.textContent = "";
    if (v === f.name) return;
    try { await edit({ name: v }); toast("Saved"); } catch (e) { dirty = true; err.textContent = e.message; }
  };
  name.oninput = () => (dirty = true);
  name.onchange = save;
  name.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); save(); } };
  const icons = el("div", "icons");
  iconPicker(icons, "", (v) => edit({ icon: v }).catch(fail()));
  const pin = el("label", "check"), pinBox = el("input"); pinBox.type = "checkbox";
  pin.append(pinBox, el("span", "", "Pin to the top"));
  pinBox.onchange = () => edit({ pinned: pinBox.checked }).catch(fail());
  const fp = el("p", "mono"), fpHelp = el("p", "meta"), route = el("p"), shareSum = el("p");
  const open = el("button", "btn ghost", ANDROID ? "Open received files" : "Open received folder");
  open.onclick = openReceived;
  const remove = el("button", "btn ghost danger", "Remove connection");
  remove.onclick = async () => {
    const f = friend(key);
    if (!f || !(await confirmDialog({ title: `Remove ${f.name}?`, body: `They won't be able to send you files anymore${ANDROID ? "." : ", and folder sync with them stops (your files stay)."}`, ok: "Remove", danger: true }))) return;
    try { await api("POST", "/api/friends/remove?key=" + qk(key)); } catch (e) { fail()(e); return; }
    drafts.delete(key); closeSheet(); await refresh(); go("home");
  };
  const shareHead = el("h3", "", "Shared folder");
  box.append(label, err, icons, pin, el("h3", "", "Their safety code"), fp, fpHelp, el("h3", "", "Route"), route, shareHead, shareSum, open, remove);
  box._update = () => {
    const f = friend(key);
    if (!f) return;
    if (!dirty && document.activeElement !== name) name.value = f.name;
    paintPicker(icons, friendIcon(f));
    if (document.activeElement !== pinBox) pinBox.checked = !!f.pinned;
    setText(fp, f.fingerprint);
    setText(fpHelp, `It should match “Your safety code” in ${f.name}'s settings.` + (f.remoteName && f.remoteName !== f.name ? ` They call themselves ${f.remoteName}.` : ""));
    setText(route, !f.online ? "Offline right now." : f.via === "relay" ? "Through your relay." : f.via === "internet" ? "Direct, over the internet." : "Direct.");
    show(shareHead, !ANDROID); show(shareSum, !ANDROID);
    setText(shareSum, f.share ? `${shareState(f).label}: ${f.share.path}` : "Not set up.");
  };
  box._key = key;
  box._update();
  return box;
}
function openDetails(key) {
  if (isDesk() && xwide.matches && view.screen === "conn" && view.key === key) {
    const i = $("details").querySelector("input.field");
    if (i) { i.focus(); i.select(); }
    return;
  }
  openSheet("Details", buildDetails(key));
}
function renderDetails() {
  const col = $("details"), on = isDesk() && xwide.matches && view.screen === "conn" && !!friend(view.key);
  show(col, on);
  if (on && col.firstElementChild?._key !== view.key) col.replaceChildren(buildDetails(view.key));
  if (on) col.firstElementChild._update();
  const inSheet = $("sheet").querySelector(".details");
  if (inSheet) inSheet._update();
}
function openReceived() {
  if (ANDROID) return window.CourierAndroid.openReceived();
  api("POST", "/api/open").catch(fail());
}

// ---------- history ----------
let histFilter = "all", histShown = PAGE;
function makeHist(x) {
  if (x.day) return el("h2", "day", x.day);
  const n = el("div", "hrow"), main = el("button", "hmain"), who = el("span", "who");
  n._ic = icon("file"); n._title = el("span", "name"); n._meta = el("span", "meta"); n._fail = el("span", "failtext");
  who.append(n._title, n._meta, n._fail);
  main.append(n._ic, who);
  main.onclick = () => {
    const it = n._it;
    if (it.kind === "text") copyText(it.text || it.name, "Message copied");
    else if (canOpenEntry(it)) openEntry(it);
    else if (friend(it.key)) go("conn", it.key);
  };
  const x2 = el("button", "iconbtn"); x2.append(icon("x"));
  x2.setAttribute("aria-label", "Remove from history");
  x2.onclick = async () => {
    const id = n._it.id;
    try { await api("POST", "/api/history/delete?id=" + id); hist.delete(id); changed(); refresh(); } catch (e) { fail()(e); }
  };
  n.append(main, x2);
  return n;
}
function updateHist(n, x) {
  if (x.day) return;
  const it = (n._it = x.it);
  setClass(n, `hrow ${it.dir === "out" ? "out" : "in"}${it.ok ? "" : " failed"}`);
  setIcon(n._ic, entryIcon(it));
  setText(n._title, entryTitle(it).split("\n")[0]);
  const who = friend(it.key)?.name || it.friend;
  setText(n._meta, [(it.kind === "pair" || it.kind === "sync" ? "with " : it.dir === "in" ? "from " : "to ") + who, hhmm(it.time), entrySize(it)].filter(Boolean).join(" · "));
  setText(n._fail, it.ok ? "" : failText(it));
  show(n._fail, !it.ok);
}
function renderHistory() {
  const sel = $("histWho"), keys = new Map();
  for (const it of hist.values()) keys.set(it.key, it.friend);
  for (const f of S.friends) keys.set(f.key, f.name);
  const opts = [["", "Everyone"], ...keys];
  reconcile(sel, opts, (o) => o[0], () => el("option"), (n, o) => { n.value = o[0]; setText(n, o[1]); });
  const who = sel.value, q = $("histSearch").value.trim().toLowerCase();
  for (const b of $("histFilter").children) b.setAttribute("aria-pressed", String(b.dataset.f === histFilter));
  const found = sortedHistory().reverse().filter((it) =>
    (!who || it.key === who) &&
    (histFilter === "all" || (histFilter === "text" ? it.kind === "text" : it.kind === "file" && it.dir === histFilter)) &&
    (!q || (entryTitle(it) + " " + (friend(it.key)?.name || it.friend)).toLowerCase().includes(q)));
  const rows = [];
  let day = "";
  for (const it of found.slice(0, histShown)) {
    const d = dayKey(it.time);
    if (d !== day) { day = d; rows.push({ id: "day" + d, day: dayName(it.time) }); }
    rows.push({ id: it.id, it });
  }
  reconcile($("histList"), rows, (r) => r.id, makeHist, updateHist);
  show($("histMore"), found.length > histShown);
  show($("histEmpty"), !found.length);
  setText($("histEmpty"), hist.size ? "Nothing matches." : "Nothing yet since Courier was opened. Files and messages you send or receive show up here.");
  show($("histClear"), hist.size > 0);
  setText($("histClear"), who ? "Clear these" : "Clear history");
}
$("histSearch").oninput = () => { histShown = PAGE; changed(); };
$("histWho").onchange = () => { histShown = PAGE; changed(); };
for (const b of $("histFilter").children) b.onclick = () => { histFilter = b.dataset.f; histShown = PAGE; changed(); };
$("histMore").onclick = () => { histShown += PAGE; changed(); };
$("histClear").onclick = async () => {
  const who = $("histWho").value, name = who ? $("histWho").selectedOptions[0].textContent : "";
  if (!(await confirmDialog({ title: who ? `Clear history with ${name}?` : "Clear all history?", body: "Files on disk are kept. Only this list is emptied.", ok: "Clear", danger: true }))) return;
  try {
    await api("POST", "/api/history/clear" + (who ? "?key=" + qk(who) : ""));
    for (const [id, it] of hist) if (!who || it.key === who) hist.delete(id);
    changed(); refresh();
  } catch (e) { fail()(e); }
};

// ---------- settings ----------
const SETTINGS = [["setName", "name", "errName"], ["setDir", "receiveDir", "errDir"], ["setAdvertise", "advertise", "errAdv"]];
const savedValue = (field) => String(S.me[field] || "");
const dirtySettings = new Set();
async function saveSetting(id, field, errId) {
  const input = $(id), v = input.value.trim();
  if (!S || v === savedValue(field)) { dirtySettings.delete(id); $(errId).textContent = ""; return; }
  // Send the other two as saved, so one bad field doesn't block the rest.
  const body = { name: S.me.name, advertise: S.me.advertise || "", receiveDir: S.me.receiveDir, [field]: v };
  try {
    await api("POST", "/api/settings", body);
    dirtySettings.delete(id); $(errId).textContent = "";
    toast("Saved");
    refresh();
  } catch (e) { $(errId).textContent = e.message; }
}
for (const [id, field, errId] of SETTINGS) {
  $(id).oninput = () => dirtySettings.add(id);
  $(id).onchange = () => saveSetting(id, field, errId);
  $(id).onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); saveSetting(id, field, errId); } };
}
function renderSettings() {
  for (const [id, field] of SETTINGS) if (!dirtySettings.has(id) && document.activeElement !== $(id)) $(id).value = savedValue(field);
  setText($("myFp"), S.me.fingerprint);
  setText($("detected"), S.me.detected);
  setText($("port"), S.me.port);
  show($("browseDir"), !!S.me.picker);
  show($("autostartRow"), !!S.me.autostart?.supported);
  if (document.activeElement !== $("autostart")) $("autostart").checked = !!S.me.autostart?.enabled;
  if (S.me.tray) show($("notifyBtn"), false); // Windows notifications come from the tray
  renderRelay(S.me.relay);
  renderUpdate(S.update);
}
function renderRelay(r) {
  const st = $("relayStatus");
  setText(st, !r ? "" : r.connected ? `Connected to relay (${r.addrs[0]}). Friends can reach you from anywhere.`
    : `Can't reach relay ${r.addrs[0]}${r.error ? ": " + r.error : ""}. Retrying…`);
  setClass(st, "meta" + (r ? (r.connected ? " good" : " bad") : ""));
  show($("clearRelay"), !!r);
}
$("saveRelay").onclick = async () => {
  try { await api("POST", "/api/relay", { code: $("relayCode").value }); setText($("relayMsg"), "Saved. Connecting…"); $("relayCode").value = ""; refresh(); }
  catch (e) { setText($("relayMsg"), e.message); }
};
$("clearRelay").onclick = async () => {
  if (!(await confirmDialog({ title: "Remove the relay?", body: "Courier will only connect directly.", ok: "Remove", danger: true }))) return;
  await api("POST", "/api/relay", { code: "" }).catch(fail()); refresh();
};
$("browseDir").onclick = async () => {
  try {
    const r = await api("POST", "/api/pick-folder", { start: $("setDir").value, title: "Where should received files be saved?" });
    if (!r.cancelled) { $("setDir").value = r.path; dirtySettings.add("setDir"); saveSetting("setDir", "receiveDir", "errDir"); }
  } catch (e) { fail()(e); }
};
$("autostart").onchange = async () => {
  try { await api("POST", "/api/autostart", { enabled: $("autostart").checked }); toast("Saved"); }
  catch (e) { toast("Couldn't change that: " + e.message, true); }
  refresh();
};
$("openFolder").onclick = openReceived;
$("openFolderA").onclick = openReceived;

const applyTheme = (v) => { if (v === "auto") delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = v; };
if (ANDROID) applyTheme("dark");
else { $("theme").value = store.get("theme", "auto"); applyTheme($("theme").value); }
$("theme").onchange = () => { applyTheme($("theme").value); store.set("theme", $("theme").value); };
$("skipJunk").checked = store.get("skipJunk", "1") === "1";
$("skipJunk").onchange = () => store.set("skipJunk", $("skipJunk").checked ? "1" : "0");

$("quit").onclick = async () => {
  if (!(await confirmDialog({ title: "Quit Courier?", body: ANDROID ? "Friends can't send you files until you open it again." : "Friends can't send you files and folder sync stops until you start it again.", ok: "Quit", danger: true }))) return;
  await api("POST", "/api/quit").catch(() => {});
  stopped = true;
  document.body.replaceChildren(el("p", "stopped", ANDROID ? "Courier has stopped." : "Courier has stopped. You can close this tab.")); // the app closes itself
};

// ---------- updates ----------
let pageVersion = null; // the version this page was loaded from
let updateBusy = false; // one of our own update requests is in flight

// After an update the page reloads itself to match, but never over unsent text
// or a running send: then it tries again on the next refresh.
function reloadForUpdate(u) {
  if (!u) return false;
  if (pageVersion === null) pageVersion = u.version;
  if (u.version === pageVersion) return false;
  const typed = drafts.size > 0 || addDirty() || dirtySettings.size > 0 || $("relayCode").value.trim();
  const sending = shareBusy || msgBusy || addBusy || !!document.querySelector("dialog[open]") || [...queues.values()].some((q) => q.workers > 0);
  if (typed || sending) return false;
  location.reload();
  return true;
}

function renderUpdate(u) {
  show($("updateBox"), !!u); // an older Courier has no updater
  // A phone may need a tap before it installs anything, and its notification is easy to miss.
  const ready = ANDROID && !!u && u.status === "installing" && !u.asked;
  for (const b of document.querySelectorAll(".badge.upd")) show(b, ready || (!!u && u.status === "available"));
  show($("updReady"), ready);
  if (!u) return;
  const v = (s) => String(s || "").replace(/^v/, "");
  const now = v(u.version), next = v(u.latest), newer = next && next !== now;
  const dev = u.status === "dev";
  if (ready) setText($("updReady").firstElementChild, `Courier ${next} is ready`);
  setText($("updateText"), {
    dev: "Test build. Doesn't update itself.",
    current: `Version ${now}, up to date`,
    checking: `Version ${now}, checking…`,
    available: `Version ${next} is available`,
    downloading: `Downloading ${next}…`,
    waiting: u.busy ? `${next} is ready. It installs when your transfers finish.` : `${next} is ready. It installs in a moment.`,
    installing: ready ? `${next} is ready to install` : `Installing ${next}…` + (ANDROID ? " Your phone may ask you to confirm." : ""),
    failed: (newer ? `Couldn't update to ${next}` : "Couldn't check for updates") + (u.error ? `: ${u.error}` : ""),
  }[u.status] || `Version ${now}`);
  $("updateText").classList.toggle("bad", u.status === "failed");
  show($("updateAutoRow"), !dev);
  if (!updateBusy) $("updateAuto").checked = u.auto;
  const install = u.status === "available" || u.status === "waiting" || (ANDROID && u.status === "installing");
  const btn = $("updateBtn");
  setText(btn, install ? "Update now" : "Check now");
  btn.dataset.action = install ? "install" : "check";
  show(btn, !dev);
  btn.disabled = updateBusy || u.status === "checking" || u.status === "downloading";
}

async function updateRequest(path, body, failed) {
  updateBusy = true; $("updateBtn").disabled = true;
  try { await api("POST", "/api/update/" + path, body); }
  catch (e) { toast(failed + e.message, true); }
  updateBusy = false;
  if (S) renderUpdate(S.update);
  refresh();
}
$("updateAuto").onchange = () => updateRequest("auto", { enabled: $("updateAuto").checked }, "Couldn't change that: ");
$("updReady").querySelector("button").onclick = () => updateRequest("install", undefined, "Couldn't update: ");
$("updateBtn").onclick = () => updateRequest($("updateBtn").dataset.action, undefined, "Couldn't update: ");
