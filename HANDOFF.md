# Status notes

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
