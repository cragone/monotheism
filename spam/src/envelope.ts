// Signed content envelopes. Must stay byte-for-byte compatible with
// server/cmd/server/envelope.go; scripts/vector.test.mjs pins a shared vector.
import { ed25519 } from "@noble/curves/ed25519";
import { sha256 } from "@noble/hashes/sha2";
import { bytesToHex, utf8ToBytes } from "@noble/hashes/utils";

export type EnvelopeType = "post" | "like" | "unlike" | "dislike" | "undislike" | "delete" | "follow" | "unfollow" | "profile";

export type Fields = {
  type: EnvelopeType;
  target?: string;
  body?: string;
  username?: string;
  display_name?: string;
  bio?: string;
  home?: string;
  seq?: number;
};

export type Envelope = Fields & { author: string; ts: number; uid: string; sig: string };

const hx = (s?: string) => bytesToHex(utf8ToBytes(s ?? ""));

export function canonical(e: Fields & { author: string; ts: number }): string {
  return [
    "spam/v1", hx(e.type), e.author, hx(e.target), hx(e.body), hx(e.username),
    hx(e.display_name), hx(e.bio), hx(e.home), String(e.seq ?? 0), String(e.ts),
  ].join("\n");
}

export function signEnvelope(priv: Uint8Array, pubkey: string, f: Fields, ts = Math.floor(Date.now() / 1000)): Envelope {
  const base = { ...f, author: pubkey, ts };
  const uid = bytesToHex(sha256(utf8ToBytes(canonical(base))));
  const sig = bytesToHex(ed25519.sign(utf8ToBytes(uid), priv));
  return { ...base, uid, sig };
}
