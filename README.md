# Courier

Private, encrypted file sharing between friends. No account, no website, no cloud storage: files go straight from one PC to the other.

## Getting started

1. You and your friend both open `Courier.exe`.
2. Open **Add a friend**. **Your code** is **four words**, like `guitar-tiger-river-moon`. Say them out loud, or click **Copy message** for a ready-to-text message with the download link and the code.
3. They type the words under **Enter a friend's code** (just the letters: Courier finishes each word and moves on by itself) and click **Connect**. You both show up on each other's lists.

That's it. Drag any file or folder onto their name. Keep Courier open until they've connected. Each code works **once**; after it's used, a fresh one appears for the next person. (There's also a long code that works on a local network without the internet.)

Received files go to `Courier Received\<friend's name>\`. Both of you need Courier open to transfer.

A friend can also be one of your own devices. You can rename them, pin them to the top, and give them an icon (person, PC, phone or server). A new name only affects the folder for new files; nothing already saved is moved.

## On your phone (Android)

Android 11 or newer. Download `Courier-android.apk` from the [latest release](https://github.com/DrNoisewater/Courier/releases/latest) and allow your phone to install it.

- **The phone is its own device**, with its own four-word code. Connect it to friends the same way, or to your own PC.
- **Send** any file with **Send files** on a friend's page, or from any app's **Share** menu. It keeps sending with the app closed.
- **Received files** are in `Download/Courier Received`.
- **The permanent "Courier is running" notification** is what lets friends reach you.
- **Not on the phone:** shared folders, and starting by itself when the phone restarts.

## Updates

Courier checks GitHub for a new version when it starts and every few hours, installs it once nothing is transferring, and restarts by itself. You can turn that off in **Settings**.
On a PC, a version that won't start is undone. On a phone, the first update asks you to allow Courier to install updates, and Android 11 asks every time.
Every update is signed, and Courier refuses anything that isn't signed with the project's key. Version 0.5.0 and older have to be updated by hand once.

## Shared folders (two-way sync)

Every friend page has a **Shared folder** tab. Each of you picks a folder **or a whole drive** on your own PC, using Windows' folder picker, and Courier keeps the two mirrored:

- Files you add, change or delete appear on your friend's PC, and theirs on yours. Changes go out within about 5 seconds while you're both online. Anything that happened while one of you was offline syncs when you're both back.
- **Deleted files are never erased.** They go to `.courier-trash\<date>\` inside the shared folder.
- **Both edited the same file?** Both versions are kept. The newer edit keeps the name, and the other becomes `name (conflict Alex 2026-12-03 1215).ext` on both PCs.
- **Edited vs. deleted:** the edit wins and the file comes back.
- **Safety stops:** if the folder disappears (unplugged drive, renamed folder) or is suddenly empty, sync pauses instead of deleting your friend's files. If your friend deleted more than half the files, you'll be asked before it happens on your side.
- Skipped by default: `.git`, `node_modules`, `__pycache__`, `.venv`, `.vs`, `.idea`, temp files, and Windows system folders such as `$RECYCLE.BIN`.
- Links (symlinks) are never followed, and nothing is ever written outside the folder you picked.

When your friend shares a folder with you, their page shows **"Choose where to put it…"**.

> Tip for code: share the project folder but use git for history. Two people editing the same file at the same moment produces conflict copies, which keep both versions but are annoying to merge by hand.

## Windows integration

- **Tray icon.** Courier runs quietly in the system tray with no console window. Left-click opens it; right-click gives **Open Courier**, **Open received folder**, **Start with Windows**, and **Quit**.
- **Start with Windows** (tray menu or Settings) starts Courier in the background at login, so your friend can always reach you.
- **Windows notifications** for received files (one per batch), messages, new friends, and shared-folder updates.
- Double-clicking `Courier.exe` while it's already running just opens it.
- Logs are kept in `%AppData%\Courier\courier.log`.

## Features

- **Drag and drop files or whole folders.** Up to 3 files upload at once, over connections that get reused, so a folder of 500 small files takes seconds, not minutes. Coding junk like `.git` and `node_modules` is skipped by default.
- **Resumable transfers.** If the connection drops, Wi-Fi blips, or your friend closes Courier, it retries automatically and continues from the last verified 4 MB chunk. Sending the same file again later also resumes. Unfinished partial files are cleaned up after 7 days.
- **Automatic retry.** Courier keeps retrying for about 35 minutes while your friend is offline, so you can queue files and walk away.
- **Free-space check.** Your friend's PC refuses a file it doesn't have room for before any data is sent, instead of filling the disk partway through.
- **Stays awake.** Windows won't go to sleep while a transfer is running.
- **Speed and time left** on every transfer, plus a **Cancel** button.
- **Progress on both ends.** The receiver sees files arriving too: how many, how much, how fast.
- **History** of what you sent, received and said, with a folder shown as one line. It's cleared when Courier closes, on purpose: nothing about it is written to disk. Your files stay.
- **Messages and snippets.** Send links, commands, or code to each other, with a one-click Copy. They're shown as plain text, never run or rendered.
- **Notifications** when files, messages, or new friends arrive: from the tray on Windows, and from the browser tab elsewhere.

## How it's secured

| What | How |
|---|---|
| Identity | Each install creates an Ed25519 keypair (`%AppData%\Courier\identity.key`). That key is your identity. |
| End-to-end encryption | Friend-to-friend sessions use **TLS 1.3 with both keys pinned**, whichever way they're connected. If you use a relay, it only passes along encrypted bytes and can't read or change files. |
| Finding each other | Courier uses free public services to swap addresses, described below. They never see files, messages, names or keys. |
| Pairing | The four words unlock a sealed copy of your invite, which holds your public key and a **single-use secret**. Your app adds whoever presents that secret, once, and then replaces it. Treat a code you haven't used yet like a password. |
| Strangers | A device that isn't on your friends list can only attempt pairing. Any file request from it is refused before anything touches your disk. |
| Impostors | If anything answers in your friend's place, its key won't match and Courier refuses to send. The relay's key is pinned too. |
| Relay abuse | The relay needs a secret token, which is included in your invite codes. Without it, the relay drops the connection. |
| Integrity | Every 4 MB chunk is checked with SHA-256 before it's written. A partial file only ever holds verified data, so resuming can't corrupt it. A file that changed since the last attempt starts over instead of mixing versions. |
| Your disk | Incoming files can only land in `Courier Received\<friend>\`. Existing files are never overwritten, and nothing is opened or run automatically. |
| Updates | Each new version is **signed**. Courier refuses anything that isn't signed with the project's key. |
| Control panel | Listens on `127.0.0.1` only and needs a secret cookie. Host-header and custom-header checks stop websites from controlling it. |

**Optional check:** **Their safety code** in a friend's details should match **Your safety code** in their Settings.

## How two PCs find each other

Home routers block uninvited connections, so two PCs need a little help to meet. Courier tries, in order:

1. **Same network or Tailscale**: a direct connection.
2. **Over the internet.** Each Courier asks a public STUN server (Google, Cloudflare, Nextcloud) for its own public address, then swaps addresses with the friend through public MQTT "message boards" (EMQX, HiveMQ, Mosquitto). Both then connect to each other at the same moment, which routers allow. From there everything flows directly between the two PCs.
3. **Your own relay**, if you set one up.

The public services need no account. They see your IP address and a random-looking mailbox name. The addresses themselves are sealed with a key only you and your friend have. They're free services with no guarantees, so Courier uses three of each and needs only one that you both can reach. To stay off them entirely, set `"lanOnly": true` in `%AppData%\Courier\config.json`; that turns off automatic updates too. You can also list your own with `boards` and `stunServers`.

**When it doesn't work:** some networks (phone hotspots, some offices and a few internet providers) use strict routers. If one of you is behind one, the direct connection may fail and Courier says so. The fix is a relay.

## Optional: run a relay

Only needed if a strict router gets in the way. It runs on an always-on machine at one friend's home.

1. Edit the two addresses in `docker-compose.yml` and deploy it (Portainer stack, or `docker compose up -d --build`). `COURIER_RELAY_PUBLIC` is the address the internet uses to reach your home, ideally a DDNS name. `COURIER_RELAY_LAN` is the server's LAN IP.
2. Forward TCP **47800** on your router to that server. The relay rejects anything without your relay token.
3. Copy the `courier-relay1-…` line from the container's log into the relay box under **Settings → Advanced**. Friends who use your invite codes from then on get it automatically.

## Speed

A direct connection runs at the sender's **upload** speed: a 20 GB file takes about 30 minutes at 100 Mbps and about 2 hours at 20 Mbps. Through a relay, the relay's upload speed counts too.

## Building

Requires Go 1.26 or newer. The one dependency is [quic-go](https://github.com/quic-go/quic-go), for connections over the internet.

```sh
go test ./...
GOOS=windows GOARCH=amd64 go build -ldflags "-H windowsgui" -o Courier.exe .
android/build.sh   # Android app (needs the Android SDK and NDK)
```

Every merge to `main` builds Windows, macOS and Linux binaries and publishes a GitHub release. The version comes from `VERSION` (first time) and then bumps the patch number automatically; edit `VERSION` to jump to a new minor or major. Pushing a tag like `v1.0.0` also releases. Dependabot keeps GitHub Actions up to date and its minor/patch PRs merge themselves once checks pass. `Courier relay` runs the relay without Docker.

## Layout

```
main.go       startup on a PC
app.go        startup shared by PC and phone
identity.go   keys, certificates, invite codes
node.go       friend-to-friend protocol: pairing, send, receive, routing
code.go       four-word invite codes
signal.go     finding friends: sealed notes on public message boards
p2p.go        direct connections through home routers (STUN, hole punching, QUIC)
outbox.go     files waiting to be sent
relay.go      relay server and client (optional)
transfer.go   resumable chunked transfers, connection pool, messages
sync.go       shared folder sync engine
history.go    history, kept in memory until Courier closes
receiving.go  progress of incoming files
update.go     automatic updates: check, verify, download
update_pc.go  swapping in the new version, undoing a bad one
tray_windows.go  tray icon, notifications, folder picker, start with Windows
paths.go      safe file name handling
config.go     settings file
web.go        local control panel API
ui/           control panel (embedded in the exe)
android/      the Android app around the same core and control panel
Dockerfile, docker-compose.yml   relay for your homelab
```

## Ideas for next versions

- Open a port on the router automatically (UPnP), so one strict router stops being a problem
- Shared folders on phones
- Edit the ignore list from the UI. It's already stored per share in `config.json`.
- A "restore from trash" button
- Optional "ask before accepting" for big files
- Share a folder with more than one friend
