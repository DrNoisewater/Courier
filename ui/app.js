"use strict";
const $ = (id) => document.getElementById(id);
const JUNK = new Set([".git", "node_modules", "__pycache__", ".venv", ".vs"]);
const PARALLEL = 3;     // files uploaded at once per friend
const MAX_TRIES = 40;   // with backoff ≈ 35 minutes of retrying per file

// Inside the Android app the page is the whole app, and Java does a few things
// for it (file picker, share sheet, clipboard). Absent on PCs.
const ANDROID = !!window.CourierAndroid;
if (ANDROID) document.documentElement.classList.add("android");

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
const fmtSize = (n) => {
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
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };

// ---------- state & rendering ----------
let S = null;               // last state from the server
let settingsLoaded = false;
let friendSig = "";
const cards = new Map();    // key -> card element
const queues = new Map();   // key -> send queue

async function refresh() {
  let s;
  try { s = await api("GET", "/api/state"); } catch (e) { return; }
  S = s;
  if (reloadForUpdate(s.update)) return;
  renderUpdate(s.update);
  $("myName").textContent = s.me.name;
  $("myFp").textContent = s.me.fingerprint;
  if ($("invite").value !== s.me.invite) $("invite").value = s.me.invite;
  $("code").textContent = s.me.code;
  renderNet(s.me.net, s.me.relay);
  renderRelay(s.me.relay);
  $("detected").textContent = s.me.detected;
  $("port").textContent = s.me.port;
  $("browseDir").classList.toggle("hidden", !s.me.picker);
  $("autostartRow").classList.toggle("hidden", !s.me.autostart.supported);
  if (document.activeElement !== $("autostart")) $("autostart").checked = s.me.autostart.enabled;
  if (!settingsLoaded) {
    $("setName").value = s.me.name;
    $("setAdvertise").value = s.me.advertise || "";
    $("setDir").value = s.me.receiveDir;
    settingsLoaded = true;
  }
  if (s.me.tray) $("notifyBtn").classList.add("hidden"); // Windows notifications come from the tray
  renderFriends(s.friends);
  if ($("shareDlg").open) paintShareFriends();
  renderEvents(s.events);
  renderMessages(s.messages);
  if (!s.me.tray && !ANDROID) notifyNew(s.events, s.messages);
}

// ---------- updates ----------
let pageVersion = null; // the version this page was loaded from
let updateBusy = false; // one of our own update requests is in flight

// After an update the page reloads itself to match, but never over unsent text
// or a running send: then it tries again on the next refresh.
function reloadForUpdate(u) {
  if (!u) return false;
  if (pageVersion === null) pageVersion = u.version;
  if (u.version === pageVersion) return false;
  const typed = [...document.querySelectorAll(".msgInput"), $("friendInvite"), $("friendName")].some((i) => i.value.trim());
  const sending = shareBusy || $("shareDlg").open || [...queues.values()].some((q) => q.workers > 0);
  if (typed || sending) return false;
  location.reload();
  return true;
}

function renderUpdate(u) {
  $("updateBox").classList.toggle("hidden", !u); // an older Courier has no updater
  if (!u) return;
  const v = (s) => String(s || "").replace(/^v/, "");
  const now = v(u.version), next = v(u.latest), newer = next && next !== now;
  const dev = u.status === "dev";
  $("updateText").textContent = {
    dev: "Test build. Doesn't update itself.",
    current: `Version ${now}, up to date`,
    checking: `Version ${now}, checking…`,
    available: `Version ${next} is available`,
    downloading: `Downloading ${next}…`,
    waiting: `${next} installs when your transfers finish`,
    installing: `Installing ${next}…` + (ANDROID ? " Your phone may ask you to confirm." : ""),
    failed: (newer ? `Couldn't update to ${next}` : "Couldn't check for updates") + (u.error ? `: ${u.error}` : ""),
  }[u.status] || `Version ${now}`;
  $("updateText").classList.toggle("bad-text", u.status === "failed");
  $("updateAutoRow").classList.toggle("hidden", dev);
  if (!updateBusy) $("updateAuto").checked = u.auto;
  const install = u.status === "available" || (ANDROID && u.status === "installing");
  const btn = $("updateBtn");
  btn.textContent = install ? "Update now" : "Check now";
  btn.dataset.action = install ? "install" : "check";
  btn.classList.toggle("hidden", dev);
  btn.disabled = updateBusy || u.status === "checking" || u.status === "downloading";
}

async function updateRequest(path, body, failed) {
  updateBusy = true; $("updateBtn").disabled = true;
  try { await api("POST", "/api/update/" + path, body); }
  catch (e) { alert(failed + e.message); }
  updateBusy = false;
  if (S) renderUpdate(S.update);
  refresh();
}

function renderNet(net, relay) {
  const viaRelay = relay && relay.connected;
  const [text, cls, tip] = net === "ready" || viaRelay ? ["Ready to connect", "ok-text", "Friends with your invite code can reach you from anywhere."]
    : net === "strict" ? ["Strict router", "warn", "Your router makes direct connections difficult. Some friends may not be able to connect without a relay (Settings → Advanced)."]
    : net === "connecting" ? ["Getting online…", "warn", "Looking for an internet connection."]
    : ["Local network only", "warn", "Friends can only reach you on the same network or over Tailscale."];
  $("net").textContent = "● " + text; $("net").className = "net " + cls; $("net").title = tip;
}

function renderRelay(r) {
  const st = $("relayStatus");
  if (!r) {
    st.textContent = "";
  } else if (r.connected) {
    st.textContent = "✓ Connected to relay (" + r.addrs[0] + "). Friends can reach you from anywhere.";
    st.className = "hint ok-text";
  } else {
    st.textContent = "⚠ Can't reach relay " + r.addrs[0] + (r.error ? " — " + r.error : "") + ". Retrying…";
    st.className = "hint bad-text";
  }
}

function renderFriends(friends) {
  const sig = JSON.stringify(friends.map((f) => [f.key, f.name, f.addr, f.pending]));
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
    card._friend = f;
    const dot = card.querySelector(".dot");
    dot.classList.toggle("on", f.online && !f.pending);
    dot.title = f.online ? "Online" : "Offline — Courier isn't running on their side";
    card.querySelector(".fvia").textContent = f.pending ? "connecting…" : f.online ? (f.via === "relay" ? "online via relay" : f.via === "direct" || f.via === "internet" ? "online · direct" : "online") : "offline";
    if (ANDROID) card.querySelector(".sendFiles").disabled = f.pending;
    renderShare(card, f);
    renderOutbox(card, f);
  }
}

// Files waiting to be delivered to this friend.
function renderOutbox(card, f) {
  const items = (S.outbox || []).filter((o) => o.key === f.key);
  card.querySelector(".outbox").replaceChildren(...items.map((o) => {
    const li = el("li"), act = (label, path) => {
      const b = el("button", "ghost small", label);
      b.onclick = async () => { await api("POST", `/api/outbox/${path}?id=${o.id}`).catch((e) => alert(e.message)); refresh(); };
      return b;
    };
    const state = o.error ? "couldn't send: " + o.error
      : o.sending && f.online && !o.sent ? "connecting…"
      : o.sending && f.online ? `sending ${o.size ? Math.floor((o.sent / o.size) * 100) : 0}%`
      : f.online ? "waiting to send" : `sends when ${f.name} is online`;
    li.append(el("span", "n", o.name), el("span", o.error ? "s bad-text" : "s", state));
    if (o.error) li.append(act("Try again", "retry"));
    li.append(act("Don't send", "remove"));
    return li;
  }));
}

function renderShare(card, f) {
  const box = card.querySelector(".share"), st = card.querySelector(".share-state");
  const msg = card.querySelector(".share-msg"), path = card.querySelector(".share-path");
  const show = (cls, on) => card.querySelector(cls).classList.toggle("hidden", !on);
  const sy = f.sync || {};
  if (ANDROID) { // no shared folders on phones yet; only say so if the friend offered one
    const note = card.querySelector(".no-sync");
    note.textContent = `${f.name} shared a folder with you. Shared folders only work on PCs for now.`;
    note.classList.toggle("hidden", !(f.share || sy.remoteShare));
    return;
  }
  box.classList.toggle("highlight", !f.share && sy.remoteShare);
  if (!f.share) {
    st.textContent = ""; st.className = "share-state";
    path.textContent = "";
    msg.textContent = sy.remoteShare
      ? `✨ ${f.name} shared a folder with you. Choose where it should live on your PC (any folder or drive) and it'll fill up automatically.`
      : `Keep a folder (or a whole drive) mirrored with ${f.name}. They choose their own folder on their PC.`;
    card.querySelector(".shareChoose").textContent = sy.remoteShare ? "Choose where to put it…" : "Choose folder…";
    show(".shareChoose", true); show(".shareOpen", false); show(".shareNow", false); show(".shareConfirm", false); show(".shareStop", false);
    return;
  }
  path.textContent = f.share.path;
  card.querySelector(".shareChoose").textContent = "Change…";
  show(".shareChoose", true); show(".shareOpen", true); show(".shareStop", true);
  show(".shareNow", sy.state !== "syncing"); show(".shareConfirm", sy.state === "confirm");
  let label = "", cls = "share-state", text = sy.message || "";
  switch (sy.state) {
    case "ok":
      label = "✓ In sync"; cls += " ok";
      text = `${sy.files} file${sy.files === 1 ? "" : "s"}` + (sy.lastSync ? ` · checked ${hhmm(sy.lastSync)}` : "") + (sy.conflicts ? ` · ${sy.conflicts} conflict${sy.conflicts === 1 ? "" : "s"} kept as copies` : "");
      break;
    case "syncing": label = "⟳ Syncing"; cls += " busy"; break;
    case "confirm": label = "⚠ Needs your OK"; cls += " warn"; break;
    case "error": label = "⚠ Paused"; cls += " err"; break;
    default: label = "Waiting"; cls += " warn"; if (!text) text = "Starting…";
  }
  st.textContent = label; st.className = cls;
  msg.textContent = text;
}

function buildFriend(f) {
  const card = $("friendTpl").content.firstElementChild.cloneNode(true);
  card._friend = f;
  const cur = () => card._friend;
  card.querySelector(".fname").textContent = f.name;
  card.querySelector(".ffp").textContent = f.fingerprint;
  if (f.pending) card.querySelector(".friend-top").after(el("div", "pending", `Waiting for ${f.name} to open Courier to finish connecting…`));
  card.querySelector(".remove").onclick = async () => {
    if (!confirm(`Remove ${f.name}? They won't be able to send you files anymore${ANDROID ? "." : ", and folder sync with them stops (your files stay)."}`)) return;
    await api("POST", "/api/friends/remove?key=" + encodeURIComponent(f.key));
    refresh();
  };

  // files & folders
  if (ANDROID) {
    const send = el("button", "sendFiles", "Send files");
    send.onclick = () => window.CourierAndroid.pickFiles(f.key);
    card.querySelector(".drop").replaceWith(send);
    card.querySelector(".share").after(el("div", "no-sync hint hidden"));
  } else wireDrop(card, f);
  card.querySelector(".cancel").onclick = () => {
    const q = queues.get(f.key);
    if (!q || !q.workers || !confirm("Cancel the remaining transfers? Partly sent files resume if you send them again later.")) return;
    q.cancelled = true; q.items = [];
    for (const x of q.xhrs) x.abort();
  };

  // messages
  const msgInput = card.querySelector(".msgInput"), msgSend = card.querySelector(".msgSend");
  const sendMsg = async () => {
    const text = msgInput.value;
    if (!text.trim()) return;
    msgSend.disabled = true;
    try { await api("POST", "/api/text", { key: f.key, text }); msgInput.value = ""; msgInput.rows = 1; refresh(); }
    catch (e) { alert("Couldn't send: " + e.message); }
    msgSend.disabled = false;
  };
  if (ANDROID) msgInput.placeholder = "Message or link…";
  msgSend.onclick = sendMsg;
  msgInput.onkeydown = (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); sendMsg(); } };
  msgInput.oninput = () => { msgInput.rows = Math.min(10, Math.max(1, msgInput.value.split("\n").length)); };

  // shared folder
  card.querySelector(".shareChoose").onclick = () => chooseShare(cur());
  card.querySelector(".shareOpen").onclick = () => api("POST", "/api/share/open?key=" + encodeURIComponent(f.key)).catch((e) => alert(e.message));
  card.querySelector(".shareNow").onclick = async () => { await api("POST", "/api/share/sync?key=" + encodeURIComponent(f.key)); setTimeout(refresh, 800); };
  card.querySelector(".shareConfirm").onclick = async () => {
    if (!confirm("Apply the deletions? The files will be moved to the .courier-trash folder inside your shared folder, so you can still get them back.")) return;
    await api("POST", "/api/share/confirm?key=" + encodeURIComponent(f.key)); refresh();
  };
  card.querySelector(".shareStop").onclick = async () => {
    if (!confirm(`Stop syncing with ${cur().name}? Your files stay where they are; changes just stop flowing. You can choose a folder again later.`)) return;
    await api("POST", "/api/share", { key: f.key, path: "" }); refresh();
  };
  return card;
}

// Drag and drop, and the file and folder buttons (PCs).
function wireDrop(card, f) {
  const drop = card.querySelector(".drop");
  const fileInput = card.querySelector(".fileInput"), folderInput = card.querySelector(".folderInput");
  card.querySelector(".pickFiles").onclick = () => fileInput.click();
  card.querySelector(".pickFolder").onclick = () => folderInput.click();
  fileInput.onchange = () => { enqueue(f, [...fileInput.files].map((x) => ({ file: x, path: x.name }))); fileInput.value = ""; };
  folderInput.onchange = () => { enqueue(f, filterJunk([...folderInput.files].map((x) => ({ file: x, path: x.webkitRelativePath || x.name })))); folderInput.value = ""; };
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add("over"); };
  drop.ondragleave = () => drop.classList.remove("over");
  drop.ondrop = async (e) => { e.preventDefault(); drop.classList.remove("over"); enqueue(f, filterJunk(await filesFromDrop(e.dataTransfer))); };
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
      path = prompt(`Full path of the folder to keep in sync with ${f.name}:`, current || `${S.me.home}${sep}Courier Shared${sep}${f.name}`);
      if (!path) return;
    }
  } catch (e) { alert(e.message); return; }
  if (/^[A-Za-z]:\\?$/.test(path) || path === "/") {
    if (!confirm(`You picked the whole drive ${path}.\n\nEverything on it (except system folders) will be mirrored with ${f.name}, and their changes will be written to it. Continue?`)) return;
  }
  if (!confirm(`Keep "${path}" in sync with ${f.name}?\n\n• Files added, changed or deleted there will change on their PC too, and theirs on yours.\n• Deleted files go to a .courier-trash folder — never erased.\n• If you both edit the same file, both versions are kept.`)) return;
  try { await api("POST", "/api/share", { key: f.key, path, ignore: (f.share && f.share.ignore) || [] }); refresh(); }
  catch (e) { alert("Can't use that folder: " + e.message); }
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
// Each file gets a stable id from friend + path + size + modified time, so
// sending the same file again after a drop resumes instead of restarting.
async function transferId(key, it) {
  const src = `${key}|${it.path}|${it.file.size}|${it.file.lastModified}`;
  const h = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(src)));
  return [...h.slice(0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

function enqueue(friend, items) {
  if (!items.length) return;
  let q = queues.get(friend.key);
  if (!q || !q.workers) {
    q = { items: [], workers: 0, done: 0, failed: 0, total: 0, totalBytes: 0, doneBytes: 0,
          active: new Map(), xhrs: new Set(), rate: 0, lastT: 0, lastB: 0, cancelled: false };
    queues.set(friend.key, q);
  }
  q.items.push(...items);
  q.total += items.length;
  q.totalBytes += items.reduce((a, it) => a + it.file.size, 0);
  while (q.workers < PARALLEL && q.workers < q.items.length) worker(friend.key, q);
}

async function worker(key, q) {
  q.workers++;
  while (q.items.length && !q.cancelled) {
    const it = q.items.shift();
    const rec = { sent: 0, note: "", resumedAt: 0 };
    q.active.set(it, rec);
    for (let attempt = 1; ; attempt++) {
      paintProgress(key);
      try { await sendOne(key, it, q, rec); break; }
      catch (e) {
        if (q.cancelled) break;
        if (!e.retry || attempt >= MAX_TRIES) { q.failed++; break; }
        const wait = Math.min(60, 5 * 2 ** Math.min(attempt - 1, 4));
        for (let t = wait; t > 0 && !q.cancelled; t--) {
          rec.note = `${shortErr(e.message)} — retrying in ${t}s, will pick up where it stopped`;
          paintProgress(key);
          await sleep(1000);
        }
        rec.note = "";
      }
    }
    q.active.delete(it);
    q.doneBytes += it.file.size;
    q.done++;
    refreshSoon();
  }
  q.workers--;
  paintProgress(key);
}

let refreshTimer = null;
function refreshSoon() { if (!refreshTimer) refreshTimer = setTimeout(() => { refreshTimer = null; refresh(); }, 400); }

const shortErr = (m) => {
  if (/connection|tcp|EOF|reset|broken pipe|network error/i.test(m) && !/offline/.test(m)) return "Connection dropped";
  return m.length > 80 ? m.slice(0, 77) + "…" : m;
};

async function sendOne(key, it, q, rec) {
  const id = await transferId(key, it);
  const qs = `key=${encodeURIComponent(key)}&path=${encodeURIComponent(it.path)}&size=${it.file.size}&id=${id}`;
  const offer = await api("POST", "/api/send/offer?" + qs);
  const offset = offer.offset || 0;
  rec.resumedAt = offset;
  rec.sent = offset;
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    q.xhrs.add(x);
    x.open("POST", "/api/send?token=" + encodeURIComponent(offer.token));
    x.setRequestHeader("X-Courier", "1");
    x.upload.onprogress = (e) => { rec.sent = offset + e.loaded; sampleRate(q); paintProgress(key); };
    const finish = () => q.xhrs.delete(x);
    x.onload = () => {
      finish();
      let j = {}; try { j = JSON.parse(x.responseText); } catch {}
      if (x.status < 300) return resolve(j);
      const err = new Error(j.error || "HTTP " + x.status); err.retry = !!j.retry; reject(err);
    };
    x.onerror = () => { finish(); const e = new Error("connection error"); e.retry = true; reject(e); };
    x.onabort = () => { finish(); reject(new Error("cancelled")); };
    x.send(it.file.slice(offset));
  });
}

function sentBytes(q) {
  let b = q.doneBytes;
  for (const r of q.active.values()) b += r.sent;
  return b;
}

function sampleRate(q) {
  const now = performance.now(), b = sentBytes(q);
  if (!q.lastT) { q.lastT = now; q.lastB = b; return; }
  if (now - q.lastT < 700) return;
  const r = ((b - q.lastB) / (now - q.lastT)) * 1000;
  q.rate = q.rate ? q.rate * 0.7 + r * 0.3 : r;
  q.lastT = now; q.lastB = b;
}

function paintProgress(key) {
  const q = queues.get(key), card = cards.get(key);
  if (!q || !card) return;
  card.querySelector(".progress").classList.remove("hidden");
  const running = q.workers > 0;
  card.querySelector(".cancel").classList.toggle("hidden", !running);
  const sent = sentBytes(q);
  const overall = q.totalBytes ? sent / q.totalBytes : q.total ? q.done / q.total : 1;
  card.querySelector(".fill").style.width = Math.min(100, overall * 100).toFixed(1) + "%";
  let text;
  if (running) {
    const act = [...q.active.entries()];
    const first = act[0];
    const name = first ? first[0].path + (act.length > 1 ? ` (+${act.length - 1} more)` : "") : "";
    text = q.total > 1 ? `Sending ${q.done + 1}–${Math.min(q.total, q.done + act.length)} of ${q.total} · ${Math.floor(overall * 100)}% — ${name}`
                       : `Sending ${name} · ${Math.floor(overall * 100)}%`;
    const noted = act.find(([, r]) => r.note);
    if (noted) text += ` · ${noted[1].note}`;
    else if (q.rate > 0) {
      const left = (q.totalBytes - sent) / q.rate;
      text += ` · ${fmtSize(q.rate)}/s` + (left > 5 ? ` · ${fmtLeft(left)}` : "");
    }
    const resumed = act.find(([, r]) => r.resumedAt > 0);
    if (resumed && !noted) text += ` · resumed at ${fmtSize(resumed[1].resumedAt)}`;
  } else if (q.cancelled) {
    text = `Cancelled — ${q.done - q.failed} of ${q.total} sent. Send again to resume.`;
  } else {
    text = `Done: ${q.total - q.failed} of ${q.total} sent (${fmtSize(q.totalBytes)})` + (q.failed ? ` · ${q.failed} failed (see Activity)` : " ✓");
  }
  const pt = card.querySelector(".ptext");
  pt.textContent = text; pt.title = text;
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
  // Collapse a folder send ("game/…" × 500) into one line.
  const grouped = [];
  for (const e of events.slice(0, 2000)) {
    const top = e.name.includes("/") ? e.name.split("/")[0] + "/" : null;
    const last = grouped[grouped.length - 1];
    if (top && last && last.top === top && last.dir === e.dir && last.friend === e.friend && last.ok === e.ok && e.ok &&
        (e.dir === "in" || e.dir === "out") && Math.abs(new Date(last.time) - new Date(e.time)) < 120000) {
      last.count++; last.size += e.size;
      continue;
    }
    grouped.push({ ...e, top, count: 1 });
  }
  for (const g of grouped.slice(0, 200)) {
    const e = g.count > 1 ? { ...g, name: `${g.top} (${g.count} files)` } : g;
    const li = el("li");
    const icon = { in: "↓", out: "↑", pair: "★", sync: "⟳" }[e.dir] || "•";
    let text;
    if (e.dir === "pair") text = `${e.friend} connected with you`;
    else if (e.dir === "sync") text = `shared folder with ${e.friend}: ${e.name}`;
    else text = `${e.dir === "in" ? "from" : "to"} ${e.friend}: ${e.name}`;
    li.append(
      el("span", "t", hhmm(e.time)),
      el("span", e.dir === "pair" ? "in" : e.dir, icon),
      el("span", "n", text),
      el("span", "s", e.dir === "pair" || e.dir === "sync" ? "" : e.ok ? fmtSize(e.size) : "failed"),
    );
    li.querySelector(".n").title = text;
    if (!e.ok && e.error) li.append(el("span", "err", e.error));
    ul.append(li);
  }
}

// ---------- messages ----------
let msgSig = "";
function renderMessages(msgs) {
  const sig = msgs.length + ":" + (msgs[0] ? msgs[0].time : "");
  if (sig === msgSig) return;
  msgSig = sig;
  const ul = $("messages");
  ul.replaceChildren();
  $("noMessages").classList.toggle("hidden", msgs.length > 0);
  for (const m of msgs) {
    const li = el("li");
    const head = el("div", "mhead");
    head.append(el("span", m.dir, m.dir === "in" ? "↓" : "↑"), el("span", "who", `${m.dir === "in" ? "from" : "to"} ${m.friend} · ${hhmm(m.time)}`));
    const copy = el("button", "ghost small", "Copy");
    copy.onclick = async () => {
      try { await writeClipboard(m.text); copy.textContent = "Copied ✓"; } catch { copy.textContent = "Copy failed"; }
      setTimeout(() => (copy.textContent = "Copy"), 1500);
    };
    head.append(copy);
    li.append(head, el("pre", "", m.text)); // plain text, never rendered as HTML
    ul.append(li);
  }
}

// ---------- browser notifications (only when there's no tray icon) ----------
let seenUntil = null, unread = 0;
function notifyNew(events, msgs) {
  const items = [
    ...events.filter((e) => e.ok && (e.dir === "in" || e.dir === "pair" || e.dir === "sync")).map((e) => ({ t: e.time,
      title: e.dir === "pair" ? `${e.friend} connected with you` : e.dir === "sync" ? `Shared folder updated from ${e.friend}` : `${e.friend} sent you a file`,
      body: e.dir === "pair" ? "" : e.dir === "sync" ? e.name : `${e.name} (${fmtSize(e.size)})` })),
    ...msgs.filter((m) => m.dir === "in").map((m) => ({ t: m.time, title: `Message from ${m.friend}`, body: m.text.slice(0, 140) })),
  ];
  const newest = items.reduce((a, i) => (i.t > a ? i.t : a), "");
  if (seenUntil === null) { seenUntil = newest; return; }
  const fresh = items.filter((i) => i.t > seenUntil);
  if (newest > seenUntil) seenUntil = newest;
  if (!fresh.length) return;
  if (document.hidden) { unread += fresh.length; document.title = `(${unread}) Courier`; }
  if ("Notification" in window && Notification.permission === "granted") {
    const first = fresh[0];
    new Notification(fresh.length > 1 ? `${fresh.length} new items in Courier` : first.title,
      { body: fresh.length > 1 ? fresh.map((i) => i.title).join("\n") : first.body, tag: "courier", icon: "/favicon.png" });
  }
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) { unread = 0; document.title = "Courier"; } });
if (!ANDROID && "Notification" in window && Notification.permission === "default") $("notifyBtn").classList.remove("hidden");
$("notifyBtn").onclick = async () => {
  const p = await Notification.requestPermission();
  $("notifyBtn").classList.add("hidden");
  if (p === "granted") new Notification("Courier notifications are on", { body: "You'll be told when files or messages arrive.", icon: "/favicon.png" });
};

// ---------- buttons ----------
const DOWNLOAD = "https://github.com/DrNoisewater/Courier/releases/latest/download/Courier-windows-x64.exe";
const APK = "https://github.com/DrNoisewater/Courier/releases/latest/download/Courier-android.apk";
async function writeClipboard(text) {
  if (ANDROID) return window.CourierAndroid.copy(text);
  await navigator.clipboard.writeText(text);
}
async function copyText(btn, text) {
  try { await writeClipboard(text); }
  catch { const t = el("textarea", "", text); document.body.append(t); t.select(); document.execCommand("copy"); t.remove(); }
  const label = btn.textContent;
  btn.textContent = "Copied ✓"; btn.disabled = true;
  setTimeout(() => { btn.textContent = label; btn.disabled = false; }, 1500);
}
const inviteMessage = () => `Let's send each other files with Courier. No sign-up.

1. Get it:
Windows: ${DOWNLOAD}
Android: ${APK}
2. Open it and type this under "Got an invite code?":

${S.me.code}`;
$("copyMsg").onclick = (e) => copyText(e.target, inviteMessage());
if (ANDROID) {
  $("copyMsg").textContent = "Share invite";
  $("copyMsg").onclick = () => { if (S) window.CourierAndroid.shareText(inviteMessage()); };
}
$("copyCode").onclick = (e) => copyText(e.target, S.me.code);
$("copyInvite").onclick = (e) => copyText(e.target, S.me.invite);
$("friendInvite").onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); $("addFriend").click(); } };
$("newInvite").onclick = async () => {
  if (!confirm("Make a new invite code? The current one will stop working.")) return;
  await api("POST", "/api/invite/new"); refresh();
};
$("addFriend").onclick = async () => {
  const msg = $("addMsg"), btn = $("addFriend");
  if (btn.disabled || !$("friendInvite").value.trim()) return;
  btn.disabled = true;
  msg.textContent = "Looking for your friend…";
  try {
    const r = await api("POST", "/api/friends", { invite: $("friendInvite").value, name: $("friendName").value });
    msg.textContent = `Connecting… Optional safety check: their code is ${r.fingerprint} — it should match the code at the top of their Courier.`;
    $("friendInvite").value = ""; $("friendName").value = "";
    refresh();
  } catch (e) { msg.textContent = "⚠ " + e.message; }
  btn.disabled = false;
};
$("saveRelay").onclick = async () => {
  try { await api("POST", "/api/relay", { code: $("relayCode").value }); $("relayMsg").textContent = "Saved. Connecting…"; $("relayCode").value = ""; refresh(); }
  catch (e) { $("relayMsg").textContent = "⚠ " + e.message; }
};
$("clearRelay").onclick = async () => {
  if (!confirm("Remove the relay? Courier will only connect directly.")) return;
  await api("POST", "/api/relay", { code: "" }); refresh();
};
$("saveSettings").onclick = async () => {
  try {
    await api("POST", "/api/settings", { name: $("setName").value, advertise: $("setAdvertise").value, receiveDir: $("setDir").value });
    $("setMsg").textContent = "Saved.";
    refresh();
  } catch (e) { $("setMsg").textContent = "⚠ " + e.message; }
};
$("browseDir").onclick = async () => {
  try {
    const r = await api("POST", "/api/pick-folder", { start: $("setDir").value, title: "Where should received files be saved?" });
    if (!r.cancelled) { $("setDir").value = r.path; $("setMsg").textContent = "Click Save settings to use this folder."; }
  } catch (e) { alert(e.message); }
};
$("autostart").onchange = async () => {
  try { await api("POST", "/api/autostart", { enabled: $("autostart").checked }); }
  catch (e) { alert("Couldn't change that: " + e.message); }
  refresh();
};
$("updateAuto").onchange = () => updateRequest("auto", { enabled: $("updateAuto").checked }, "Couldn't change that: ");
$("updateBtn").onclick = () => updateRequest($("updateBtn").dataset.action, undefined, "Couldn't update: ");
$("refresh").onclick = async () => { await api("POST", "/api/ping"); refresh(); };
$("openFolder").onclick = () => ANDROID ? window.CourierAndroid.openReceived() : api("POST", "/api/open").catch((e) => alert(e.message));
$("quit").onclick = async () => {
  if (!confirm(ANDROID ? "Quit Courier? Friends can't send you files until you open it again."
    : "Quit Courier? Friends can't send you files and folder sync stops until you start it again.")) return;
  await api("POST", "/api/quit").catch(() => {});
  if (ANDROID) return document.body.replaceChildren(el("p", "stopped", "Courier has stopped.")); // the app closes itself
  document.body.innerHTML = "<p style='padding:40px'>Courier has stopped. You can close this tab.</p>";
};

// ---------- files handed over by the Android app ----------
let shareFiles = [];       // waiting in Courier for a friend to be picked
let shareSig = "", shareBusy = false;

// The app has copied files in. With a key they're for that friend; without one
// (the phone's Share menu) we ask who.
window.onSharedFiles = async (key) => {
  try {
    if (key) {
      await api("POST", "/api/shared/send?key=" + encodeURIComponent(key));
      await refresh();
      return;
    }
    const { files } = await api("GET", "/api/shared");
    if (!files || !files.length) return;
    for (let i = 0; !S && i < 60; i++) { await refresh(); if (!S) await sleep(500); }
    if (!S) throw new Error("Courier isn't answering. Close it and open it again.");
    openShare(files);
  } catch (e) { alert("Couldn't send: " + e.message); }
};

// Android's Back button: close whatever is on top. False means nothing was open.
window.onBack = () => {
  if ($("shareDlg").open) { cancelShare(); return true; }
  return false;
};

function openShare(files) {
  shareFiles = files;
  const n = files.length, shown = 5;
  $("shareTitle").textContent = `Send ${n} file${n === 1 ? "" : "s"} to…`;
  const rows = files.slice(0, shown).map((f) => {
    const li = el("li");
    li.append(el("span", "n", f.name), el("span", "s", fmtSize(f.size)));
    return li;
  });
  if (n > shown) rows.push(el("li", "more", `and ${n - shown} more`));
  $("shareList").replaceChildren(...rows);
  $("shareTotal").textContent = n === 1 ? "" : "Total: " + fmtSize(files.reduce((a, f) => a + f.size, 0));
  $("shareErr").textContent = "";
  shareSig = "";
  paintShareFriends();
  if (!$("shareDlg").open) $("shareDlg").showModal();
}

function paintShareFriends() {
  const friends = (S && S.friends) || [];
  const sig = JSON.stringify([shareBusy, friends.map((f) => [f.key, f.name, f.online, f.pending])]);
  if (sig === shareSig) return; // don't replace buttons under a finger
  shareSig = sig;
  if (!friends.length) {
    $("shareFriends").replaceChildren(el("p", "empty", "No friends in Courier yet. Connect with someone first, then share the files again."));
    return;
  }
  $("shareFriends").replaceChildren(...friends.map((f) => {
    const b = el("button", "ghost share-to"), who = el("span", "who");
    who.append(el("span", "fname", f.name),
      el("span", "fmeta", f.pending ? "still connecting…" : f.online ? "online" : `sends when ${f.name} is online`));
    b.append(el("span", f.online && !f.pending ? "dot on" : "dot"), who);
    b.disabled = f.pending || shareBusy;
    b.onclick = () => sendShare(f.key);
    return b;
  }));
}

async function sendShare(key) {
  if (shareBusy || !shareFiles.length) return;
  shareBusy = true; paintShareFriends();
  $("shareCancel").disabled = true;
  $("shareErr").textContent = "";
  try {
    await api("POST", "/api/shared/send?key=" + encodeURIComponent(key));
    shareFiles = [];
    $("shareDlg").close();
    await refresh();
    const card = cards.get(key);
    if (card) card.scrollIntoView({ block: "center" });
  } catch (e) { $("shareErr").textContent = "⚠ Couldn't send: " + e.message; }
  shareBusy = false; $("shareCancel").disabled = false;
  paintShareFriends();
}

async function cancelShare() {
  if (shareBusy) return;
  shareFiles = [];
  $("shareDlg").close();
  try { await api("POST", "/api/shared/clear"); }
  catch (e) { alert("Couldn't cancel: " + e.message); }
}
$("shareCancel").onclick = cancelShare;
$("shareDlg").oncancel = (e) => { e.preventDefault(); cancelShare(); };

// Stop the browser from opening files dropped outside a drop zone.
window.addEventListener("dragover", (e) => e.preventDefault());
window.addEventListener("drop", (e) => e.preventDefault());

refresh();
// On a phone the app often sits in the background: don't use battery on a page nobody sees.
setInterval(() => { if (!ANDROID || !document.hidden) refresh(); }, 2000);
if (ANDROID) document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
