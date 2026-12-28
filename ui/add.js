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
// Every change we make ourselves goes through here, so typing can be told apart.
function put(i, v) { if (boxes[i].value !== v) boxes[i].value = v; boxes[i]._had = v; }
for (let i = 0; i < 4; i++) {
  const wrap = el("div", "word"), b = el("input", "field");
  b.id = "w" + i; b.type = "text"; b.autocomplete = "off"; b.spellcheck = false;
  b.setAttribute("autocapitalize", "off"); b.setAttribute("autocorrect", "off");
  b.setAttribute("enterkeyhint", i < 3 ? "next" : "go");
  b.setAttribute("aria-label", "Word " + (i + 1) + " of 4");
  b.placeholder = "word " + (i + 1);
  const tick = icon("check", "tick"), wordEnd = el("span", "wordend");
  wordEnd.append(el("i"), el("b")); wordEnd.setAttribute("aria-hidden", "true"); b._end = wordEnd;
  wrap.append(b, wordEnd, tick); $("words").append(wrap);
  boxes.push(b); ticks.push(tick);

  b.oninput = (e) => {
    clearTimeout(moveOn); clearTimeout(b._wait);
    const grew = val(b).length - (b._had || "").length;
    b._had = val(b);
    if (!/[^a-z]/i.test(b.value)) typed(i, grew);
    // While dictation is still working on the text, rewriting the box makes it
    // repeat words. So wait until it's done, or has paused.
    else if (e.isComposing) b._wait = setTimeout(() => takeText(i, b.value, false), 1500);
    else takeText(i, b.value, false);
  };
  b.addEventListener("compositionend", () => {
    clearTimeout(b._wait);
    if (/[^a-z]/i.test(b.value)) takeText(i, b.value, false);
  });
  b.addEventListener("paste", (e) => {
    const t = e.clipboardData && e.clipboardData.getData("text");
    if (!t) return;
    e.preventDefault(); takeText(i, t, true);
  });
  b.onkeydown = (e) => {
    if (e.key === "Enter") {
      e.preventDefault(); complete(i);
      if (ready()) connect(); else if (val(b)) toNext(i);
    } else if (e.key === "Backspace" && !b.value && i) { e.preventDefault(); goBack(i); }
  };
  // Android keyboards often send no keydown, but do announce the deletion.
  b.addEventListener("beforeinput", (e) => { if (e.inputType === "deleteContentBackward" && !b.value && i) { e.preventDefault(); goBack(i); } });
  b.onfocus = () => { loadWords(); checkWords(); };
  b.onblur = () => setTimeout(() => { if (document.activeElement !== b) { complete(i); checkWords(); } }, 0);
}
function focusBox(i) { boxes[i].focus(); const n = boxes[i].value.length; boxes[i].setSelectionRange(n, n); }
function goBack(i) { clearTimeout(moveOn); pend = null; boxes[i - 1].focus(); boxes[i - 1].select(); }
// On to the next empty box, or to Connect when there is none.
function toNext(i) {
  let n = boxes.findIndex((b, j) => j > i && !val(b));
  if (n < 0) n = boxes.findIndex((b, j) => j !== i && !val(b));
  if (n >= 0) focusBox(n);
  else { boxes[i].blur(); $("addFriend").focus({ preventScroll: true }); $("addFriend").scrollIntoView({ block: "nearest" }); }
  return n;
}

// ---------- typing without spaces ----------
// A word that can't be anything else is finished for you and the next box is
// ready. Letters that can't belong to this word start the next one.
let moveOn = 0, lastKey = 0, slow = false; // slow: a pause may just be the next letter coming
let pend = null; // the last word we finished on a guess: its late letters may land in the next box
const starts = (p) => (p ? words.filter((w) => w.startsWith(p)) : []);

// Every way to read s as whole words with the start of one more at the end.
function readings(s, room) {
  const out = [];
  const read = (at, got) => {
    const rest = s.slice(at);
    if (starts(rest).length) out.push([...got, rest]);
    if (got.length + 1 < room) for (let n = 3; n < rest.length && n <= 8; n++) if (wordSet.has(rest.slice(0, n))) read(at + n, [...got, rest.slice(0, n)]);
  };
  read(0, []);
  return out;
}
// The first word, if every reading agrees on it and there's more after it.
function firstWord(s, room) {
  const r = readings(s, room);
  return r.length && r.every((x) => x.length > 1 && x[0] === r[0][0]) ? r[0][0] : "";
}

// Enough to know which word it is.
const known = (v) => wordSet.has(v) || (v.length > 2 && starts(v).length === 1);

function typed(i, grew) {
  clearTimeout(moveOn);
  const now = performance.now();
  slow = now - lastKey > 400; lastKey = now;
  $("addMsg").textContent = "";
  show($("addResult"), false);
  if (grew <= 0) pend = null; // correcting something: hands off
  if (grew > 0 && words.length && !(pend && pend.box === i && lateLetters(i))) {
    const v = val(boxes[i]), hits = starts(v);
    let room = 1;
    while (i + room < 4 && !val(boxes[i + room])) room++;
    const lastOne = boxes.every((b, j) => j === i || val(b));
    const pause = (ms, word) => {
      if (lastOne && (word !== v || hits.length > 1)) return; // nowhere to move on to: Connect is ready already
      moveOn = setTimeout(() => { if (document.activeElement === boxes[i] && val(boxes[i]) === v) finish(i, word, v); }, ms);
    };
    if (hits.length === 1 && hits[0] === v) {
      // Whole words at once come from swiping or dictation, which may not be done yet.
      if (grew < 3 && readings(v, room).length === 1) finish(i, v, v); else pause(900, v);
    } else if (hits.length === 1 && v.length > 2) pause(800, hits[0]);
    else if (wordSet.has(v)) pause(1500, v); // "car" could still become "cargo"
    else if (!hits.length) {
      const first = firstWord(v, room);
      if (first) { focusBox(i + 1); put(i, first); put(i + 1, v.slice(first.length)); typed(i + 1, 1); return; }
    }
  }
  checkWords();
}

function finish(i, word, raw) {
  const n = toNext(i);
  put(i, word);
  pend = n === i + 1 && starts(raw).some((w) => w !== raw) ? { at: i, box: n, raw, slow, tail: word.slice(raw.length), eaten: "" } : null;
  checkWords();
}

// Someone typing slowly may still be on the word we just finished. True: leave
// the box alone for now.
function lateLetters(i) {
  const p = pend, v = val(boxes[i]);
  if (p.tail && !p.slow) { // stopped on purpose: this is the next word, unless that makes no sense
    if (!v.startsWith(p.tail)) return false;
    // ...or it's the end of the last word after all, even one like serv-ice.
    if (v === p.tail) { if (starts(v).length !== 1) return false; pend = null; put(i, ""); return true; }
    const rest = v.slice(p.tail.length), own = readings(v, 4 - i);
    if (readings(rest, 4 - i).length && own.every((x) => x[0] === p.tail)) { pend = null; put(i, rest); }
    return false;
  }
  if (p.tail && !p.eaten) { // we added these letters ourselves; typed again, they go
    if (p.tail === v) { p.eaten = v; put(i, ""); return true; }
    if (p.tail.startsWith(v)) return true;
    pend = null;
    return false;
  }
  const own = readings(v, 4 - i).length > 0;
  const full = (p.eaten || p.raw) + v, joined = starts(full).length > 0;
  if (own && joined) return true; // can't tell yet
  pend = null;
  if (own) return false;
  if (p.eaten) { if (joined) put(i, full); return false; } // they did belong to this word
  if (joined) { put(i, ""); focusBox(p.at); put(p.at, full); typed(p.at, 1); return true; }
  const first = firstWord(full, 2);
  if (first) { put(p.at, first); put(i, full.slice(first.length)); }
  return false;
}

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
    put(i, "");
  } else if (parts.length > 1) {
    fill(parts.length === 4 ? 0 : i, parts);
    return;
  } else {
    if (pend && pend.box === i && pend.tail === parts[0]) parts.pop(); // the end of the word before
    put(i, parts[0] || "");
    if (parts.length && !starts(parts[0]).length) { typed(i, 1); return; } // maybe words run together
    if (parts.length && (separated || pasted)) {
      pend = null;
      complete(i);
      if (starts(val(boxes[i])).length) toNext(i);
    }
  }
  checkWords();
}

function fill(at, parts) {
  let last = at;
  for (let j = 0; j < parts.length && at + j < 4; j++) { last = at + j; put(last, parts[j]); complete(last); }
  // Move on to the next empty box, or to Connect.
  const empty = boxes.findIndex((b) => !b.value);
  checkWords();
  if (empty >= 0) focusBox(empty);
  else { boxes[last].blur(); $("addFriend").focus({ preventScroll: true }); }
}

// The first four letters are always enough to finish a word, sometimes fewer.
function complete(i) {
  const v = val(boxes[i]);
  const hits = wordSet.has(v) ? [v] : starts(v);
  put(i, hits.length === 1 ? hits[0] : v);
}

function setLong(code) {
  longCode = code;
  clearTimeout(moveOn); pend = null;
  boxes.forEach((b, i) => put(i, ""));
  show($("words"), !code); show($("longBox"), !!code);
  checkWords();
}
$("longClear").onclick = () => { setLong(""); focusBox(0); };

const ready = () => !!longCode || boxes.every((b) => val(b) && (!words.length || known(val(b))));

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
    const v = val(b), ok = known(v), focused = document.activeElement === b;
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
        fix.onclick = () => { put(bad, best); toNext(bad); checkWords(); };
        msg.append(fix);
      } else msg.append("Check it with your friend.");
    }
  }

  const i = boxes.indexOf(document.activeElement);
  const v = i < 0 ? "" : val(boxes[i]);
  const could = starts(v).concat(pend && pend.eaten && pend.box === i ? starts(pend.eaten + v) : []);
  const hits = could.length > 1 || could[0] !== v ? could.slice(0, 4) : [];
  for (const b of boxes) { // the rest of the word, faintly, once there's only one it can be
    const end = b === boxes[i] && v.length > 2 && could.length === 1 ? could[0].slice(v.length) : "";
    setText(b._end.firstChild, end && b.value); setText(b._end.lastChild, end);
  }
  reconcile($("suggest"), hits, (w) => w, (w) => {
    const c = el("button", "chip", w);
    c.type = "button";
    c.onpointerdown = (e) => e.preventDefault(); // keep the keyboard up
    c.onclick = () => { const at = c._at; clearTimeout(moveOn); pend = null; put(at, w); toNext(at); checkWords(); };
    return c;
  }, (c) => { c._at = i; });

  const all = ready();
  setClass($("addFriend"), "btn big" + (all ? "" : " ghost"));
}

async function connect() {
  const btn = $("addFriend"), msg = $("addMsg");
  if (addBusy) return;
  if (!longCode) boxes.forEach((b, i) => complete(i));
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
