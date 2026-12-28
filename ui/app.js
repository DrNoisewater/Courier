"use strict";
// Refreshing, navigation, transfer progress and the hooks Android calls.
let stopped = false;
document.documentElement.classList.toggle("android", ANDROID);

// ---------- transfers ----------
// Everything that is moving (or waiting to) as one kind of card.
const outTrack = new Map(); // key -> what the outbox has held since it was last empty

function trackOutbox() {
  const byKey = new Map();
  for (const o of S.outbox || []) { if (!byKey.has(o.key)) byKey.set(o.key, []); byKey.get(o.key).push(o); }
  for (const k of outTrack.keys()) if (!byKey.has(k)) outTrack.delete(k);
  const now = performance.now();
  for (const [key, items] of byKey) {
    let t = outTrack.get(key);
    if (!t) outTrack.set(key, (t = { sizes: new Map(), rate: 0, lastT: 0, lastB: 0 }));
    for (const o of items) t.sizes.set(o.id, o.size);
    t.items = items;
    t.bytes = [...t.sizes.values()].reduce((a, b) => a + b, 0);
    t.done = t.bytes - items.reduce((a, o) => a + o.size - o.sent, 0);
    if (!t.lastT) { t.lastT = now; t.lastB = t.done; }
    else if (now - t.lastT >= 700) {
      const r = Math.max(0, ((t.done - t.lastB) / (now - t.lastT)) * 1000);
      t.rate = t.rate ? t.rate * 0.6 + r * 0.4 : r;
      t.lastT = now; t.lastB = t.done;
    }
  }
}

const speed = (rate, left) => rate > 0 ? [fmtSize(rate) + "/s", left / rate > 5 ? fmtLeft(left / rate) : ""] : [];
const line = (...p) => p.filter(Boolean).join(" · ");

function incomingCard(r) {
  const top = r.name.includes("/") ? r.name.split("/")[0] + "/" : r.name;
  const known = r.bytes > 0;
  const done = r.state === "done", waiting = r.state === "waiting";
  const pct = done ? 1 : known ? r.doneBytes / r.bytes : r.size > 0 ? r.done / r.size : 0;
  return {
    id: "in" + r.id, key: r.key, dir: "in", pct, moving: !done && !waiting, finished: done,
    doneBytes: known ? r.doneBytes : r.done, bytes: known ? r.bytes : r.size,
    title: (done ? "Received " : "Receiving ") + (r.files === 1 ? r.name : top.endsWith("/") ? top : plural(r.files || r.doneFiles + 1, "file")),
    meta: line(
      r.files === 1 ? "" : r.files > 0 ? `${done ? r.files : Math.min(r.files, r.doneFiles + 1)} of ${plural(r.files, "file")}` : `${plural(r.doneFiles, "file")} so far`,
      known ? `${fmtSize(r.doneBytes)} of ${fmtSize(r.bytes)}` : fmtSize(r.done) + " of " + fmtSize(r.size),
      ...(done || waiting ? [] : speed(r.rate, (known ? r.bytes - r.doneBytes : r.size - r.done)))),
    sub: done || r.files === 1 ? "" : r.name,
    status: waiting ? "Connection dropped. Waiting for it to come back…" : "", tone: waiting ? "amber" : "",
    actions: [], rows: [],
  };
}

function queueCard(key, q) {
  const running = q.workers > 0;
  const sent = sentBytes(q);
  const pct = !running ? (q.cancelled ? sent / (q.totalBytes || 1) : 1) : q.totalBytes ? sent / q.totalBytes : q.done / q.total;
  const act = [...q.active.entries()];
  const what = q.title || plural(q.total, "file");
  const noted = act.find(([, r]) => r.note), resumed = act.find(([, r]) => r.resumedAt > 0);
  const c = { id: "q" + key, key, dir: "out", pct: Math.min(1, pct), moving: running && !noted, finished: !running,
    doneBytes: sent, bytes: q.totalBytes, rows: [], actions: [], sub: "", status: "", tone: "" };
  if (running) {
    c.title = "Sending " + what;
    c.meta = line(q.total > 1 ? `${Math.min(q.total, q.done + 1)} of ${plural(q.total, "file")}` : "", `${fmtSize(sent)} of ${fmtSize(q.totalBytes)}`,
      ...(noted ? [] : speed(q.rate, q.totalBytes - sent)));
    c.sub = act.length && q.total > 1 ? act[0][0].path + (act.length > 1 ? ` (+${act.length - 1} more)` : "") : "";
    if (noted) { c.status = noted[1].note; c.tone = "amber"; }
    else if (resumed) c.status = `Resumed at ${fmtSize(resumed[1].resumedAt)}`;
    c.actions = [{ label: "Cancel", cls: "ghost danger", fn: () => cancelQueue(key) }];
  } else {
    const ok = q.done - q.failed;
    if (q.cancelled) { c.title = "Stopped sending " + what; c.meta = `${ok} of ${q.total} sent. Send again to resume.`; c.tone = "amber"; }
    else if (q.failed) {
      c.title = "Couldn't send " + plural(q.failed, "file"); c.meta = `${ok} of ${q.total} sent`;
      c.status = q.error; c.tone = "bad";
      c.actions.push({ label: "Try again", cls: "", fn: () => { const items = q.failedItems; queues.delete(key); enqueue(key, items); } });
    } else { c.title = "Sent " + what; c.meta = line(q.total > 1 ? plural(ok, "file") : "", fmtSize(q.totalBytes)); }
    c.actions.push({ label: "Dismiss", fn: () => { queues.delete(key); changed(); } });
  }
  return c;
}

const outboxAct = async (path, o) => {
  try {
    await api("POST", `/api/outbox/${path}?id=${o.id}`);
    if (path === "remove") outTrack.get(o.key)?.sizes.delete(o.id);
  } catch (e) { fail()(e); }
  refresh();
};
function outboxCard(key, t) {
  const f = friend(key), online = !!f?.online, items = t.items;
  const cur = items.find((o) => o.sending && !o.error) || items.find((o) => !o.error);
  const failed = items.filter((o) => o.error);
  const total = t.sizes.size, done = total - items.length;
  const moving = !!cur && cur.sending && online && cur.sent > 0;
  const state = !cur ? "" : moving ? "" : cur.sending && online ? "Connecting…" : online ? "Waiting to send" : `Sends when ${f?.name || "they"} ${f ? "is" : "are"} online`;
  const rows = [...items].sort((a, b) => !!b.error - !!a.error).slice(0, 2).map((o) => ({
    id: o.id, name: o.name,
    state: o.error ? "Couldn't send: " + o.error : o.sending && online && o.sent ? `${o.size ? Math.floor((o.sent / o.size) * 100) : 0}%` : fmtSize(o.size),
    bad: !!o.error,
    actions: [...(o.error ? [{ label: "Try again", fn: () => outboxAct("retry", o) }] : []), { label: "Don't send", fn: () => outboxAct("remove", o) }],
  }));
  return {
    id: "ob" + key, key, dir: "out", pct: t.bytes ? t.done / t.bytes : 0, moving, finished: false, idle: !moving && !(cur && online),
    doneBytes: t.done, bytes: t.bytes,
    title: cur ? (moving ? "Sending " : "To send: ") + (total === 1 ? cur.name : plural(total, "file")) : "Couldn't send " + plural(failed.length, "file"),
    meta: line(total > 1 ? `${Math.min(total, done + 1)} of ${total} files` : "", `${fmtSize(t.done)} of ${fmtSize(t.bytes)}`,
      ...(moving ? speed(t.rate, t.bytes - t.done) : [])),
    sub: "", status: state, tone: !cur ? "bad" : moving ? "" : "amber",
    actions: [], rows, more: items.length - rows.length,
  };
}

function transfers() {
  if (!S) return [];
  const out = (S.receiving || []).map(incomingCard);
  for (const [key, q] of queues) if (friend(key)) out.push(queueCard(key, q));
  for (const [key, t] of outTrack) out.push(outboxCard(key, t));
  return out;
}
let cardsNow = [];
function combine(list) {
  const live = list.filter((c) => !c.finished && !c.idle);
  if (!live.length) return null;
  const known = live.filter((c) => c.bytes > 0);
  const bytes = known.reduce((a, c) => a + c.bytes, 0);
  const dir = live.every((c) => c.dir === "in") ? "in" : "out";
  return { pct: bytes ? known.reduce((a, c) => a + c.doneBytes, 0) / bytes : null, dir, moving: live.some((c) => c.moving), n: live.length,
    label: live.length > 1 ? `${live.length} transfers` : live[0].title };
}
const transferSummary = (key) => combine(cardsNow.filter((c) => c.key === key));

function paintBar(bar, fill, pct, dir, moving) {
  setClass(bar, `bar ${dir}${moving ? " moving" : ""}`);
  const x = `translateX(${(Math.max(0, Math.min(1, pct || 0)) - 1) * 100}%)`;
  if (fill.style.transform !== x) fill.style.transform = x;
}

function makeCard() {
  const n = el("div", "xfer"), head = el("div", "xhead");
  n._ic = icon("down"); n._title = el("strong"); n._pct = el("span", "pct");
  head.append(n._ic, n._title, n._pct);
  n._bar = el("div", "bar"); n._fill = el("span", "fill"); n._bar.append(n._fill);
  n._bar.setAttribute("role", "progressbar");
  n._meta = el("div", "meta"); n._sub = el("div", "meta clip"); n._status = el("div", "status");
  n._rows = el("ul", "xrows"); n._more = el("div", "meta"); n._acts = el("div", "btnrow end");
  n.append(head, n._bar, n._meta, n._sub, n._status, n._rows, n._more, n._acts);
  return n;
}
function updateCard(n, c) {
  setClass(n, `xfer ${c.dir} ${c.tone}`);
  setIcon(n._ic, c.finished && !c.tone ? "check" : c.dir === "in" ? "down" : "up");
  setText(n._title, c.title);
  setText(n._pct, Math.floor(c.pct * 100) + "%");
  paintBar(n._bar, n._fill, c.pct, c.dir, c.moving);
  n._bar.setAttribute("aria-valuenow", String(Math.floor(c.pct * 100)));
  n._bar.setAttribute("aria-label", c.title);
  for (const [node, text] of [[n._meta, c.meta], [n._sub, c.sub], [n._status, c.status], [n._more, c.more > 0 ? `and ${c.more} more` : ""]]) { setText(node, text); show(node, !!text); }
  reconcile(n._rows, c.rows, (r) => r.id, () => {
    const li = el("li");
    li._n = el("span", "clip"); li._s = el("span", "meta"); li._a = el("span", "btnrow");
    li.append(li._n, li._s, li._a);
    return li;
  }, (li, r) => { setText(li._n, r.name); setText(li._s, r.state); setClass(li._s, "meta" + (r.bad ? " bad" : "")); actionRow(li._a, r.actions); });
  show(n._rows, c.rows.length > 0);
  actionRow(n._acts, c.actions);
  show(n._acts, c.actions.length > 0);
}

// ---------- navigation ----------
function go(screen, key) {
  closeSheet();
  if (screen === "conn") {
    if (view.key !== key || view.screen !== "conn") view.tab = "chat";
    if (view.key !== key) tlKey = null;
    view.key = key; store.set("last", key);
    useDraft(key);
  }
  if (screen === "history" && view.screen !== "history") histShown = PAGE;
  view.screen = screen;
  if (screen === "add") loadWords();
  render();
}
for (const b of document.querySelectorAll("[data-go]")) b.onclick = () => go(b.dataset.go);

function render() {
  if (stopped) return;
  const root = document.documentElement;
  root.classList.toggle("desk", isDesk());
  root.classList.toggle("phone", !isDesk());
  if (S) {
    if (view.screen === "conn" && !friend(view.key)) view.screen = "home";
    if (view.screen === "home" && isDesk()) { // a PC always shows someone
      const first = friend(store.get("last", "")) || friendsSorted()[0];
      if (first) { view.screen = "conn"; view.key = first.key; view.tab = "chat"; useDraft(first.key); }
      else view.screen = "add";
    }
  }
  root.dataset.screen = view.screen;
  for (const s of document.querySelectorAll(".screen")) show(s, s.id === "scr-" + view.screen);
  for (const b of document.querySelectorAll("[data-go]")) {
    if (b.dataset.go === view.screen) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
  }
  if (!S) return;
  cardsNow = transfers();
  renderLists();
  if (view.screen === "conn") {
    renderConn();
    const dock = $("liveDock"), stick = nearBottom();
    reconcile(dock, cardsNow.filter((c) => c.key === view.key), (c) => c.id, makeCard, updateCard);
    show(dock, dock.childElementCount > 0);
    if (stick) toBottom();
  }
  if (view.screen === "add") renderAdd();
  if (view.screen === "history") renderHistory();
  renderSettings();
  renderDetails();
  renderNet(S.me.net, S.me.relay);
  renderOverall();
  if ($("shareDlg").open) paintShareFriends();
}

// Progress arrives many times a second; paint a few times a second.
let paintTimer = null;
function changed() { if (!paintTimer) paintTimer = setTimeout(() => { paintTimer = null; render(); }, 120); }

function renderOverall() {
  // On a connection its own cards are on screen already.
  const list = cardsNow.filter((c) => view.screen !== "conn" || c.key !== view.key);
  const t = combine(list), box = $("overall");
  show(box, !!t);
  if (t) {
    setText($("ovText"), t.n > 1 ? t.label : `${t.label} · ${friend(list.find((c) => !c.finished && !c.idle).key)?.name || ""}`);
    setText($("ovPct"), t.pct == null ? "" : Math.floor(t.pct * 100) + "%");
    const bar = box.querySelector(".bar");
    paintBar(bar, bar.firstElementChild, t.pct, t.dir, t.moving);
    box.onclick = () => go("conn", list.find((c) => !c.finished && !c.idle).key);
  }
  const all = combine(cardsNow);
  const unread = S.friends.reduce((a, f) => a + (f.unread || 0), 0);
  for (const b of document.querySelectorAll(".badge.unread")) { setText(b, unread); show(b, unread > 0); }
  const title = (unread ? `(${unread}) ` : "") + (all && all.pct != null ? Math.floor(all.pct * 100) + "% · " : "") + "Courier";
  if (document.title !== title) document.title = title;
}

function renderNet(net, relay) {
  const viaRelay = relay && relay.connected;
  const [text, cls, tip] = net === "ready" || viaRelay ? ["Ready to connect", "good", "Friends with your invite code can reach you from anywhere."]
    : net === "strict" ? ["Strict router", "amber", "Your router makes direct connections difficult. Some friends may not be able to connect without a relay (Settings → Advanced)."]
    : net === "connecting" ? ["Getting online…", "amber", "Looking for an internet connection."]
    : ["Local network only", "amber", "Friends can only reach you on the same network or over Tailscale."];
  for (const b of [$("net"), $("sideNet")]) {
    setText(b, text); setClass(b, "net " + cls); b.title = tip;
    b.onclick = () => toast(tip);
  }
}
$("refresh").onclick = async () => { await api("POST", "/api/ping").catch(fail()); toast("Checking who's online…"); refresh(); };

// ---------- refreshing ----------
let refreshing = null, lost = false, histLoaded = false;
function refresh() {
  // One at a time, but whoever asks always gets an answer newer than the call.
  if (refreshing) return refreshing.then(() => refresh());
  return (refreshing = load().finally(() => (refreshing = null)));
}
let loadedOnce = false;
async function load() {
  if (stopped) return;
  let s;
  try { s = await api("GET", "/api/state"); } catch { lost = true; return; }
  s.friends = s.friends || [];
  S = s;
  if (reloadForUpdate(s.update)) return;
  trackOutbox();
  await loadHistory(s.history);
  if (!loadedOnce) {
    loadedOnce = true;
    if (!s.friends.length) { view.screen = "add"; loadWords(); }
  }
  render();
  markSeen();
}

// Only what changed is fetched; a removal (or a restarted engine) starts over.
async function loadHistory(h) {
  if (!h) return;
  const restart = lost || h.reset !== histReset || h.rev < histRev;
  if (!restart && h.rev === histRev) return;
  let r;
  try { r = await api("GET", "/api/history?after=" + (restart ? 0 : histRev)); } catch { return; }
  if (restart) hist.clear();
  const fresh = [];
  for (const it of r.items || []) {
    if (!hist.has(it.id)) fresh.push(it);
    hist.set(it.id, it);
  }
  histRev = r.rev; histReset = r.reset; lost = false;
  if (histLoaded && !restart) { notify(fresh); welcome(fresh.find((it) => it.kind === "pair")); }
  histLoaded = true;
}

// Someone just used your code: say so, and go to them if you were waiting for it.
function welcome(it) {
  if (!it || !friend(it.key)) return;
  toast(`${it.friend} connected with you`);
  if (view.screen === "add" && !addBusy && !addDirty() && !document.querySelector("dialog[open]")) go("conn", it.key);
}

let seenBusy = false;
function markSeen() {
  const f = view.screen === "conn" && view.tab === "chat" && !document.hidden && friend(view.key);
  if (!f || !f.unread || seenBusy) return;
  seenBusy = true;
  api("POST", "/api/friends/seen?key=" + qk(f.key)).then(() => { f.unread = 0; changed(); }, () => {}).finally(() => (seenBusy = false));
}

let soon = null;
function refreshSoon() { if (!soon) soon = setTimeout(() => { soon = null; refresh(); }, 400); }

// ---------- browser notifications (only when there's no tray icon) ----------
function notify(items) {
  if (ANDROID || S.me.tray || !("Notification" in window) || Notification.permission !== "granted") return;
  const fresh = items.filter((it) => it.ok && (it.dir === "in" || it.kind === "pair" || it.kind === "sync")).map((it) => ({
    title: it.kind === "pair" ? `${it.friend} connected with you` : it.kind === "sync" ? `Shared folder updated from ${it.friend}`
      : it.kind === "text" ? `Message from ${it.friend}` : `${it.friend} sent you a file`,
    body: it.kind === "pair" ? "" : it.kind === "text" ? String(it.text).slice(0, 140) : it.kind === "sync" ? it.name : `${it.name} (${fmtSize(it.size)})`,
  }));
  if (!fresh.length) return;
  new Notification(fresh.length > 1 ? `${fresh.length} new items in Courier` : fresh[0].title,
    { body: fresh.length > 1 ? fresh.map((i) => i.title).join("\n") : fresh[0].body, tag: "courier", icon: "/favicon.png" });
}
if (!ANDROID && "Notification" in window && Notification.permission === "default") show($("notifyBtn"), true);
$("notifyBtn").onclick = async () => {
  const p = await Notification.requestPermission();
  show($("notifyBtn"), false);
  if (p === "granted") new Notification("Courier notifications are on", { body: "You'll be told when files or messages arrive.", icon: "/favicon.png" });
};

// ---------- files handed over by the Android app ----------
let shareFiles = [];       // waiting in Courier for a friend to be picked
let shareBusy = false;

// The app has copied files in. With a key they're for that friend; without one
// (the phone's Share menu) we ask who.
window.onSharedFiles = async (key) => {
  try {
    if (key) {
      await api("POST", "/api/shared/send?key=" + qk(key));
      await refresh();
      return;
    }
    const { files } = await api("GET", "/api/shared");
    if (!files || !files.length) return;
    for (let i = 0; !S && i < 60; i++) { await refresh(); if (!S) await sleep(500); }
    if (!S) throw new Error("Courier isn't answering. Close it and open it again.");
    openShare(files);
  } catch (e) { toast("Couldn't send: " + e.message, true); }
};

// Android's Back button: close whatever is on top. False means nothing was open.
window.onBack = () => {
  if ($("ask").open) { answer(null); return true; }
  if ($("shareDlg").open) { cancelShare(); return true; }
  if ($("sheet").open) { closeSheet(); return true; }
  if (view.screen !== "home") { go("home"); return true; }
  return false;
};

function openShare(files) {
  shareFiles = files;
  closeSheet();
  const n = files.length, max = 4;
  $("shareTitle").textContent = `Send ${plural(n, "file")} to…`;
  const rows = files.slice(0, max).map((f) => {
    const li = el("li");
    li.append(el("span", "clip", f.name), el("span", "meta", fmtSize(f.size)));
    return li;
  });
  if (n > max) rows.push(el("li", "meta", `and ${n - max} more`));
  $("shareList").replaceChildren(...rows);
  $("shareTotal").textContent = n === 1 ? "" : "Total: " + fmtSize(files.reduce((a, f) => a + f.size, 0));
  $("shareErr").textContent = "";
  paintShareFriends();
  openDialog($("shareDlg"));
}

function paintShareFriends() {
  const friends = friendsSorted(), box = $("shareFriends");
  reconcile(box, friends.length ? friends : [null], (f) => (f ? f.key : ""), (f) => {
    if (!f) return el("p", "empty", "No connections yet. Connect with someone first, then share the files again.");
    const b = el("button", "btn ghost share-to"), who = el("span", "who");
    b._ic = icon("person"); b._name = el("span", "name"); b._sub = el("span", "meta");
    who.append(b._name, b._sub);
    b.append(b._ic, who);
    b.onclick = () => sendShare(f.key);
    return b;
  }, (b, f) => {
    if (!f) return;
    setIcon(b._ic, friendIcon(f));
    setText(b._name, f.name);
    setText(b._sub, f.pending ? "Still connecting…" : f.online ? "Online" : `Sends when ${f.name} is online`);
    b.disabled = f.pending || shareBusy;
  });
}

async function sendShare(key) {
  if (shareBusy || !shareFiles.length) return;
  shareBusy = true; paintShareFriends();
  $("shareCancel").disabled = true;
  $("shareErr").textContent = "";
  try {
    await api("POST", "/api/shared/send?key=" + qk(key));
    shareFiles = [];
    closeDialog($("shareDlg"));
    await refresh();
    go("conn", key);
  } catch (e) { $("shareErr").textContent = "Couldn't send: " + e.message; }
  shareBusy = false; $("shareCancel").disabled = false;
  paintShareFriends();
}

async function cancelShare() {
  if (shareBusy) return;
  shareFiles = [];
  closeDialog($("shareDlg"));
  try { await api("POST", "/api/shared/clear"); }
  catch (e) { toast("Couldn't cancel: " + e.message, true); }
}
$("shareCancel").onclick = cancelShare;
$("shareDlg").oncancel = (e) => { e.preventDefault(); cancelShare(); };

// ---------- start ----------
wide.addEventListener("change", render);
xwide.addEventListener("change", render);
render();
refresh();
// 500 ms while something is moving, 2 s otherwise. On a phone the app often
// sits in the background: don't use battery on a page nobody sees.
(function tick() {
  const busy = cardsNow.some((c) => !c.finished && !c.idle);
  setTimeout(async () => {
    if (!ANDROID || !document.hidden) await refresh().catch((e) => console.error(e));
    if (!stopped) tick();
  }, busy ? 500 : 2000);
})();
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
