"use strict";
// Record a clip and send it. Sound is captured raw: browsers normally apply
// echo cancelling, noise removal and auto volume made for voice calls, which
// wreck an instrument, so all of that is turned off.

const MAX_AUDIO_MIN = 20, MAX_VIDEO_MIN = 30;
const BLOCKS_PER_SEC = 20;
const R = { friend: null, mode: "audio", phase: "idle", gen: 0 };
const mmss = (s) => `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, "0")}`;
const remember = (k, v) => { try { v === undefined ? localStorage.removeItem(k) : localStorage.setItem(k, v); } catch {} };
const recall = (k) => { try { return localStorage.getItem(k); } catch { return null; } };

function openRecorder(friend) {
  R.friend = friend;
  R.mode = recall("recMode") === "video" ? "video" : "audio";
  $("recTo").textContent = friend.name;
  $("recSend").textContent = `Send to ${friend.name}`;
  $("rec").showModal();
  if (ANDROID) window.CourierAndroid.keepScreenOn(true);
  setup();
}

function recPhase(p) {
  R.phase = p;
  $("recLive").classList.toggle("hidden", p === "review");
  $("recReview").classList.toggle("hidden", p !== "review");
  $("recGo").textContent = p === "recording" ? "■ Stop" : p === "count" ? "Cancel" : "● Record";
  $("recGo").classList.toggle("stop", p === "recording");
  $("recGo").disabled = p === "off";
  for (const id of ["recAudio", "recVideo", "recMic", "recCam", "recCount"]) $(id).disabled = p === "recording" || p === "count";
}

function release() {
  R.gen++;
  clearInterval(R.timer);
  if (R.media && R.media.state !== "inactive") { R.media.onstop = null; R.media.stop(); }
  if (R.stream) R.stream.getTracks().forEach((t) => t.stop());
  if (R.ctx) R.ctx.close();
  R.stream = R.ctx = R.media = null;
  $("recPreview").srcObject = null;
}

function dropTake() {
  for (const p of [$("recPlay"), $("recPlayVideo")]) { p.pause(); p.removeAttribute("src"); p.load(); }
  if (R.url) URL.revokeObjectURL(R.url);
  R.url = R.take = null;
}

// setup opens the mic (and camera) and shows a live level, so problems show up before a take.
async function setup() {
  release();
  dropTake();
  const gen = R.gen, video = R.mode === "video";
  recPhase("off");
  $("recAudio").classList.toggle("on", !video);
  $("recVideo").classList.toggle("on", video);
  $("recPreview").classList.toggle("hidden", !video);
  $("recCamRow").classList.toggle("hidden", !video);
  $("recTime").textContent = "0:00";
  recMsg("Your " + (ANDROID ? "phone" : "browser") + " may ask for permission to use the microphone" + (video ? " and camera." : "."));
  const mic = recall("recMic"), cam = recall("recCam");
  const want = (micId, camId) => ({
    audio: { echoCancellation: false, noiseSuppression: false, autoGainControl: false, channelCount: { ideal: 2 }, ...(micId && { deviceId: { exact: micId } }) },
    video: video && { width: { ideal: 1920 }, height: { ideal: 1080 }, frameRate: { ideal: 30 }, ...(camId && { deviceId: { exact: camId } }) },
  });
  let stream;
  try {
    if (!navigator.mediaDevices) throw new Error(ANDROID ? "this phone's web view can't record. Update Android System WebView and try again" : "this browser can't record. Open Courier in Chrome, Edge or Firefox");
    stream = await navigator.mediaDevices.getUserMedia(want(mic, cam)).catch((e) => {
      if (e.name !== "OverconstrainedError" && e.name !== "NotFoundError") throw e;
      return navigator.mediaDevices.getUserMedia(want()); // remembered device is unplugged
    });
  } catch (e) {
    if (gen !== R.gen) return;
    const why = { NotAllowedError: ANDROID ? "Courier isn't allowed to use it. Allow it in your phone's settings for Courier, then try again."
      : "Courier isn't allowed to use it. Click the icon next to the address bar, allow it, then try again.",
      NotFoundError: video ? "no microphone or camera was found. Plug one in and try again." : "no microphone was found. Plug one in and try again.",
      NotReadableError: ANDROID ? "another app is using it. Close that app and try again." : "another program is using it. Close that program and try again." }[e.name] || e.message;
    recMsg("Can't record: " + why, true);
    return;
  }
  if (gen !== R.gen) { stream.getTracks().forEach((t) => t.stop()); return; } // closed or switched meanwhile
  R.stream = stream;
  if (video) $("recPreview").srcObject = stream;
  await listDevices();
  try {
    R.ctx = new AudioContext();
    await R.ctx.audioWorklet.addModule("/recorder-worklet.js");
    if (gen !== R.gen) return;
    const tap = new AudioWorkletNode(R.ctx, "courier-tap");
    tap.port.onmessage = (e) => { if (gen === R.gen) onSound(e.data); };
    const mute = R.ctx.createGain();
    mute.gain.value = 0; // keeps the graph running without playing you back at yourself
    R.ctx.createMediaStreamSource(stream).connect(tap).connect(mute).connect(R.ctx.destination);
    R.ctx.resume();
  } catch (e) {
    if (gen === R.gen) recMsg("Can't record: " + e.message, true);
    return;
  }
  recMsg("Play something. The bar should move and stay out of the red.");
  recPhase("ready");
}

async function listDevices() {
  const all = await navigator.mediaDevices.enumerateDevices();
  for (const [kind, id, track] of [["audioinput", "recMic", R.stream.getAudioTracks()[0]], ["videoinput", "recCam", R.stream.getVideoTracks()[0]]]) {
    const using = track && track.getSettings().deviceId;
    $(id).replaceChildren(...all.filter((d) => d.kind === kind).map((d, i) => {
      const o = el("option", "", d.label || `Input ${i + 1}`);
      o.value = d.deviceId; o.selected = d.deviceId === using;
      return o;
    }));
  }
}

function recMsg(text, bad) { $("recMsg").textContent = text; $("recMsg").className = "hint" + (bad ? " bad-text" : ""); }

// 24-bit samples, the usual studio format; packed as they come in to save memory.
function pack24(f32) {
  const out = new Uint8Array(f32.length * 3);
  for (let i = 0, o = 0; i < f32.length; i++) {
    const v = Math.round(Math.max(-1, Math.min(1, f32[i])) * 8388607);
    out[o++] = v; out[o++] = v >> 8; out[o++] = v >> 16;
  }
  return out;
}

function onSound(chans) {
  const peaks = chans.map((c) => { let p = 0; for (const v of c) { const a = Math.abs(v); if (a > p) p = a; } return p; });
  const peak = Math.max(...peaks);
  const db = peak > 0 ? 20 * Math.log10(peak) : -99;
  $("recLevel").style.width = Math.max(0, Math.min(100, (db + 60) / 0.6)) + "%";
  $("recLevel").classList.toggle("hot", peak > 0.9);
  if (R.phase !== "recording") return;
  const t = R.take;
  t.max = Math.max(t.max, peak);
  if (t.video) return;
  t.frames = chans[0].length;
  t.peaks.push(peak);
  for (const c of [0, 1]) {
    t.chanMax[c] = Math.max(t.chanMax[c], peaks[c] || 0);
    t.data[c].push(chans[c] ? pack24(chans[c]) : null);
  }
}

async function go() {
  if (R.phase === "recording") return stopTake();
  if (R.phase === "count") { clearInterval(R.timer); $("recTime").textContent = "0:00"; return recPhase("ready"); }
  if (R.phase !== "ready") return;
  if (!$("recCount").checked) return startTake();
  let n = 3;
  recPhase("count");
  $("recTime").textContent = n;
  R.timer = setInterval(() => {
    if (--n > 0) $("recTime").textContent = n;
    else { clearInterval(R.timer); startTake(); }
  }, 1000);
}

function startTake() {
  const video = R.mode === "video";
  R.take = { video, max: 0, peaks: [], chanMax: [0, 0], data: [[], []], rate: R.ctx.sampleRate, parts: [], at: new Date() };
  if (video) {
    // MP4 first: it plays on phones and everywhere else.
    const type = ["video/mp4;codecs=avc1.640028,mp4a.40.2", "video/mp4;codecs=avc1.42E01F,mp4a.40.2", "video/mp4", "video/webm;codecs=vp9,opus", "video/webm"].find((t) => MediaRecorder.isTypeSupported(t));
    const take = R.take;
    R.media = new MediaRecorder(R.stream, { mimeType: type, videoBitsPerSecond: 8e6, audioBitsPerSecond: 256e3 });
    take.type = R.media.mimeType.split(";")[0];
    R.media.ondataavailable = (e) => { if (e.data.size) take.parts.push(e.data); };
    R.media.onstop = review;
    R.media.onerror = (e) => recMsg("Recording stopped: " + (e.error ? e.error.message : "unknown problem"), true);
    R.media.start(1000);
  }
  recPhase("recording");
  recMsg("Recording…");
  const t0 = performance.now(), limit = (video ? MAX_VIDEO_MIN : MAX_AUDIO_MIN) * 60;
  R.timer = setInterval(() => {
    const s = (performance.now() - t0) / 1000;
    $("recTime").textContent = mmss(s);
    if (s >= limit) stopTake();
  }, 200);
}

function stopTake() {
  clearInterval(R.timer);
  if (R.media) { recPhase("off"); R.media.stop(); } // review() runs once the last piece is in
  else review();
}

function review() {
  const t = R.take;
  R.media = null;
  if (!t || (t.video ? !t.parts.length : !t.peaks.length)) { recMsg("Nothing was recorded. Try again.", true); return recPhase("ready"); }
  release(); // mic and camera off while you listen back
  recPhase("review");
  const d = t.at, two = (n) => String(n).padStart(2, "0");
  $("recName").value = `Clip ${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())} ${two(d.getHours())}.${two(d.getMinutes())}`;
  $("recTrim").classList.toggle("hidden", t.video);
  $("recPlay").classList.toggle("hidden", t.video);
  $("recPlayVideo").classList.toggle("hidden", !t.video);
  $("recNote").textContent = t.max >= 0.999 ? "⚠ This was too loud in places and may sound distorted. Turn the input down a little and try again."
    : t.max < 0.01 ? "⚠ This is almost silent. Check that the right input is picked." : "";
  if (t.video) {
    t.blob = new Blob(t.parts, { type: t.type });
    R.url = URL.createObjectURL(t.blob);
    $("recPlayVideo").src = R.url;
    return;
  }
  // Suggest a trim: drop the fumbling before the first note and after the last one rings out.
  const n = t.peaks.length, floor = Math.max(0.003, t.max * 0.04);
  const first = t.peaks.findIndex((p) => p > floor), last = t.peaks.findLastIndex((p) => p > floor);
  t.start = first < 0 ? 0 : Math.max(0, first - BLOCKS_PER_SEC * 0.3);
  t.end = last < 0 ? n : Math.min(n, last + 1 + BLOCKS_PER_SEC);
  for (const id of ["recStart", "recEnd"]) $(id).max = n;
  $("recStart").value = t.start; $("recEnd").value = t.end;
  $("recBoost").checked = t.max >= 0.01 && t.max < 0.35;
  makePlayable();
}

function makePlayable() {
  if (R.url) URL.revokeObjectURL(R.url);
  R.take.blob = encodeWav(R.take);
  R.url = URL.createObjectURL(R.take.blob);
  $("recPlay").src = R.url;
  drawWave();
}

function encodeWav(t) {
  // Plugged into one input of an audio interface, a guitar lands on the left
  // side only. If one side is silent, save a mono file so it plays in the middle.
  const top = Math.max(...t.chanMax);
  let use = [0, 1].filter((c) => t.chanMax[c] > top * 0.002);
  if (!use.length) use = [0];
  const gain = $("recBoost").checked && t.max > 0 ? 0.89 / t.max : 1;
  const parts = [], silent = new Uint8Array(t.frames * 3);
  let bytes = 0;
  for (let b = Math.round(t.start); b < Math.round(t.end); b++) {
    const src = use.map((c) => t.data[c][b] || silent);
    const out = new Uint8Array(src[0].length * src.length);
    for (let i = 0, o = 0; i < src[0].length; i += 3) for (const s of src) {
      let v = s[i] | (s[i + 1] << 8) | ((s[i + 2] << 24) >> 8);
      if (gain !== 1) v = Math.max(-8388608, Math.min(8388607, Math.round(v * gain)));
      out[o++] = v; out[o++] = v >> 8; out[o++] = v >> 16;
    }
    parts.push(out); bytes += out.length;
  }
  const h = new DataView(new ArrayBuffer(44)), str = (at, s) => [...s].forEach((c, i) => h.setUint8(at + i, c.charCodeAt(0)));
  const ch = use.length;
  str(0, "RIFF"); h.setUint32(4, 36 + bytes, true); str(8, "WAVEfmt "); h.setUint32(16, 16, true);
  h.setUint16(20, 1, true); h.setUint16(22, ch, true); h.setUint32(24, t.rate, true); h.setUint32(28, t.rate * ch * 3, true);
  h.setUint16(32, ch * 3, true); h.setUint16(34, 24, true); str(36, "data"); h.setUint32(40, bytes, true);
  return new Blob([h.buffer, ...parts], { type: "audio/wav" });
}

function drawWave() {
  const t = R.take, cv = $("recWave"), g = cv.getContext("2d"), n = t.peaks.length;
  const css = getComputedStyle(document.documentElement), scale = 0.95 / Math.max(t.max, 0.01);
  g.clearRect(0, 0, cv.width, cv.height);
  for (let x = 0; x < cv.width; x += 3) {
    const a = Math.floor((x / cv.width) * n), b = Math.max(a + 1, Math.floor(((x + 3) / cv.width) * n));
    const h = Math.max(2, Math.max(...t.peaks.slice(a, b)) * scale * cv.height);
    g.fillStyle = css.getPropertyValue(a >= t.start && a < t.end ? "--accent" : "--line");
    g.fillRect(x, (cv.height - h) / 2, 2, h);
  }
  $("recLen").textContent = `${mmss((t.end - t.start) / BLOCKS_PER_SEC)} · ${fmtSize(t.blob.size)}`;
}

function closeRecorder(force) {
  if (!force && (R.phase === "recording" || R.phase === "review") && !confirm("Throw this recording away?")) return;
  release();
  dropTake();
  recPhase("idle");
  $("rec").close();
}

async function sendTake() {
  const t = R.take, ext = t.video ? (t.type === "video/mp4" ? ".mp4" : ".webm") : ".wav";
  const name = ($("recName").value.trim() || "Clip") + ext;
  $("recSend").disabled = true;
  try {
    // Goes to disk on this device first, then Courier delivers it when the friend is reachable.
    const r = await fetch(`/api/clip?key=${encodeURIComponent(R.friend.key)}&name=${encodeURIComponent(name)}`, { method: "POST", headers: { "X-Courier": "1" }, body: t.blob });
    if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || r.statusText);
    closeRecorder(true);
    refresh();
    loadClips();
  } catch (e) { $("recNote").textContent = "⚠ Couldn't send: " + e.message + ". Your recording is still here."; }
  $("recSend").disabled = false;
}

for (const [id, mode] of [["recAudio", "audio"], ["recVideo", "video"]]) $(id).onclick = () => { R.mode = mode; remember("recMode", mode); setup(); };
for (const id of ["recMic", "recCam"]) $(id).onchange = () => { remember(id, $(id).value); setup(); };
$("recGo").onclick = go;
$("recAgain").onclick = setup;
$("recSend").onclick = sendTake;
$("recClose").onclick = () => closeRecorder();
$("rec").oncancel = (e) => { e.preventDefault(); closeRecorder(); }; // Esc
$("recBoost").onchange = makePlayable;
$("recStart").oninput = $("recEnd").oninput = (e) => {
  const t = R.take, min = BLOCKS_PER_SEC / 2; // keep at least half a second
  if (e.target.id === "recStart") t.start = Math.max(0, Math.min(+e.target.value, t.end - min));
  else t.end = Math.min(t.peaks.length, Math.max(+e.target.value, t.start + min));
  $("recStart").value = t.start; $("recEnd").value = t.end;
  drawWave();
};
$("recStart").onchange = $("recEnd").onchange = makePlayable;
if (ANDROID) $("rec").addEventListener("close", () => window.CourierAndroid.keepScreenOn(false));
