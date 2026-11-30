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

## Configuration (environment)
| Variable | Meaning |
|---|---|
| `PUBLIC_URL` | Your node's public address, e.g. `https://spam.example.com`. **Required to federate**; your handle becomes `you@spam.example.com`. |
| `FEDERATION` | `on` (default when `PUBLIC_URL` is set) or `off`. |
| `OWNER_PUBKEY` | Single-user node: only this key can claim a profile. Leave unset for an open node. |
| `BLOCKED_HOSTS` | Comma-separated hosts you refuse to talk to or accept events from. |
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
