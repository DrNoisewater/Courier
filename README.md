# Courier

Private, encrypted file sharing between friends. There's no cloud and no account. Files travel from one PC to the other, through a small relay you run on your own server.

**For the person you're sending to:** they open `Courier.exe`, paste the invite code you sent them, and you're connected. They don't install anything else, change router settings, or create an account.

## One-time setup (only you, the host)

### 1. Start the relay on your homelab

Deploy `docker-compose.yml` as a Portainer stack, or run `docker compose up -d --build`. First, edit the two addresses in it:

- `COURIER_RELAY_PUBLIC`: the address the internet uses to reach your home. Use a DDNS name if you can (Netgear: *Advanced → Advanced Setup → Dynamic DNS* gives you `yourname.mynetgear.com`), because home IPs change.
- `COURIER_RELAY_LAN`: your server's LAN IP, used while you're at home.

### 2. Forward one port on your router

TCP **47800** → your server's LAN IP. This is the only port you open. The relay rejects anything that doesn't have your relay token.

### 3. Give your own Courier the relay code

Open the container's logs. They show a line starting with `courier-relay1-…`. In Courier, go to **Relay → Change relay**, paste it, and click **Use this relay**. You should see "✓ Connected to relay".

## Every time you add someone

1. Send them `Courier.exe`, and copy your **invite code** to them (Discord, text, anything).
2. They open Courier, paste the code under **Got an invite code?**, and click **Connect**.
3. You both appear on each other's lists. Drag files or folders onto their name to send.

Each invite code works **once**. After it's used, a fresh code appears for the next person.

Received files go to `Courier Received\<friend's name>\`. Both of you need Courier open to transfer.

## Shared folders (two-way sync)

Every friend card has a **📁 Shared folder** section. Each of you picks a folder **or a whole drive** on your own PC, using Windows' folder picker, and Courier keeps the two mirrored:

- Files you add, change or delete appear on your friend's PC, and theirs on yours. Changes go out within about 5 seconds while you're both online. Anything that happened while one of you was offline syncs when you're both back.
- **Deleted files are never erased.** They go to `.courier-trash\<date>\` inside the shared folder.
- **Both edited the same file?** Both versions are kept. The newer edit keeps the name, and the other becomes `name (conflict Alex 2026-12-03 1215).ext` on both PCs.
- **Edited vs. deleted:** the edit wins and the file comes back.
- **Safety stops:** if the folder disappears (unplugged drive, renamed folder) or is suddenly empty, sync pauses instead of deleting your friend's files. If your friend deleted more than half the files, you'll be asked before it happens on your side.
- Skipped by default: `.git`, `node_modules`, `__pycache__`, `.venv`, `.vs`, `.idea`, temp files, and Windows system folders such as `$RECYCLE.BIN`.
- Links (symlinks) are never followed, and nothing is ever written outside the folder you picked.

When your friend shares a folder with you, their card lights up with **"Choose where to put it…"**.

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
- **Messages and snippets.** Send links, commands, or code to each other, with a one-click Copy. They're shown as plain text, never run or rendered.
- **Notifications** when files, messages, or new friends arrive: from the tray on Windows, and from the browser tab elsewhere.

## How it's secured

| What | How |
|---|---|
| Identity | Each install creates an Ed25519 keypair (`%AppData%\Courier\identity.key`). That key is your identity. |
| End-to-end encryption | Friend-to-friend sessions use **TLS 1.3 with both keys pinned**. Through the relay, that session runs *inside* the relay connection, so the relay only passes along encrypted bytes. It can't read or change files, even though you own it. |
| Pairing | The invite code holds your public key and a **single-use secret**. Your app adds whoever presents that secret, once, and then replaces it. Treat a code you haven't used yet like a password. |
| Strangers | A device that isn't on your friends list can only attempt pairing. Any file request from it is refused before anything touches your disk. |
| Impostors | If anything answers in your friend's place, its key won't match and Courier refuses to send. The relay's key is pinned too. |
| Relay abuse | The relay needs a secret token, which is included in your invite codes. Without it, the relay drops the connection. |
| Integrity | Every 4 MB chunk is checked with SHA-256 before it's written. A partial file only ever holds verified data, so resuming can't corrupt it. A file that changed since the last attempt starts over instead of mixing versions. |
| Your disk | Incoming files can only land in `Courier Received\<friend>\`. Existing files are never overwritten, and nothing is opened or run automatically. |
| Control panel | Listens on `127.0.0.1` only and needs a secret cookie. Host-header and custom-header checks stop websites from controlling it. |

**Optional check:** the code next to a friend's name should match the code at the top of their Courier window.

## Speed

Courier tries a **direct** connection first (same Wi-Fi or Tailscale) and falls back to the relay. Through the relay, speed is limited by your home **upload** speed, because data goes in and out of your connection. A 20 GB file takes about 30 minutes at 100 Mbps upload and about 2 hours at 20 Mbps.

## Building

Requires Go 1.24 or newer. There are no third-party dependencies.

```sh
go test ./...
GOOS=windows GOARCH=amd64 go build -ldflags "-H windowsgui" -o Courier.exe .
```

Every merge to `main` builds Windows, macOS and Linux binaries and publishes a GitHub release. The version comes from `VERSION` (first time) and then bumps the patch number automatically; edit `VERSION` to jump to a new minor or major. Pushing a tag like `v1.0.0` also releases. Dependabot keeps GitHub Actions up to date and its minor/patch PRs merge themselves once checks pass. `Courier relay` runs the relay without Docker.

## Layout

```
main.go       startup
identity.go   keys, certificates, invite codes
node.go       friend-to-friend protocol: pairing, send, receive, routing
relay.go      relay server and client
transfer.go   resumable chunked transfers, connection pool, messages
sync.go       shared folder sync engine
tray_windows.go  tray icon, notifications, folder picker, start with Windows
paths.go      safe file name handling
config.go     settings file
web.go        local control panel API
ui/           control panel (embedded in the exe)
Dockerfile, docker-compose.yml   relay for your homelab
```

## Ideas for next versions

- Edit the ignore list from the UI. It's already stored per share in `config.json`.
- A "restore from trash" button
- Optional "ask before accepting" for big files
- Message history that survives restarts
- Share a folder with more than one friend
