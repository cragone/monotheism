import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { signEnvelope, type Fields } from "./envelope";
import { reportNetwork, requestPersistentStorage } from "./pwa";
import {
  createIdentity, forgetIdentity, importPhrase, loadIdentity, protectIdentity, removeProtection, signedFetch, storageState, unlockIdentity,
  type Identity,
} from "./account";

export type Author = { pubkey: string; username: string; display_name: string; avatar_url?: string };
export type Post = {
  id: number; uid: string; parent_id: number | null; body: string; created_at: number;
  author: Author; likes: number; dislikes: number; replies: number; liked: boolean; disliked: boolean;
};
export type User = { pubkey: string; username: string; display_name: string; bio: string; created_at: number; avatar_url?: string; home?: string; remote?: boolean; signed?: boolean; seq?: number };
export type NodeInfo = { host: string; federation: boolean; single_user: boolean };

// fileToAvatarBase64 resizes an image client-side to a small square JPEG and
// returns it as bare base64 (no "data:" prefix) so it can ride in a normal
// signed JSON request body.
export async function fileToAvatarBase64(file: File, max = 256, quality = 0.85): Promise<string> {
  const img = await createImageBitmap(file);
  const scale = Math.min(1, max / Math.max(img.width, img.height));
  const w = Math.round(img.width * scale), h = Math.round(img.height * scale);
  const canvas = document.createElement("canvas");
  canvas.width = w; canvas.height = h;
  canvas.getContext("2d")!.drawImage(img, 0, 0, w, h);
  const dataUrl = canvas.toDataURL("image/jpeg", quality);
  return dataUrl.slice(dataUrl.indexOf(",") + 1);
}

type Ctx = {
  id: Identity | null;
  me: User | null;
  ready: boolean;
  node: NodeInfo | null;
  call: <T = unknown>(method: string, path: string, body?: unknown) => Promise<T>;
  /** Sign an event in the browser (the seed never leaves it) and submit it. */
  act: <T = unknown>(f: Fields) => Promise<T>;
  /** A passphrase-protected account is stored on this device but not unlocked yet. */
  locked: boolean;
  /** The stored key is passphrase-encrypted (whether or not it is unlocked now). */
  protectedKey: boolean;
  unlock: (pass: string) => Promise<void>;
  protect: (pass: string) => Promise<void>;
  unprotect: () => void;
  create: () => void;
  recover: (phrase: string) => void;
  logout: () => void;
  setMe: (u: User) => void;
};

const AppCtx = createContext<Ctx>(null!);
export const useApp = () => useContext(AppCtx);

export function AppProvider({ children }: { children: ReactNode }) {
  const [id, setId] = useState<Identity | null>(() => loadIdentity());
  const [me, setMe] = useState<User | null>(null);
  const [ready, setReady] = useState(false);
  const [node, setNode] = useState<NodeInfo | null>(null);
  const [protectedKey, setProtectedKey] = useState(() => storageState() === "locked");

  useEffect(() => { if (id) requestPersistentStorage(); }, [id]);

  useEffect(() => { fetch("/api/node").then((r) => { reportNetwork(true); return r.json(); }).then(setNode).catch(() => reportNetwork(false)); }, []);

  const call = useCallback(
    async <T,>(method: string, path: string, body?: unknown): Promise<T> => {
      let r: Response;
      try { r = await signedFetch(id, method, path, body); } catch (e) { reportNetwork(false); throw e; }
      reportNetwork(true);
      const j = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(j.message || `Request failed (${r.status})`);
      return j as T;
    },
    [id],
  );

  const act = useCallback(
    async <T,>(f: Fields): Promise<T> => {
      if (!id) throw new Error("No account on this device.");
      return call<T>("POST", "/api/events", signEnvelope(id.priv, id.pubkey, f));
    },
    [id, call],
  );

  // Accounts created before signed profiles existed publish one automatically,
  // so other nodes can verify them.
  useEffect(() => {
    if (!me || !node || me.signed || me.remote) return;
    act<{ user: User }>({
      type: "profile", username: me.username, display_name: me.display_name || me.username,
      bio: me.bio, home: node.host, seq: Date.now(),
    }).then((r) => setMe(r.user)).catch(() => {});
  }, [me, node, act]);

  useEffect(() => {
    let live = true;
    setMe(null);
    if (!id) { setReady(true); return; }
    setReady(false);
    call<{ user: User | null }>("GET", "/api/me")
      .then((r) => live && setMe(r.user))
      .catch(() => {})
      .finally(() => live && setReady(true));
    return () => { live = false; };
  }, [id, call]);

  const value = useMemo<Ctx>(() => ({
    id, me, ready, call, act, node, setMe,
    locked: !id && protectedKey,
    protectedKey,
    unlock: async (pass) => { setId(await unlockIdentity(pass)); },
    protect: async (pass) => { if (!id) return; await protectIdentity(id, pass); setProtectedKey(true); },
    unprotect: () => { if (!id) return; removeProtection(id); setProtectedKey(false); },
    create: () => { setProtectedKey(false); setId(createIdentity()); },
    recover: (p) => { const i = importPhrase(p); setProtectedKey(false); setId(i); },
    logout: () => { forgetIdentity(); setProtectedKey(false); setId(null); },
  }), [id, me, ready, call, act, node, protectedKey]);

  return <AppCtx.Provider value={value}>{children}</AppCtx.Provider>;
}

export function timeAgo(ts: number) {
  const s = Math.max(1, Math.floor(Date.now() / 1000 - ts));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}
