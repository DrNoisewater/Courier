# Status notes

## v0.7.1: updates that say what they're waiting for
- **Why:** the owner's phone said "installs when your transfers finish" with nothing transferring, then asked for the needed tap in one notification that went unseen.
- The updater always waits for 30 quiet seconds; the page now blames transfers only when some are running (`busy` in the update state) and offers "Update now" during the wait.
- Phone: when an update is ready and waiting for a person or for Courier to leave the screen (`installing` without `asked`), the home screen shows it with an "Update now" button.
- **Not checked:** a real phone.

## v0.7.0: new look, history, receive progress, names and icons
- **Goal:** nothing smushed, phone first (the owner nearly always uses the phone, mostly to reach their own PC and server), and both sides can see what's moving.
- **Decisions**
  - History is in memory only (`history.go`), the owner's call: it's gone when Courier closes. "Seen" (unread counts) too. Don't add a history file.
  - Files of one folder arriving within 2 minutes are one entry. Past 5000 entries or 8 MB of text the oldest go, without bumping `reset`, so the page isn't made to refetch on every new entry.
  - File headers gained optional `batch`, `files`, `bytes` (`receiving.go`). Older versions ignore or leave them out; an old sender's files count as one batch of unknown size.
  - `Friend` gained `pinned` and `icon`. Renaming never moves files.
  - One page, two layouts: phone (one screen at a time, tab bar) and desktop (sidebar, connection, details column). Scripts load in order: `core.js`, `send.js`, `add.js`, `views.js`, `app.js`. Lists update in place (`reconcile`), so a refresh never takes focus or moves a button.
  - Code boxes wait while a phone keyboard or dictation is still composing. Rewriting the text mid-way makes keyboards repeat words.
  - Typing a code (`typed` in `add.js`): a word that can only be one thing is finished and the next box takes over; letters that can't belong start the next word, so no spaces are needed. After a guess, typing rhythm decides whether late letters end the last word (slow typist) or start the next one. Simulated with random codes at nine typing styles: all 100% except stopping mid-word without spaces, about 97%.
  - No alert/confirm/prompt: our own dialogs.
- **Checked:** Go tests for grouping, limits, clearing, nothing written to disk, unread, progress across a dropped and resumed file. In Chromium, two real copies plus a real v0.6.0: pairing, a folder with live progress, a message, files both ways between old and new.
- **Not checked:** a real phone, including `openFile` in `MainActivity.java` and real dictation; drag and drop; Windows.
- **Known limit:** if a send loses a file for good, or resumes after more than 3 minutes, the receiver's bar stops short and shows "waiting" for 3 minutes before going away.

## v0.6.0: Android app
- **Goal:** the same Courier on an Android phone, talking to PCs and other phones with nothing changed on the PC side.
- **Decisions**
  - The Go core runs inside the app as a library (`jni_android.go`, `phone_android.go`), and the app shows the normal control panel in a web view. One protocol, one UI. `startApp` in app.go is the shared startup.
  - Plain Java and `android/build.sh`, no Gradle or AndroidX: nothing third-party to keep up to date.
  - Files picked or shared are copied into the app first, then go through the outbox. Android only lends a file briefly, and this keeps sending with the app closed. It costs temporary space the size of the files.
  - Android 11+ won't let Go list the phone's addresses, so the app passes them in. It also reports network changes; `networkChanged` drops dead links and reconnects.
  - A sleeping phone loses its message boards. An alarm wakes it about every 10 minutes and `watchSleep` reconnects, so it can look offline for a while in between.
  - The app must always be signed with the same key, or phones refuse the update. The key is the repo secret `ANDROID_KEYSTORE_B64` (base64 PKCS12, alias `courier`, password `courier-android`). It also signs updates; without it the release stops.
- **Checked:** sending a shared file and reconnecting after a network change (Go tests); the phone layout in desktop Chromium with a pretend app around it.
- **Not checked:** a real phone, in any way. Most likely to need work: battery use, how reachable a sleeping phone is, opening the received folder.
- **Clips are gone**, recorder and player both (added in v0.5.0, removed here from PCs and phones). The user's rule: Courier is for sending files, of any kind, so nothing treats sound or video specially. Don't bring them back. The outbox stays because phones send through it, and clips still queued from v0.5.0 go out. Old recordings stay on disk in `My recordings`.
- **Automatic updates** (`update.go`, `update_pc.go`, `Updater.java`)
  - Releases carry `update.json` (versions, checksums) and a signature, made by `.github/sign-update.sh` with the Android key. The public half is in `update.go`. Losing or changing the key strands every installed copy; leaking it lets someone push code to all of them. So no third-party actions in the release job.
  - PCs rename themselves aside, put the new exe in place and start it. If its panel doesn't answer within 30 seconds, the old one comes back and that version is skipped (`bad-update`).
  - Phones: the system installs it. Android 12+ can do it silently once Courier may install apps; Android 11 always asks.
  - **Every merge to main reaches everyone within about 6 hours.**
  - **Checked:** a real self-update and an undone broken one (`TestUpdatesItself`, also on Windows in CI). **Not checked:** installing on a phone.
- **Left out for now:** shared folders, starting when the phone restarts, iPhone.

## v0.5.0: connect with just a code, record clips
- **Goal:** two friends, one app, one code. No account, no server to run, nothing sent through a website.
- **Decisions**
  - Finding each other: public MQTT brokers + STUN, because it needs no account and no server. Payloads are sealed, so brokers are untrusted (that's why their certificates aren't checked).
  - QUIC (quic-go) for the punched path. The normal friend-to-friend TLS runs inside each stream, so all trust rules are the same on every route.
  - Invite codes are four words (44 random bits, stretched with PBKDF2) that open a sealed line to fetch the full invite. Three words would need a PAKE to be safe against someone recording the brokers.
  - Accepted links only count once used: callers try many addresses and drop the losers silently, which otherwise left dead links that stalled sending.
  - The relay is now optional, under Settings → Advanced.
  - Clips go to disk first (`outbox.json` + `My recordings`), then get delivered. Dragged files still upload from the open page.
- **Checked:** two PCs behind separate simulated home routers paired and moved a 60 MB file; recorder tried in Chromium with a fake mic and camera.
- **Not checked:** the real public brokers and STUN servers (blocked in the build environment), real home routers, Windows, a real guitar input.
- **Known limit:** one strict (symmetric) router + one normal router can't connect without a relay. UPnP is the next thing to try.
- **Simulating networks:** `COURIER_FAKE_INTERNET=<ip>[,<ip>] go test -run ServeFakeInternet` runs a stand-in broker (8883) and STUN server (3478); point `boards` / `stunServers` in config.json at it.
