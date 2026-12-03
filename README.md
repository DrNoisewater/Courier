# Courier

Private, encrypted file sharing between friends. You both run Courier, add each other once, and drag files or whole project folders onto each other's name. There's no cloud, no account, and no server in the middle.

## Quick start (Windows)

1. **Both of you install [Tailscale](https://tailscale.com)**, and then do one of these:
   - Your friend joins your tailnet, **or**
   - You use *Share node* in the Tailscale admin panel to share your PC with your friend, and they share theirs with you.

   Tailscale lets your two PCs reach each other without opening router ports.
2. Run `Courier.exe`. A console window and a browser tab open. If Windows Firewall asks, click **Allow** (Private networks is enough).
3. In **Settings**, set your name. The address should be your Tailscale IP, for example `100.x.y.z:47700`, which Courier usually finds on its own.
4. Copy **your invite code** and send it to your friend. Paste **their** code into **Add a friend**. You both have to add each other.
5. **Check fingerprints.** The code next to your friend's name should match the code at the top of *their* Courier window. Check them over a call or text. This confirms nobody swapped an invite code.
6. Drag files or folders onto your friend's card. They show up in `Courier Received\<your name>\` on their side.

Keep the Courier window open while you share files. If you close the browser tab, you can reopen it with the link printed in the console window.

## How it's secured

| What | How |
|---|---|
| Identity | Each install creates an Ed25519 keypair (`%AppData%\Courier\identity.key`). Your public key is your identity. |
| Encryption | Every transfer runs over **TLS 1.3**, which uses forward-secret key exchange and AES-GCM or ChaCha20. |
| Authentication | **Both** sides prove they hold their private key, and each side checks the other's key against the one pinned from the invite code. No certificate authorities are involved. |
| Strangers | Connections from keys that aren't in your friends list are dropped during the TLS handshake, before any data is read. |
| Impostors | If someone else answers at your friend's address, the key won't match and Courier refuses to send. |
| Integrity | Each file is checked with SHA-256 end to end. A corrupted file is thrown away. |
| Your disk | Incoming files can only land inside `Courier Received\<friend>\`. `..`, absolute paths and drive letters are rejected. Existing files are never overwritten; the new one is saved as `name (1).ext`. Nothing is ever opened or run automatically. |
| Control panel | Listens only on `127.0.0.1` and needs a secret session cookie. It also checks the Host header and requires a custom header on every change, so websites can't control it. |

Losing `identity.key` means you have to swap invite codes again. Don't share that file with anyone.

## Without Tailscale

Courier works on any network where one PC can reach the other's port 47700/TCP, for example on the same LAN, or with a router port-forward to `47700` and your public IP in **Settings → Address**. Tailscale is still the easier and safer option.

## Building

Requires Go 1.24 or newer. It has no third-party dependencies.

```sh
go test ./...
GOOS=windows GOARCH=amd64 go build -o Courier.exe .
```

Push a tag like `v0.1.0` and the GitHub Action builds Windows, macOS and Linux binaries and attaches them to a release.

Flags: `-data <dir>` (where keys and settings are stored), `-ui-port 47701`, `-no-browser`.

## Layout

```
main.go       startup and console banner
identity.go   keys, certificates, invite codes, fingerprints
node.go       peer-to-peer protocol (listen, send, receive, ping)
paths.go      safe file name handling
config.go     settings file
web.go        local control panel API and its protections
ui/           control panel (HTML/CSS/JS, embedded into the exe)
```

## Ideas for next versions

- System tray icon instead of a console window
- "Ask before accepting" mode
- Shared folder sync, so a folder stays mirrored on both PCs
- Resume interrupted large transfers
- Send text snippets and links as well as files
