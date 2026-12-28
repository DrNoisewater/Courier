"use strict";
// "Add a friend": four word boxes on one side, your own code on the other.
const DOWNLOAD = "https://github.com/DrNoisewater/Courier/releases/latest/download/Courier-windows-x64.exe";
const APK = "https://github.com/DrNoisewater/Courier/releases/latest/download/Courier-android.apk";
const ICONS = [["person", "Person"], ["pc", "Computer"], ["phone", "Phone"], ["server", "Server"]];

function iconPicker(box, current, onPick) {
  box.replaceChildren(...ICONS.map(([v, label]) => {
    const b = el("button", "iconpick");
    b.type = "button"; b.dataset.v = v;
    b.setAttribute("aria-pressed", String(v === current));
    b.append(icon(v), el("span", "", label));
    b.onclick = () => { paintPicker(box, v); onPick(v); };
    return b;
  }));
}
const paintPicker = (box, v) => { for (const b of box.children) b.setAttribute("aria-pressed", String(b.dataset.v === v)); };

let words = [], wordSet = new Set(), longCode = "", addIcon = "", addBusy = false, resultKey = null;
async function loadWords() {
  if (words.length) return;
  try { words = await api("GET", "/api/words"); wordSet = new Set(words); checkWords(); } catch { /* older engine: it checks on Connect */ }
}

const boxes = [], ticks = [];
const val = (b) => b.value.trim().toLowerCase();
for (let i = 0; i < 4; i++) {
  const wrap = el("div", "word"), b = el("input", "field");
  b.id = "w" + i; b.type = "text"; b.autocomplete = "off"; b.spellcheck = false;
  b.setAttribute("autocapitalize", "off"); b.setAttribute("autocorrect", "off");
  b.setAttribute("enterkeyhint", i < 3 ? "next" : "go");
  b.setAttribute("aria-label", "Word " + (i + 1) + " of 4");
  b.placeholder = "word " + (i + 1);
  const tick = icon("check", "tick");
  wrap.append(b, tick); $("words").append(wrap);
  boxes.push(b); ticks.push(tick);

  // While a phone keyboard or dictation is still working on the text, rewriting
  // the box makes it repeat words. So wait until it's done, or has paused.
  b.oninput = (e) => {
    clearTimeout(b._wait);
    if (!e.isComposing) { takeText(i, b.value, false); return; }
    if (/[a-z][^a-z]+[a-z]/i.test(b.value)) b._wait = setTimeout(() => takeText(i, b.value, false), 1500);
    else checkWords();
  };
  b.addEventListener("compositionend", () => { clearTimeout(b._wait); takeText(i, b.value, false); });
  b.addEventListener("paste", (e) => {
    const t = e.clipboardData && e.clipboardData.getData("text");
    if (!t) return;
    e.preventDefault(); takeText(i, t, true);
  });
  b.onkeydown = (e) => {
    if (e.key === "Enter") {
      e.preventDefault(); complete(i);
      if (ready()) connect(); else focusBox(Math.min(3, i + 1));
    } else if (e.key === "Backspace" && !b.value && i) { e.preventDefault(); focusBox(i - 1); }
  };
  // Android keyboards often send no keydown, but do announce the deletion.
  b.addEventListener("beforeinput", (e) => { if (e.inputType === "deleteContentBackward" && !b.value && i) { e.preventDefault(); focusBox(i - 1); } });
  b.onfocus = () => { loadWords(); checkWords(); };
  b.onblur = () => setTimeout(() => { if (document.activeElement !== b) { complete(i); checkWords(); } }, 0);
}
function focusBox(i) { boxes[i].focus(); const n = boxes[i].value.length; boxes[i].setSelectionRange(n, n); }

// Four words from a message: the dashed code if there is one.
function findCode(s) {
  const known = (w) => !words.length || wordSet.has(w) || (w.length >= 4 && words.some((c) => c.startsWith(w.slice(0, 4))));
  const all = [...s.matchAll(/\b[a-z]+(?:-[a-z]+){3}\b/g)].map((m) => m[0].split("-"));
  return all.reverse().find((c) => c.every(known)) || null;
}

function takeText(i, raw, pasted) {
  $("addMsg").textContent = "";
  show($("addResult"), false);
  const long = raw.match(/courier1-[A-Za-z0-9_\-+/=]+/i);
  if (long) { setLong(long[0]); return; }
  const s = raw.toLowerCase(), found = findCode(s);
  if (found) { fill(0, found); return; }
  const parts = s.split(/[^a-z]+/).filter(Boolean);
  // Dictation can repeat the words it already put in the boxes before this one.
  if (i && parts.length > i && parts.length < 4 && boxes.slice(0, i).every((b, j) => val(b) === parts[j])) parts.splice(0, i);
  const separated = /[^a-z]/.test(s);
  if (parts.length > 4) {
    // Words without dashes somewhere inside a longer message.
    for (let j = parts.length - 4; j >= 0 && words.length; j--) {
      const run = parts.slice(j, j + 4);
      if (run.every((w) => w.length > 2 && wordSet.has(w))) { fill(0, run); return; }
    }
    $("addMsg").textContent = "Couldn't find a four-word code in that.";
    boxes[i].value = "";
  } else if (parts.length > 1) {
    fill(parts.length === 4 ? 0 : i, parts);
    return;
  } else {
    if (boxes[i].value !== (parts[0] || "")) boxes[i].value = parts[0] || "";
    if (parts.length && (separated || pasted)) {
      complete(i);
      if (i < 3) focusBox(i + 1);
    }
  }
  checkWords();
}

function fill(at, parts) {
  let last = at;
  for (let j = 0; j < parts.length && at + j < 4; j++) { last = at + j; boxes[last].value = parts[j]; complete(last); }
  // Move on to the next empty box, or to Connect.
  const empty = boxes.findIndex((b) => !b.value);
  checkWords();
  if (empty >= 0) focusBox(empty);
  else { boxes[last].blur(); $("addFriend").focus({ preventScroll: true }); }
}

// The first four letters are enough to finish a word.
function complete(i) {
  const v = val(boxes[i]);
  const hit = v.length < 4 || wordSet.has(v) ? v : words.find((w) => w.startsWith(v));
  if (hit && hit !== boxes[i].value) boxes[i].value = hit;
}

function setLong(code) {
  longCode = code;
  for (const b of boxes) b.value = "";
  show($("words"), !code); show($("longBox"), !!code);
  checkWords();
}
$("longClear").onclick = () => { setLong(""); focusBox(0); };

const ready = () => !!longCode || boxes.every((b) => val(b) && (!words.length || wordSet.has(val(b))));

function distance(a, b) {
  const row = [...Array(b.length + 1).keys()];
  for (let i = 0; i < a.length; i++) {
    let diag = row[0]; row[0] = i + 1;
    for (let j = 0; j < b.length; j++) {
      const next = Math.min(row[j + 1] + 1, row[j] + 1, diag + (a[i] === b[j] ? 0 : 1));
      diag = row[j + 1]; row[j + 1] = next;
    }
  }
  return row[b.length];
}

function checkWords() {
  let bad = -1;
  boxes.forEach((b, i) => {
    const v = val(b), ok = wordSet.has(v), focused = document.activeElement === b;
    const wrong = !!v && !!words.length && !ok && (!focused || !words.some((w) => w.startsWith(v)));
    b.parentElement.classList.toggle("ok", ok);
    b.parentElement.classList.toggle("wrong", wrong);
    b.setAttribute("aria-invalid", String(wrong));
    if (wrong && bad < 0) bad = i;
  });

  const msg = $("wordMsg");
  const sig = bad < 0 ? "" : bad + boxes[bad].value;
  if (msg.dataset.sig !== sig) {
    msg.dataset.sig = sig;
    msg.replaceChildren();
    if (bad >= 0) {
      const v = val(boxes[bad]);
      // Closest spelling; among equals, the one that starts the same way.
      const score = (w) => { let n = 0; while (n < v.length && w[n] === v[n]) n++; return distance(w, v) * 10 - n; };
      const best = words.reduce((a, w) => (score(w) < score(a) ? w : a), words[0]);
      msg.append(`“${v}” isn't one of the code words. `);
      if (distance(best, v) <= 2) {
        const fix = el("button", "link", `Did you mean ${best}?`);
        fix.onpointerdown = (e) => e.preventDefault();
        fix.onclick = () => { boxes[bad].value = best; checkWords(); if (bad < 3 && !boxes[bad + 1].value) focusBox(bad + 1); };
        msg.append(fix);
      } else msg.append("Check it with your friend.");
    }
  }

  const i = boxes.indexOf(document.activeElement);
  const v = i < 0 ? "" : val(boxes[i]);
  const hits = v && !(wordSet.has(v) && v.length > 3) ? words.filter((w) => w.startsWith(v)).slice(0, 4) : [];
  reconcile($("suggest"), hits, (w) => w, (w) => {
    const c = el("button", "chip", w);
    c.type = "button";
    c.onpointerdown = (e) => e.preventDefault(); // keep the keyboard up
    c.onclick = () => { const at = c._at; boxes[at].value = w; if (at < 3) focusBox(at + 1); checkWords(); };
    return c;
  }, (c) => { c._at = i; });

  const all = ready();
  setClass($("addFriend"), "btn big" + (all ? "" : " ghost"));
}

async function connect() {
  const btn = $("addFriend"), msg = $("addMsg");
  if (addBusy) return;
  const invite = longCode || boxes.map(val).filter(Boolean).join("-");
  if (!invite) { msg.textContent = "Enter your friend's four words first."; focusBox(0); return; }
  addBusy = true; btn.disabled = true;
  msg.className = "fieldmsg busy";
  msg.textContent = "Looking for your friend…";
  show($("addResult"), false);
  try {
    const name = $("friendName").value.trim();
    const r = await api("POST", "/api/friends", { invite, name });
    await refresh();
    const f = S && S.friends.find((x) => x.fingerprint === r.fingerprint);
    resultKey = f ? f.key : null;
    if (f && addIcon) await api("POST", "/api/friends/edit", { key: f.key, icon: addIcon }).catch(fail());
    msg.textContent = "";
    setText($("resTitle"), f ? `Connecting to ${f.name}` : "Connecting…");
    setText($("resSafety"), "To be sure it's really them: this safety code should match the one in their Courier settings.");
    setText($("resCode"), r.fingerprint);
    show($("resOpen"), !!resultKey);
    show($("addResult"), true);
    setLong(""); $("friendName").value = ""; addIcon = ""; paintPicker($("addIcons"), "");
    $("addResult").scrollIntoView({ block: "nearest" });
    refresh();
  } catch (e) { msg.className = "fieldmsg bad"; msg.textContent = e.message; }
  addBusy = false; btn.disabled = false;
}
$("addFriend").onclick = connect;
$("friendName").onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); connect(); } };
$("resOpen").onclick = () => resultKey && go("conn", resultKey);
iconPicker($("addIcons"), "", (v) => (addIcon = v));
const addDirty = () => !!(longCode || $("friendName").value.trim() || boxes.some((b) => b.value));

// ---------- your code ----------
// Copied text keeps the dashes: older versions need them.
const inviteMessage = () => `Let's send each other files with Courier. No sign-up.

1. Get it:
Windows: ${DOWNLOAD}
Android: ${APK}
2. Open Courier, tap "Add a friend" and type these four words:

${S.me.code}`;
if (ANDROID) $("copyMsg").textContent = "Share invite";
$("copyMsg").onclick = () => { if (S) ANDROID ? window.CourierAndroid.shareText(inviteMessage()) : copyText(inviteMessage(), "Message copied"); };
$("copyCode").onclick = () => S && copyText(S.me.code, "Code copied");
$("copyInvite").onclick = () => S && copyText(S.me.invite, "Long code copied");
$("newInvite").onclick = async () => {
  if (!(await confirmDialog({ title: "Make a new code?", body: "The current one will stop working.", ok: "New code" }))) return;
  await api("POST", "/api/invite/new").catch(fail()); refresh();
};
$("editName").onclick = () => { go("settings"); $("setName").focus(); };

function renderAdd() {
  setText($("seeAs"), S.me.name);
  if ($("invite").value !== S.me.invite) $("invite").value = S.me.invite;
  const parts = String(S.me.code || "").split("-").filter(Boolean);
  reconcile($("code"), parts.map((w, i) => ({ w, i })), (p) => p.i, () => el("span", "tile"), (n, p) => setText(n, p.w));
}
