"use strict";
// Sending from this page: drop, pickers, and the queue that resumes and retries.
const JUNK = new Set([".git", "node_modules", "__pycache__", ".venv", ".vs"]);
const PARALLEL = 3;     // files uploaded at once per friend
const MAX_TRIES = 40;   // with backoff ≈ 35 minutes of retrying per file
const queues = new Map();   // key -> send queue

const skipJunk = () => $("skipJunk").checked;
function filterJunk(items) {
  if (!skipJunk()) return items;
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
    if (skipJunk() && JUNK.has(entry.name)) return;
    const reader = entry.createReader();
    for (;;) {
      const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
      if (!batch.length) break;
      for (const e of batch) await walk(e, prefix + entry.name + "/", out);
    }
  }
}

let pickFor = null; // who the open file dialog is for
function pickFiles(key) {
  if (ANDROID) return window.CourierAndroid.pickFiles(key);
  pickFor = key; $("fileInput").click();
}
function pickFolder(key) { pickFor = key; $("folderInput").click(); }
$("fileInput").onchange = () => { enqueue(pickFor, [...$("fileInput").files].map((x) => ({ file: x, path: x.name }))); $("fileInput").value = ""; };
$("folderInput").onchange = () => { enqueue(pickFor, filterJunk([...$("folderInput").files].map((x) => ({ file: x, path: x.webkitRelativePath || x.name })))); $("folderInput").value = ""; };

// Each file gets a stable id from friend + path + size + modified time, so
// sending the same file again after a drop resumes instead of restarting.
async function transferId(key, it) {
  const src = `${key}|${it.path}|${it.file.size}|${it.file.lastModified}`;
  const h = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(src)));
  return [...h.slice(0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}
const newBatch = () => [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, "0")).join("");

function enqueue(key, items) {
  if (!key || !items.length) return;
  let q = queues.get(key);
  if (!q || !q.workers) {
    q = { items: [], workers: 0, done: 0, failed: 0, total: 0, totalBytes: 0, doneBytes: 0,
          active: new Map(), xhrs: new Set(), rate: 0, lastT: 0, lastB: 0, cancelled: false,
          batch: newBatch(), failedItems: [], error: "", title: "", endedAt: 0 };
    queues.set(key, q);
    const top = items[0].path.includes("/") ? items[0].path.split("/")[0] + "/" : "";
    q.title = top && items.every((it) => it.path.startsWith(top)) ? top : items.length === 1 ? items[0].path : "";
  } else q.title = "";
  q.items.push(...items);
  q.total += items.length;
  q.totalBytes += items.reduce((a, it) => a + it.file.size, 0);
  while (q.workers < PARALLEL && q.workers < q.items.length) worker(key, q);
  changed();
}

async function worker(key, q) {
  q.workers++;
  while (q.items.length && !q.cancelled) {
    const it = q.items.shift();
    const rec = { sent: 0, note: "", resumedAt: 0 };
    q.active.set(it, rec);
    for (let attempt = 1; ; attempt++) {
      changed();
      try { await sendOne(key, it, q, rec); break; }
      catch (e) {
        if (q.cancelled) break;
        if (!e.retry || attempt >= MAX_TRIES) { q.failed++; q.failedItems.push(it); q.error = shortErr(e.message); break; }
        const wait = Math.min(60, 5 * 2 ** Math.min(attempt - 1, 4));
        for (let t = wait; t > 0 && !q.cancelled; t--) {
          rec.note = `${shortErr(e.message)}. Trying again in ${t}s, from where it stopped.`;
          changed();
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
  if (!q.workers) {
    q.endedAt = Date.now();
    // A clean finish clears itself; anything that went wrong waits to be read.
    if (!q.failed && !q.cancelled) setTimeout(() => { if (queues.get(key) === q) { queues.delete(key); changed(); } }, 8000);
  }
  changed();
}

function cancelQueue(key) {
  confirmDialog({ title: "Stop sending?", body: "Partly sent files resume if you send them again later.", ok: "Stop sending", danger: true }).then((yes) => {
    const q = queues.get(key);
    if (!yes || !q || !q.workers) return;
    q.cancelled = true; q.items = [];
    for (const x of q.xhrs) x.abort();
    changed();
  });
}

const shortErr = (m) => {
  if (/connection|tcp|EOF|reset|broken pipe|network error/i.test(m) && !/offline/.test(m)) return "Connection dropped";
  return m.length > 80 ? m.slice(0, 77) + "…" : m;
};

async function sendOne(key, it, q, rec) {
  const id = await transferId(key, it);
  const qs = `key=${qk(key)}&path=${encodeURIComponent(it.path)}&size=${it.file.size}&id=${id}` +
    `&batch=${q.batch}&files=${q.total}&bytes=${q.totalBytes}`;
  const offer = await api("POST", "/api/send/offer?" + qs);
  const offset = offer.offset || 0;
  rec.resumedAt = offset;
  rec.sent = offset;
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    q.xhrs.add(x);
    x.open("POST", "/api/send?token=" + encodeURIComponent(offer.token));
    x.setRequestHeader("X-Courier", "1");
    x.upload.onprogress = (e) => { rec.sent = offset + e.loaded; sampleRate(q); changed(); };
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
