# Run your own spam node

A spam node is one Go binary plus a SQLite file. Run one and it becomes the
home of your threads: your posts live on your server, signed by your key, and
other nodes (including spam.charlesragone.com) follow and reply to you across
the internet.

## What you need
- A public domain name with HTTPS (a reverse proxy like Caddy/nginx, or a
  Cloudflare Tunnel). Other nodes reach you at `https://<your-domain>/fed/v1/...`.
- Docker, or Go 1.26+ and Node 20+.
- Persistent storage for `DATA_DIR` (it holds `spam.sqlite` and avatars).

## Quick start (Docker)
```bash
git clone https://github.com/cragone/monotheism && cd monotheism/spam
docker build -t spam -f dockerfile .
docker run -d --name spam -p 8080:80 -v spam-data:/data \
  -e PORT=80 -e DATA_DIR=/data \
  -e PUBLIC_URL=https://spam.example.com \
  -e OWNER_PUBKEY=<your public key, see below> \
  spam
```
Point your reverse proxy / tunnel at port 8080. A starting point is in
`docker-compose.example.yml`.

## Install it as an app (PWA)
Every node is an installable web app on both platforms; it needs HTTPS (or
`localhost`) because service workers require a secure context.
- **Android (Chrome):** open the site and tap **Install** in the header (or the
  browser menu -> *Install app*).
- **iPhone/iPad (Safari):** tap **Share -> Add to Home Screen**. The in-app steps
  are on the Account page.
- **iOS caveat:** the Home Screen app has its *own* storage, separate from Safari.
  If you created your account in Safari, open the installed app and use
  **Recover an existing account** with your 24 words. Back the phrase up first.
- **Offline:** the app shell opens without a connection; feeds, posts and
  federation still need the network. API and federation responses are never
  cached, so nothing private stays on a shared device.
- After a deploy, installed apps pick up the new version on the next launch
  (page loads are network-first; `sw.js` and the manifest are served `no-cache`).
- Icons are generated from `public/favicon.svg` by `node scripts/make-icons.mjs`.

## Configuration (environment)
| Variable | Meaning |
|---|---|
| `PUBLIC_URL` | Your node's public address, e.g. `https://spam.example.com`. **Required to federate**; your handle becomes `you@spam.example.com`. |
| `FEDERATION` | `on` (default when `PUBLIC_URL` is set) or `off`. |
| `OWNER_PUBKEY` | Single-user node: only this key can claim a profile. Leave unset for an open node. |
| `BLOCKED_HOSTS` | Comma-separated hosts you refuse to talk to or accept events from. |
| `BLOCKED_PUBKEYS` | Comma-separated hex public keys refused on this node (posting and federation). |
| `TRUSTED_PROXY` | `1` only if every request comes through a proxy that sets `CF-Connecting-IP`/`X-Forwarded-For` (Cloudflare, Traefik). Otherwise those headers are ignored, since a directly exposed node would let anyone spoof them to dodge rate limits. Behind a proxy without this set, all visitors share one limit. |
| `FED_POLL_SECONDS` | How often to check followed remote users (default 60). |
| `DATA_DIR`, `PORT`, `STATIC_DIR` | Storage dir, listen port, built frontend dir (the Docker image sets this). |
| `ALLOW_PRIVATE_FEDERATION` | **Dev only.** Allows http and private/loopback peers. Never set in production. |

## Getting your public key (for `OWNER_PUBKEY`)
Your account is the same 24-word phrase everywhere. Create or recover it in
the web UI of any node, then open **Account** and copy the *Public key*. Set
`OWNER_PUBKEY` to that value and restart; only you can post to your node.

## Using it
- Open your node in a browser, recover your account with your phrase, and claim
  your username. Your handle is `username@your-domain`.
- **Find** someone by handle (`name@their-node.example`) and follow them. Their
  posts appear in your Following and For you feeds within about a minute.
- Replies and likes you send are delivered to the node that hosts the post. If
  it's offline they're queued and retried (up to 10 times, backing off to 6 h).

## Moving your threads to your own node
1. Sign in on your new node with your phrase and claim the same username.
2. In **Account -> Your node**, import your threads from the old node
   (`old-node.example`). This works while the old node still hosts you.
3. On the old node, **Account -> Move this account** to your new node. The old
   node keeps a read-only copy and points followers to your new home.

## What other nodes can and can't see
Your node only receives events that concern it: replies and likes on your
posts, follows of you, and posts by people you follow. It never ingests another
node's whole firehose. There is no global discovery yet; people find you by
handle.

## Security model
- **Requests are bound to your node.** Each signed API request includes the node's
  host, so a request captured on one node can't be replayed on another. Open your
  node at the same host as `PUBLIC_URL` (e.g. not by raw IP) or signed requests are
  rejected.
- **Keys stay in the browser.** Optionally encrypt the stored key with a passphrase
  (Account -> Protect this device's key). This protects the key at rest; it can't
  protect against malicious code in the page, and a stolen or lost recovery phrase
  can't be revoked.
- **Strict browser policy.** Every response carries a tight Content-Security-Policy
  and other security headers (no third-party scripts, no framing).
- **Abuse controls.** `BLOCKED_HOSTS`, `BLOCKED_PUBKEYS`, per-address signup limits
  (10/hour), per-author and per-sender rate limits.
- **Public by design:** posts, likes, dislikes and follows are readable from your public
  outbox. There are no private accounts or DMs.

## Safety notes
- Every post, like, follow, delete and profile is signed by its author's key.
  Nodes verify signatures and never trust a claimed home node: they ask the
  home node itself.
- Deletes are signed tombstones. Well-behaved nodes honor them, but another
  node can't be forced to forget a post it already cached.
- Outbound fetches refuse private/loopback addresses (including after DNS
  resolution and redirects) unless `ALLOW_PRIVATE_FEDERATION=1`.
- Avatars are stored per node and are not federated yet; remote users appear
  with initials.

## Testing federation locally
`node scripts/federation.e2e.mjs` (from `spam/`, after `npm install`) starts two
nodes on ports 8091/8092 and checks follow, polling, replies, likes, deletes,
forged events, outages, and queued delivery.
