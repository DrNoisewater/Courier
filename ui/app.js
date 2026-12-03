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
  if (!r.ok) { const e = new Error(j.error || r.statusText); e.retry = !!j.retry; throw e; }
  return j;
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const fmtTime = (sec) => {
  if (!isFinite(sec) || sec < 0) return "";
  if (sec < 60) return "less than a minute left";
  if (sec < 3600) return "about " + Math.round(sec / 60) + " min left";
  const h = Math.floor(sec / 3600), m = Math.round((sec % 3600) / 60);
  return "about " + h + " h" + (m ? " " + m + " min" : "") + " left";
};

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
  $("noRelayWarn").classList.toggle("hidden", !!s.me.relay);
  renderRelay(s.me.relay);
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
  renderMessages(s.messages);
  notifyNew(s.events, s.messages);
}

function renderRelay(r) {
  const st = $("relayStatus");
  if (!r) {
    st.textContent = "Not set up. Paste a relay code below, or connect using an invite from someone who has one.";
    st.className = "hint";
    $("relayDetails").open = true;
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
    const dot = card.querySelector(".dot");
    dot.classList.toggle("on", f.online && !f.pending);
    card.querySelector(".fvia").textContent = f.pending ? "connecting…" : f.online ? (f.via === "relay" ? "online via relay" : "online · direct") : "offline";
    dot.title = f.online ? "Online" : "Offline — Courier isn't running on their side, or the address is wrong";
  }
}

function buildFriend(f) {
  const card = $("friendTpl").content.firstElementChild.cloneNode(true);
  card.querySelector(".fname").textContent = f.name;
  card.querySelector(".ffp").textContent = f.fingerprint;
  if (f.pending) {
    const p = el("div", "pending", `Waiting for ${f.name} to open Courier to finish connecting…`);
    card.querySelector(".friend-top").after(p);
  }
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
  const msgInput = card.querySelector(".msgInput"), msgSend = card.querySelector(".msgSend");
  const sendMsg = async () => {
    const text = msgInput.value;
    if (!text.trim()) return;
    msgSend.disabled = true;
    try { await api("POST", "/api/text", { key: f.key, text }); msgInput.value = ""; msgInput.rows = 1; refresh(); }
    catch (e) { alert("Couldn't send: " + e.message); }
    msgSend.disabled = false;
  };
  msgSend.onclick = sendMsg;
  msgInput.onkeydown = (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); sendMsg(); } };
  msgInput.oninput = () => { msgInput.rows = Math.min(10, Math.max(1, msgInput.value.split("\n").length)); };
  card.querySelector(".cancel").onclick = () => {
    const q = queues.get(f.key);
    if (!q || !q.running || !confirm("Cancel the remaining transfers? Partly sent files can resume if you send them again later.")) return;
    q.cancelled = true; q.items = [];
    if (q.xhr) q.xhr.abort();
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
  if (!q || !q.running) {
    q = { items: [], running: false, done: 0, failed: 0, total: 0, totalBytes: 0, doneBytes: 0,
          current: null, curSent: 0, rate: 0, note: "", friend, cancelled: false, xhr: null };
  }
  q.items.push(...items);
  q.total += items.length;
  q.totalBytes += items.reduce((a, it) => a + it.file.size, 0);
  queues.set(friend.key, q);
  if (!q.running) runQueue(friend.key);
}

const MAX_TRIES = 40; // with backoff ≈ 35 minutes of retrying per file

async function runQueue(key) {
  const q = queues.get(key);
  q.running = true;
  while (q.items.length && !q.cancelled) {
    const it = q.items.shift();
    q.current = it; q.curSent = 0; q.note = "";
    for (let attempt = 1; ; attempt++) {
      paintProgress(key);
      try {
        await sendOne(key, it, q);
        q.note = "";
        break;
      } catch (e) {
        if (q.cancelled) break;
        if (!e.retry || attempt >= MAX_TRIES) { q.failed++; q.note = ""; break; }
        const wait = Math.min(60, 5 * 2 ** Math.min(attempt - 1, 4));
        for (let t = wait; t > 0 && !q.cancelled; t--) {
          q.note = `${shortErr(e.message)} — retrying in ${t}s, will pick up where it stopped`;
          paintProgress(key);
          await sleep(1000);
        }
      }
    }
    q.doneBytes += it.file.size;
    q.done++;
    refresh();
  }
  q.running = false; q.current = null;
  paintProgress(key);
}

const shortErr = (m) => {
  if (/connection|tcp|EOF|reset|broken pipe|network error/i.test(m) && !/offline/.test(m)) return "Connection dropped";
  return m.length > 80 ? m.slice(0, 77) + "…" : m;
};

async function sendOne(key, it, q) {
  const id = await transferId(key, it);
  const qs = `key=${encodeURIComponent(key)}&path=${encodeURIComponent(it.path)}&size=${it.file.size}&id=${id}`;
  const offer = await api("POST", "/api/send/offer?" + qs);
  const offset = offer.offset || 0;
  q.resumedAt = offset;
  q.note = "";
  q.curSent = offset;
  let lastT = performance.now(), lastB = offset;
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    q.xhr = x;
    x.open("POST", "/api/send?token=" + encodeURIComponent(offer.token));
    x.setRequestHeader("X-Courier", "1");
    x.upload.onprogress = (e) => {
      q.curSent = offset + e.loaded;
      const now = performance.now();
      if (now - lastT > 500) {
        const r = ((q.curSent - lastB) / (now - lastT)) * 1000;
        q.rate = q.rate ? q.rate * 0.7 + r * 0.3 : r;
        lastT = now; lastB = q.curSent;
      }
      paintProgress(key);
    };
    x.onload = () => {
      q.xhr = null;
      let j = {}; try { j = JSON.parse(x.responseText); } catch {}
      if (x.status < 300) return resolve(j);
      const err = new Error(j.error || "HTTP " + x.status); err.retry = !!j.retry; reject(err);
    };
    x.onerror = () => { q.xhr = null; const e = new Error("connection error"); e.retry = true; reject(e); };
    x.onabort = () => { q.xhr = null; reject(new Error("cancelled")); };
    x.send(it.file.slice(offset));
  });
}

function paintProgress(key) {
  const q = queues.get(key), card = cards.get(key);
  if (!q || !card) return;
  card.querySelector(".progress").classList.remove("hidden");
  card.querySelector(".cancel").classList.toggle("hidden", !q.running);
  const sentBytes = q.doneBytes + (q.running && q.current ? q.curSent : 0);
  const overall = q.totalBytes ? sentBytes / q.totalBytes : q.total ? q.done / q.total : 1;
  card.querySelector(".fill").style.width = Math.min(100, overall * 100).toFixed(1) + "%";
  let text;
  if (q.running && q.current) {
    const it = q.current, pct = it.file.size ? Math.floor((q.curSent / it.file.size) * 100) : 100;
    text = `Sending ${q.done + 1} of ${q.total} — ${it.path} · ${pct}%`;
    if (q.note) text += ` · ${q.note}`;
    else if (q.rate > 0) {
      const left = (q.totalBytes - sentBytes) / q.rate;
      text += ` · ${fmtSize(q.rate)}/s` + (left > 5 ? ` · ${fmtTime(left)}` : "");
    }
    if (q.resumedAt && !q.note) text += ` · resumed at ${fmtSize(q.resumedAt)}`;
  } else if (q.cancelled) {
    text = `Cancelled — ${q.done - q.failed} of ${q.total} sent. Send again to resume.`;
  } else {
    text = `Done: ${q.total - q.failed} of ${q.total} sent (${fmtSize(q.totalBytes)})` + (q.failed ? ` · ${q.failed} failed (see Activity)` : " ✓");
  }
  card.querySelector(".ptext").textContent = text;
  card.querySelector(".ptext").title = text;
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
    head.append(
      el("span", m.dir, m.dir === "in" ? "↓" : "↑"),
      el("span", "who", `${m.dir === "in" ? "from" : "to"} ${m.friend} · ${new Date(m.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`),
    );
    const copy = el("button", "ghost small", "Copy");
    copy.onclick = async () => {
      try { await navigator.clipboard.writeText(m.text); copy.textContent = "Copied ✓"; } catch { copy.textContent = "Copy failed"; }
      setTimeout(() => (copy.textContent = "Copy"), 1500);
    };
    head.append(copy);
    li.append(head, el("pre", "", m.text)); // shown as plain text, never rendered as HTML
    ul.append(li);
  }
}

// ---------- notifications ----------
let seenUntil = null, unread = 0;
function notifyNew(events, msgs) {
  const items = [
    ...events.filter((e) => e.ok && (e.dir === "in" || e.dir === "pair")).map((e) => ({ t: e.time, title: e.dir === "pair" ? `${e.friend} connected with you` : `${e.friend} sent you a file`, body: e.dir === "pair" ? "" : `${e.name} (${fmtSize(e.size)})` })),
    ...msgs.filter((m) => m.dir === "in").map((m) => ({ t: m.time, title: `Message from ${m.friend}`, body: m.text.slice(0, 140) })),
  ];
  const newest = items.reduce((a, i) => (i.t > a ? i.t : a), "");
  if (seenUntil === null) { seenUntil = newest; return; } // don't notify for old stuff on load
  const fresh = items.filter((i) => i.t > seenUntil);
  if (newest > seenUntil) seenUntil = newest;
  if (!fresh.length) return;
  if (document.hidden) { unread += fresh.length; document.title = `(${unread}) Courier`; }
  if ("Notification" in window && Notification.permission === "granted") {
    const first = fresh[0];
    new Notification(fresh.length > 1 ? `${fresh.length} new items in Courier` : first.title, { body: fresh.length > 1 ? fresh.map((i) => i.title).join("\n") : first.body, tag: "courier" });
  }
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) { unread = 0; document.title = "Courier"; } });
if ("Notification" in window && Notification.permission === "default") $("notifyBtn").classList.remove("hidden");
$("notifyBtn").onclick = async () => {
  const p = await Notification.requestPermission();
  $("notifyBtn").classList.add("hidden");
  if (p === "granted") new Notification("Courier notifications are on", { body: "You'll be told when files or messages arrive." });
};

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
      el("span", e.dir === "pair" ? "in" : e.dir, e.dir === "in" ? "↓" : e.dir === "out" ? "↑" : "★"),
      el("span", "n", e.dir === "pair" ? `${e.friend} connected with you` : `${e.dir === "in" ? "from" : "to"} ${e.friend}: ${e.name}`),
      el("span", "s", e.dir === "pair" ? "" : e.ok ? fmtSize(e.size) : "failed"),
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
    msg.textContent = `Connecting… Optional safety check: their code is ${r.fingerprint} — it should match the code at the top of their Courier.`;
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

$("newInvite").onclick = async () => {
  if (!confirm("Make a new invite code? The current one will stop working.")) return;
  await api("POST", "/api/invite/new"); refresh();
};
$("saveRelay").onclick = async () => {
  try { await api("POST", "/api/relay", { code: $("relayCode").value }); $("relayMsg").textContent = "Saved. Connecting…"; $("relayCode").value = ""; refresh(); }
  catch (e) { $("relayMsg").textContent = "⚠ " + e.message; }
};
$("clearRelay").onclick = async () => {
  if (!confirm("Remove the relay? Friends outside your network won't be able to reach you.")) return;
  await api("POST", "/api/relay", { code: "" }); refresh();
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
