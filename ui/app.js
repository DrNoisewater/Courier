"use strict";
const $ = (id) => document.getElementById(id);
const JUNK = new Set([".git", "node_modules", "__pycache__", ".venv", ".vs"]);

async function api(method, path, body) {
  const r = await fetch(path, {
    method,
    headers: { "X-Courier": "1", "Content-Type": "application/json" },
    body: body ? JSON.stringify(body) : undefined,
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || r.statusText);
  return j;
}

const fmtSize = (n) => {
  if (n < 1024) return n + " B";
  const u = ["KB", "MB", "GB", "TB"]; let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return n.toFixed(n < 10 ? 1 : 0) + " " + u[i];
};
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };

// ---------- state & rendering ----------
let settingsLoaded = false;
let friendSig = "";
const cards = new Map();   // key -> card element
const queues = new Map();  // key -> {items, running, done, total, bytes}

async function refresh() {
  let s;
  try { s = await api("GET", "/api/state"); } catch (e) { return; }
  $("myName").textContent = s.me.name;
  $("myFp").textContent = s.me.fingerprint;
  if ($("invite").value !== s.me.invite) $("invite").value = s.me.invite;
  $("myAddr").textContent = s.me.addr;
  $("detected").textContent = s.me.detected;
  $("port").textContent = s.me.port;
  if (!settingsLoaded) {
    $("setName").value = s.me.name;
    $("setAdvertise").value = s.me.advertise || "";
    $("setDir").value = s.me.receiveDir;
    settingsLoaded = true;
  }
  renderFriends(s.friends);
  renderEvents(s.events);
}

function renderFriends(friends) {
  const sig = JSON.stringify(friends.map((f) => [f.key, f.name, f.addr]));
  if (sig !== friendSig) {
    friendSig = sig;
    const box = $("friends");
    box.replaceChildren();
    cards.clear();
    for (const f of friends) {
      const card = buildFriend(f);
      cards.set(f.key, card);
      box.append(card);
      paintProgress(f.key);
    }
    $("noFriends").classList.toggle("hidden", friends.length > 0);
  }
  for (const f of friends) {
    const card = cards.get(f.key);
    const dot = card.querySelector(".dot");
    dot.classList.toggle("on", f.online);
    dot.title = f.online ? "Online" : "Offline — Courier isn't running on their side, or the address is wrong";
  }
}

function buildFriend(f) {
  const card = $("friendTpl").content.firstElementChild.cloneNode(true);
  card.querySelector(".fname").textContent = f.name;
  card.querySelector(".ffp").textContent = f.fingerprint;
  card.querySelector(".faddr").textContent = f.addr;
  card.querySelector(".remove").onclick = async () => {
    if (!confirm(`Remove ${f.name}? They won't be able to send you files anymore.`)) return;
    await api("POST", "/api/friends/remove?key=" + encodeURIComponent(f.key));
    refresh();
  };
  const drop = card.querySelector(".drop");
  const fileInput = card.querySelector(".fileInput");
  const folderInput = card.querySelector(".folderInput");
  card.querySelector(".pickFiles").onclick = () => fileInput.click();
  card.querySelector(".pickFolder").onclick = () => folderInput.click();
  fileInput.onchange = () => { enqueue(f, [...fileInput.files].map((x) => ({ file: x, path: x.name }))); fileInput.value = ""; };
  folderInput.onchange = () => {
    enqueue(f, filterJunk([...folderInput.files].map((x) => ({ file: x, path: x.webkitRelativePath || x.name }))));
    folderInput.value = "";
  };
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add("over"); };
  drop.ondragleave = () => drop.classList.remove("over");
  drop.ondrop = async (e) => {
    e.preventDefault();
    drop.classList.remove("over");
    enqueue(f, filterJunk(await filesFromDrop(e.dataTransfer)));
  };
  return card;
}

function filterJunk(items) {
  if (!$("skipJunk").checked) return items;
  return items.filter((it) => !it.path.split("/").slice(0, -1).some((seg) => JUNK.has(seg)));
}

function filesFromDrop(dt) {
  // Entries must be grabbed synchronously, before any await.
  const entries = [...dt.items].map((i) => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
  const plain = [...dt.files];
  return (async () => {
    if (!entries.length) return plain.map((f) => ({ file: f, path: f.name }));
    const out = [];
    for (const e of entries) await walk(e, "", out);
    return out;
  })();
}

async function walk(entry, prefix, out) {
  if (entry.isFile) {
    const f = await new Promise((res, rej) => entry.file(res, rej));
    out.push({ file: f, path: prefix + entry.name });
  } else if (entry.isDirectory) {
    if ($("skipJunk").checked && JUNK.has(entry.name)) return;
    const reader = entry.createReader();
    for (;;) {
      const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
      if (!batch.length) break;
      for (const e of batch) await walk(e, prefix + entry.name + "/", out);
    }
  }
}

// ---------- sending ----------
function enqueue(friend, items) {
  if (!items.length) return;
  let q = queues.get(friend.key);
  if (!q || !q.running) q = { items: [], running: false, done: 0, failed: 0, total: 0, current: "", frac: 0, friend };
  q.items.push(...items);
  q.total += items.length;
  queues.set(friend.key, q);
  if (!q.running) runQueue(friend.key);
}

async function runQueue(key) {
  const q = queues.get(key);
  q.running = true;
  while (q.items.length) {
    const it = q.items.shift();
    q.current = it.path; q.frac = 0;
    paintProgress(key);
    try {
      await sendOne(key, it, (fr) => { q.frac = fr; paintProgress(key); });
    } catch (e) {
      q.failed++;
    }
    q.done++;
    refresh();
  }
  q.running = false; q.current = ""; q.frac = 1;
  paintProgress(key);
}

function sendOne(key, it, onProgress) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("POST", `/api/send?key=${encodeURIComponent(key)}&path=${encodeURIComponent(it.path)}`);
    x.setRequestHeader("X-Courier", "1");
    x.upload.onprogress = (e) => onProgress(e.total ? e.loaded / e.total : 0);
    x.onload = () => {
      let j = {}; try { j = JSON.parse(x.responseText); } catch {}
      x.status < 300 ? resolve(j) : reject(new Error(j.error || "HTTP " + x.status));
    };
    x.onerror = () => reject(new Error("network error"));
    x.send(it.file);
  });
}

function paintProgress(key) {
  const q = queues.get(key), card = cards.get(key);
  if (!q || !card) return;
  const box = card.querySelector(".progress");
  box.classList.remove("hidden");
  const overall = q.total ? (q.done + (q.running ? q.frac : 0)) / q.total : 1;
  card.querySelector(".fill").style.width = (overall * 100).toFixed(1) + "%";
  card.querySelector(".ptext").textContent = q.running
    ? `Sending ${q.done + 1} of ${q.total} — ${q.current} (${Math.round(q.frac * 100)}%)`
    : `Done: ${q.total - q.failed} of ${q.total} sent` + (q.failed ? ` · ${q.failed} failed (see Activity)` : " ✓");
}

// ---------- activity ----------
let eventSig = "";
function renderEvents(events) {
  const sig = events.length + ":" + (events[0] ? events[0].time : "");
  if (sig === eventSig) return;
  eventSig = sig;
  const ul = $("events");
  ul.replaceChildren();
  $("noEvents").classList.toggle("hidden", events.length > 0);
  for (const e of events.slice(0, 200)) {
    const li = el("li");
    li.append(
      el("span", "t", new Date(e.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })),
      el("span", e.dir, e.dir === "in" ? "↓" : "↑"),
      el("span", "n", `${e.dir === "in" ? "from" : "to"} ${e.friend}: ${e.name}`),
      el("span", "s", e.ok ? fmtSize(e.size) : "failed"),
    );
    li.querySelector(".n").title = e.name;
    if (!e.ok && e.error) li.append(el("span", "err", e.error));
    ul.append(li);
  }
}

// ---------- buttons ----------
$("copyInvite").onclick = async () => {
  const t = $("invite");
  try { await navigator.clipboard.writeText(t.value); } catch { t.select(); document.execCommand("copy"); }
  $("copyInvite").textContent = "Copied ✓";
  setTimeout(() => ($("copyInvite").textContent = "Copy invite code"), 1500);
};

$("addFriend").onclick = async () => {
  const msg = $("addMsg");
  try {
    const r = await api("POST", "/api/friends", { invite: $("friendInvite").value, name: $("friendName").value });
    msg.textContent = `Added. Their fingerprint is ${r.fingerprint} — confirm it matches what they see at the top of their Courier.`;
    $("friendInvite").value = ""; $("friendName").value = "";
    refresh();
  } catch (e) { msg.textContent = "⚠ " + e.message; }
};

$("saveSettings").onclick = async () => {
  try {
    await api("POST", "/api/settings", { name: $("setName").value, advertise: $("setAdvertise").value, receiveDir: $("setDir").value });
    $("setMsg").textContent = "Saved. If you changed your name or address, send your friend your new invite code.";
    refresh();
  } catch (e) { $("setMsg").textContent = "⚠ " + e.message; }
};

$("refresh").onclick = async () => { await api("POST", "/api/ping"); refresh(); };
$("openFolder").onclick = () => api("POST", "/api/open").catch((e) => alert(e.message));
$("quit").onclick = async () => {
  if (!confirm("Quit Courier? Your friend won't be able to send you files until you start it again.")) return;
  await api("POST", "/api/quit").catch(() => {});
  document.body.innerHTML = "<p style='padding:40px'>Courier has stopped. You can close this tab.</p>";
};

// Stop the browser from opening files dropped outside a drop zone.
window.addEventListener("dragover", (e) => e.preventDefault());
window.addEventListener("drop", (e) => e.preventDefault());

refresh();
setInterval(refresh, 2000);
