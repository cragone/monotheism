// Two-node federation end-to-end test. Spawns two real nodes and drives them
// with the client's own signing code (src/account.ts, src/envelope.ts).
//   node scripts/federation.e2e.mjs
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import assert from "node:assert/strict";
import { ed25519 } from "@noble/curves/ed25519";
import { sha256 } from "@noble/hashes/sha2";
import { bytesToHex, utf8ToBytes } from "@noble/hashes/utils";
import { signedFetch } from "../src/account.ts";
import { signEnvelope } from "../src/envelope.ts";

const A = "localhost:8091", B = "localhost:8092";
const tmp = mkdtempSync(join(tmpdir(), "spam-e2e-"));
const bin = join(tmp, "spam-server");
execFileSync("go", ["build", "-o", bin, "./cmd/server"], { cwd: new URL("../server", import.meta.url).pathname, stdio: "inherit" });

const procs = {};
function start(name, host) {
  const port = host.split(":")[1];
  procs[name] = spawn(bin, [], {
    env: { ...process.env, PORT: port, PUBLIC_URL: `http://${host}`, DATA_DIR: join(tmp, name), STATIC_DIR: join(tmp, "none"),
      ALLOW_PRIVATE_FEDERATION: "1", FED_POLL_SECONDS: "2" },
    stdio: ["ignore", "ignore", "inherit"],
  });
}
const stop = (name) => procs[name]?.kill();

const realFetch = globalThis.fetch;
let base = "";
// the client signs requests for location.host; in Node we point that at the node under test
Object.defineProperty(globalThis, "location", { get: () => ({ host: base }), configurable: true });
globalThis.fetch = (u, o) => realFetch(String(u).startsWith("/") ? `http://${base}${u}` : u, o);

function person(n) {
  const seed = new Uint8Array(32).fill(n);
  const priv = sha256(new Uint8Array([...utf8ToBytes("spam/ed25519/v1"), ...seed]));
  return { priv, pubkey: bytesToHex(ed25519.getPublicKey(priv)) };
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function api(host, who, method, path, body) {
  base = host;
  const r = await signedFetch(who, method, path, body);
  const j = await r.json().catch(() => ({}));
  return { status: r.status, j };
}
const act = (host, who, f, ts) => api(host, who, "POST", "/api/events", signEnvelope(who.priv, who.pubkey, f, ts));
async function until(fn, what, ms = 15000) {
  const t = Date.now();
  for (;;) {
    try { const v = await fn(); if (v) return v; } catch { /* retry */ }
    if (Date.now() - t > ms) throw new Error("timed out waiting for: " + what);
    await sleep(300);
  }
}
const ok = (r, what) => assert.equal(r.status, 200, `${what}: ${r.status} ${JSON.stringify(r.j)}`);

let failed = false;
try {
  start("a", A); start("b", B);
  await until(async () => (await api(A, null, "GET", "/api/health")).status === 200 && (await api(B, null, "GET", "/api/health")).status === 200, "nodes up");

  const charlie = person(1), aidan = person(2), mallory = person(3);
  ok(await act(A, charlie, { type: "profile", username: "charlie", display_name: "Charlie", bio: "", home: A, seq: Date.now() }), "charlie profile");
  ok(await act(B, aidan, { type: "profile", username: "aidan", display_name: "Aidan", bio: "self-hosted", home: B, seq: Date.now() }), "aidan profile");

  // a request signed for node A can't be replayed against node B (signature is bound to the host)
  {
    base = A;
    let captured;
    const saved = globalThis.fetch;
    globalThis.fetch = async (u, o) => { captured = { u, o }; return new Response("{}"); };
    await signedFetch(charlie, "GET", "/api/me");
    globalThis.fetch = saved;
    const replay = await realFetch(`http://${B}/api/me`, { headers: captured.o.headers });
    assert.equal(replay.status, 401, "cross-node replay must be rejected");
    console.log("ok  requests are bound to their node (cross-node replay rejected)");
  }

  // a profile claiming the wrong home is refused
  const bad = await act(A, mallory, { type: "profile", username: "mal", display_name: "Mal", bio: "", home: "evil.example", seq: Date.now() });
  assert.equal(bad.status, 400, "wrong home must be rejected");

  const p1 = await act(B, aidan, { type: "post", body: "hello from node B" });
  ok(p1, "aidan post");
  const p1uid = p1.j.uid;

  // Charlie finds + follows Aidan from node A
  const found = await api(A, charlie, "POST", "/api/resolve", { handle: `aidan@${B}` });
  ok(found, "resolve");
  assert.equal(found.j.username, `aidan@${B}`);
  const prof = await api(A, charlie, "GET", `/api/users/${encodeURIComponent(found.j.username)}`);
  ok(prof, "remote profile");
  assert.equal(prof.j.user.remote, true);
  ok(await act(A, charlie, { type: "follow", target: aidan.pubkey }), "follow");
  const feed = await until(async () => {
    const f = (await api(A, charlie, "GET", "/api/feed?tab=following")).j;
    return f.some((p) => p.uid === p1uid) && f;
  }, "aidan's old post in charlie's following feed");
  console.log("ok  follow pulls history:", feed.find((p) => p.uid === p1uid).body);

  // new post arrives by polling
  ok(await act(B, aidan, { type: "post", body: "second post" }), "aidan post 2");
  await until(async () => (await api(A, charlie, "GET", "/api/feed?tab=following")).j.some((p) => p.body === "second post"), "poll picks up new post");
  console.log("ok  polling picks up new posts");

  // Charlie replies + likes on A -> pushed to B's inbox
  const cached = (await api(A, charlie, "GET", "/api/feed?tab=following")).j.find((p) => p.uid === p1uid);
  const reply = await act(A, charlie, { type: "post", body: "nice one, from A", target: p1uid });
  ok(reply, "charlie reply");
  ok(await act(A, charlie, { type: "like", target: p1uid }), "charlie like");
  const bThread = await until(async () => {
    const t = (await api(B, null, "GET", `/api/posts/${(await api(B, null, "GET", "/api/feed")).j.find((p) => p.uid === p1uid).id}`)).j;
    return t.replies.some((r) => r.uid === reply.j.uid) && t.post.likes === 1 && t;
  }, "reply + like delivered to B");
  assert.equal(bThread.replies[0].author.username, `charlie@${A}`);
  console.log("ok  replies and likes are pushed to the post's home node");

  // Charlie changes his mind: the dislike federates, replaces his like, and the counts stay separate
  const bPostId = bThread.post.id;
  ok(await act(A, charlie, { type: "dislike", target: p1uid }, Math.floor(Date.now() / 1000) + 1), "charlie dislike");
  const swapped = await until(async () => {
    const t = (await api(B, null, "GET", `/api/posts/${bPostId}`)).j;
    return t.post.likes === 0 && t.post.dislikes === 1 && t;
  }, "dislike delivered to B and replaced the like");
  assert.equal(swapped.post.dislikes, 1);
  // ...and Aidan likes his own post: 1 like + 1 dislike, never combined
  ok(await act(B, aidan, { type: "like", target: p1uid }), "aidan like");
  const both = (await api(B, null, "GET", `/api/posts/${bPostId}`)).j.post;
  assert.deepEqual([both.likes, both.dislikes], [1, 1], "likes and dislikes must be counted separately");
  console.log("ok  dislikes federate, replace a like, and are counted separately from likes");

  // Aidan follows Charlie and replies to Charlie's top-level post (B -> A)
  const top = await act(A, charlie, { type: "post", body: "charlie's thread on A" });
  ok(top, "charlie top post");
  ok(await api(B, aidan, "POST", "/api/resolve", { handle: `charlie@${A}` }), "aidan resolves charlie");
  ok(await act(B, aidan, { type: "follow", target: charlie.pubkey }), "aidan follows charlie");
  const onB = await until(async () => (await api(B, aidan, "GET", "/api/feed?tab=following")).j.find((p) => p.uid === top.j.uid), "charlie's post reaches B");
  const back = await act(B, aidan, { type: "post", body: "welcome, replying from B", target: top.j.uid });
  ok(back, "aidan reply");
  const aThread = await until(async () => {
    const t = (await api(A, null, "GET", `/api/posts/${top.j.id}`)).j;
    return t.replies.some((r) => r.uid === back.j.uid) && t;
  }, "aidan's reply delivered to A");
  assert.equal(aThread.replies[0].author.username, `aidan@${B}`);
  console.log("ok  remote reply stitched into the thread on the home node", onB.id ? "" : "");

  // forged / unwanted events are rejected by the inbox
  base = A;
  const forged = signEnvelope(aidan.priv, aidan.pubkey, { type: "post", body: "real", target: top.j.uid });
  forged.body = "tampered";
  let r = await realFetch(`http://${A}/fed/v1/inbox`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ events: [forged] }) });
  assert.equal((await r.json()).accepted, 0, "tampered event accepted");
  const unrelated = signEnvelope(mallory.priv, mallory.pubkey, { type: "post", body: "spam to a stranger", target: "ab".repeat(32) });
  r = await realFetch(`http://${A}/fed/v1/inbox`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ events: [unrelated] }) });
  assert.equal((await r.json()).accepted, 0, "unrelated event accepted");
  console.log("ok  tampered and unrelated inbox events are rejected");

  // delete propagates via the outbox tombstone
  ok(await act(B, aidan, { type: "delete", target: p1uid }), "aidan delete");
  await until(async () => !(await api(A, charlie, "GET", "/api/feed?tab=following")).j.some((p) => p.uid === p1uid), "delete reaches A");
  console.log("ok  deletes propagate");

  // node B goes down: A still serves cached posts and degrades gracefully
  const second = (await api(A, charlie, "GET", "/api/feed?tab=following")).j.find((p) => p.body === "second post");
  stop("b");
  await sleep(500);
  const t = await api(A, charlie, "GET", `/api/posts/${second.id}`);
  assert.equal(t.status, 200);
  assert.equal(t.j.stale, true, "thread should be flagged stale when home node is down");
  const queued = await act(A, charlie, { type: "like", target: second.uid });
  ok(queued, "like while B is down still succeeds locally");
  console.log("ok  node outage degrades gracefully (cached + stale flag + queued delivery)");

  // keep B down long enough for the delivery worker (5s tick) to fail at least once,
  // so we exercise the retry/backoff path rather than a first-try success
  await sleep(7000);
  const pending = await api(A, charlie, "GET", "/api/health");
  assert.equal(pending.status, 200);

  // B returns: queued like is delivered
  start("b", B);
  await until(async () => (await api(B, null, "GET", "/api/health")).status === 200, "B back");
  await until(async () => {
    const id = (await api(B, null, "GET", "/api/feed")).j.find((p) => p.uid === second.uid).id;
    return (await api(B, null, "GET", `/api/posts/${id}`)).j.post.likes === 1;
  }, "queued like delivered after B returns (after backoff)", 90000);
  console.log("ok  queued deliveries retry until the node returns");
  console.log("\nALL FEDERATION CHECKS PASSED");
} catch (e) {
  failed = true;
  console.error("FAIL:", e.message);
} finally {
  stop("a"); stop("b");
  rmSync(tmp, { recursive: true, force: true });
  process.exit(failed ? 1 : 0);
}
