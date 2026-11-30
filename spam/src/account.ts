// Account model copied from super-chat: no signup/login. The account is 32
// random bytes that live only on this device, shown as a 24-word recovery
// phrase. An Ed25519 key derived from it signs every request.
import { ed25519 } from "@noble/curves/ed25519";
import { sha256 } from "@noble/hashes/sha2";
import { bytesToHex, utf8ToBytes } from "@noble/hashes/utils";
import { entropyToMnemonic, mnemonicToEntropy, validateMnemonic } from "@scure/bip39";
import { wordlist } from "@scure/bip39/wordlists/english";

const STORE = "spam.seed.v1";

export type Identity = { seed: Uint8Array; priv: Uint8Array; pubkey: string; phrase: string };

function derive(seed: Uint8Array): Identity {
  const priv = sha256(new Uint8Array([...utf8ToBytes("spam/ed25519/v1"), ...seed]));
  return {
    seed,
    priv,
    pubkey: bytesToHex(ed25519.getPublicKey(priv)),
    phrase: entropyToMnemonic(seed, wordlist),
  };
}

// The seed is kept in localStorage either as plain hex or, if the user set a
// passphrase, as an AES-GCM blob (key from PBKDF2-SHA256). A passphrase protects
// the key at rest (disk, other tabs' storage dumps, casual extension reads); it
// can't protect against malicious script running in the page while unlocked.
const ENC_STORE = "spam.seed.enc.v1";
const PBKDF2_ITER = 600_000;

export type StorageState = "none" | "plain" | "locked";

export function storageState(): StorageState {
  try {
    if (localStorage.getItem(ENC_STORE)) return "locked";
    const h = localStorage.getItem(STORE);
    return h && h.length === 64 ? "plain" : "none";
  } catch {
    return "none";
  }
}

export function loadIdentity(): Identity | null {
  try {
    if (localStorage.getItem(ENC_STORE)) return null; // needs unlockIdentity()
    const h = localStorage.getItem(STORE);
    if (!h || h.length !== 64) return null;
    const seed = Uint8Array.from(h.match(/../g)!.map((b) => parseInt(b, 16)));
    return derive(seed);
  } catch {
    return null;
  }
}

function save(id: Identity) {
  localStorage.removeItem(ENC_STORE);
  localStorage.setItem(STORE, bytesToHex(id.seed));
}

const b64 = (b: Uint8Array) => btoa(String.fromCharCode(...b));
const unb64 = (s: string) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
// WebCrypto wants plain-ArrayBuffer-backed views
const ab = (b: Uint8Array) => new Uint8Array(b);

async function passKey(pass: string, salt: Uint8Array, iter: number): Promise<CryptoKey> {
  const base = await crypto.subtle.importKey("raw", ab(utf8ToBytes(pass)), "PBKDF2", false, ["deriveKey"]);
  return crypto.subtle.deriveKey({ name: "PBKDF2", hash: "SHA-256", salt: ab(salt), iterations: iter }, base, { name: "AES-GCM", length: 256 }, false, ["encrypt", "decrypt"]);
}

/** Replace the plain seed in storage with a passphrase-encrypted copy. */
export async function protectIdentity(id: Identity, pass: string): Promise<void> {
  if (pass.length < 8) throw new Error("Use a passphrase of at least 8 characters.");
  const salt = crypto.getRandomValues(new Uint8Array(16));
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const ct = new Uint8Array(await crypto.subtle.encrypt({ name: "AES-GCM", iv }, await passKey(pass, salt, PBKDF2_ITER), ab(id.seed)));
  localStorage.setItem(ENC_STORE, JSON.stringify({ v: 1, kdf: "pbkdf2-sha256", iter: PBKDF2_ITER, salt: b64(salt), iv: b64(iv), ct: b64(ct) }));
  localStorage.removeItem(STORE);
}

export async function unlockIdentity(pass: string): Promise<Identity> {
  const raw = localStorage.getItem(ENC_STORE);
  if (!raw) throw new Error("No protected account on this device.");
  const b = JSON.parse(raw);
  try {
    const seed = new Uint8Array(await crypto.subtle.decrypt({ name: "AES-GCM", iv: ab(unb64(b.iv)) }, await passKey(pass, unb64(b.salt), b.iter), ab(unb64(b.ct))));
    return derive(seed);
  } catch {
    throw new Error("Wrong passphrase.");
  }
}

/** Go back to storing the seed unencrypted. */
export function removeProtection(id: Identity) {
  save(id);
}

export function createIdentity(): Identity {
  const id = derive(crypto.getRandomValues(new Uint8Array(32)));
  save(id);
  return id;
}

export function importPhrase(phrase: string): Identity {
  const p = phrase.trim().toLowerCase().split(/\s+/).join(" ");
  if (!validateMnemonic(p, wordlist)) throw new Error("That recovery phrase isn't valid.");
  const seed = mnemonicToEntropy(p, wordlist);
  if (seed.length !== 32) throw new Error("Recovery phrase must be 24 words.");
  const id = derive(seed);
  save(id);
  return id;
}

export function forgetIdentity() {
  localStorage.removeItem(STORE);
  localStorage.removeItem(ENC_STORE);
}

export function downloadPhrase(id: Identity) {
  const blob = new Blob([id.phrase + "\n"], { type: "text/plain" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = "spam-recovery-phrase.txt";
  a.click();
  URL.revokeObjectURL(url);
}

export async function signedFetch(id: Identity | null, method: string, path: string, body?: unknown): Promise<Response> {
  const headers: Record<string, string> = {};
  const payload = body === undefined ? "" : JSON.stringify(body);
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (id) {
    const ts = Math.floor(Date.now() / 1000).toString();
    const nonce = bytesToHex(crypto.getRandomValues(new Uint8Array(8)));
    // bind the signature to the node it's meant for (see server auth.go)
    const host = String(globalThis.location?.host ?? "").toLowerCase();
    const msg = `${method}\n${path}\n${ts}\n${nonce}\n${host}\n${bytesToHex(sha256(utf8ToBytes(payload)))}`;
    headers["X-Spam-Nonce"] = nonce;
    headers["X-Spam-Key"] = id.pubkey;
    headers["X-Spam-Ts"] = ts;
    headers["X-Spam-Sig"] = bytesToHex(ed25519.sign(utf8ToBytes(msg), id.priv));
  }
  return fetch(path, { method, headers, body: body === undefined ? undefined : payload });
}
