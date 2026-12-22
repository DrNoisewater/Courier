# Status notes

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
