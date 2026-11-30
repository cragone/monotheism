import { useCallback, useEffect, useState, type FormEvent } from "react";
import { Link, NavLink, Route, Routes, useNavigate, useParams } from "react-router-dom";
import { fileToAvatarBase64, timeAgo, useApp, type Post, type User } from "./api";
import { downloadPhrase } from "./account";
import { useInstall, useOnline } from "./pwa";

function Avatar({ name, url, size = 10 }: { name: string; url?: string; size?: number }) {
  const px = `${size * 0.25}rem`;
  if (url) {
    return (
      <div className="avatar">
        <div className="rounded-full" style={{ width: px }}>
          <img src={url} alt={name} />
        </div>
      </div>
    );
  }
  const hue = [...name].reduce((a, c) => a + c.charCodeAt(0) * 7, 0) % 360;
  return (
    <div className="avatar avatar-placeholder">
      <div className="rounded-full text-primary-content" style={{ width: px, background: `oklch(70% 0.14 ${hue})` }}>
        <span className="font-bold">{name[0]?.toUpperCase()}</span>
      </div>
    </div>
  );
}

function Composer({ parentUid, onPosted, placeholder }: { parentUid?: string; onPosted: (p: Post) => void; placeholder?: string }) {
  const { act, me } = useApp();
  const [body, setBody] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  if (!me || me.remote) return null;
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true); setErr("");
    try {
      const p = await act<Post>({ type: "post", body: body.trim(), target: parentUid });
      setBody(""); onPosted(p);
    } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
  };
  return (
    <form onSubmit={submit} className="flex gap-3 p-4 border-b border-base-300">
      <Avatar name={me.username} url={me.avatar_url} />
      <div className="flex-1">
        <textarea
          className="textarea textarea-ghost w-full resize-none px-0 focus:outline-none text-base"
          rows={2} maxLength={500} value={body} onChange={(e) => setBody(e.target.value)}
          placeholder={placeholder ?? "Start a thread…"}
        />
        {err && <p className="text-error text-sm">{err}</p>}
        <div className="flex items-center justify-between">
          <span className="text-xs opacity-50">{body.length}/500</span>
          <button className="btn btn-primary btn-sm rounded-full" disabled={busy || !body.trim()}>Post</button>
        </div>
      </div>
    </form>
  );
}

function Heart({ filled }: { filled: boolean }) {
  return (
    <svg viewBox="0 0 24 24" className="size-6" fill={filled ? "currentColor" : "none"} stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" aria-hidden="true">
      <path d="M12 20.5s-7.5-4.6-9.2-9.4C1.6 7.6 3.7 4.5 7 4.5c2 0 3.5 1.1 5 3 1.5-1.9 3-3 5-3 3.3 0 5.4 3.1 4.2 6.6-1.7 4.8-9.2 9.4-9.2 9.4z" />
    </svg>
  );
}

function ThumbDown({ filled }: { filled: boolean }) {
  return (
    <svg viewBox="0 0 24 24" className="size-6" fill={filled ? "currentColor" : "none"} stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" strokeLinecap="round" aria-hidden="true">
      <path d="M7 14V4M7 14l-3.2-.2A1.6 1.6 0 0 1 2.4 12l1.6-6.5A2 2 0 0 1 6 4h11.2a2 2 0 0 1 2 1.7l.9 6a2 2 0 0 1-2 2.3H13l.8 3.6a2 2 0 0 1-3.6 1.5L7 14z" />
    </svg>
  );
}

function Bubble() {
  return (
    <svg viewBox="0 0 24 24" className="size-6" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" aria-hidden="true">
      <path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H11l-4.5 4v-4h0A2.5 2.5 0 0 1 4 13.5v-8z" />
    </svg>
  );
}

// 44x44px minimum hit area (iOS/Android guidance) with the icon centred in it; the
// negative margins keep the row visually tight so the bigger buttons don't add clutter.
const actionBtn = "inline-flex items-center justify-center gap-1.5 min-h-11 min-w-11 px-3 rounded-full touch-manipulation select-none transition active:scale-90 active:bg-base-300 hover:bg-base-300/50 disabled:opacity-40";

function PostCard({ post, onChange, onDelete, line }: { post: Post; onChange: (p: Post) => void; onDelete?: (id: number) => void; line?: boolean }) {
  const { act, me, id } = useApp();
  const nav = useNavigate();
  const [busy, setBusy] = useState(false);
  const canReact = !!post.uid;

  // Likes and dislikes are separate counts; a person holds at most one of them per post.
  const react = async (kind: "like" | "dislike") => {
    if (!canReact || busy) return;
    if (!id || !me || me.remote) { nav("/account"); return; }
    const on = kind === "like" ? !post.liked : !post.disliked;
    const type = kind === "like" ? (on ? "like" : "unlike") : (on ? "dislike" : "undislike");
    const next: Post = { ...post };
    if (kind === "like") {
      next.liked = on; next.likes += on ? 1 : -1;
      if (on && post.disliked) { next.disliked = false; next.dislikes -= 1; }
    } else {
      next.disliked = on; next.dislikes += on ? 1 : -1;
      if (on && post.liked) { next.liked = false; next.likes -= 1; }
    }
    onChange(next); // instant feedback, reconciled with the server below
    setBusy(true);
    try { onChange(await act<Post>({ type, target: post.uid })); } catch { onChange(post); } finally { setBusy(false); }
  };
  const del = async () => {
    if (!confirm("Delete this post?")) return;
    await act({ type: "delete", target: post.uid }); onDelete?.(post.id);
  };
  return (
    <article className="flex gap-3 p-4 pb-2 border-b border-base-300 hover:bg-base-200/40 transition-colors cursor-pointer"
      onClick={(e) => { if (!(e.target as HTMLElement).closest("a,button")) nav(`/p/${post.id}`); }}>
      <div className="flex flex-col items-center">
        <Avatar name={post.author.username} url={post.author.avatar_url} />
        {line && <div className="w-0.5 flex-1 bg-base-300 mt-2 rounded" />}
      </div>
      <div className="flex-1 min-w-0">
        <div className="flex items-baseline gap-2">
          <Link to={`/u/${post.author.username}`} className="font-semibold hover:underline">{post.author.display_name}</Link>
          <span className="text-sm opacity-50">@{post.author.username} · {timeAgo(post.created_at)}</span>
          {me?.pubkey === post.author.pubkey && post.uid && !me.remote && (
            <button onClick={del} className="ml-auto text-xs opacity-40 hover:opacity-100 hover:text-error px-2 py-2 -my-2 -mr-2">delete</button>
          )}
        </div>
        <p className="whitespace-pre-wrap break-words mt-1">{post.body}</p>
        <div className="flex items-center gap-1 mt-1 -ml-3">
          <button onClick={() => react("like")} disabled={!canReact} aria-pressed={post.liked}
            aria-label={`${post.liked ? "Remove like" : "Like"}, ${post.likes} ${post.likes === 1 ? "like" : "likes"}`}
            className={`${actionBtn} ${post.liked ? "text-primary" : "opacity-70"}`}>
            <Heart filled={post.liked} />
            {post.likes > 0 && <span className="text-sm tabular-nums">{post.likes}</span>}
          </button>
          <button onClick={() => react("dislike")} disabled={!canReact} aria-pressed={post.disliked}
            aria-label={`${post.disliked ? "Remove dislike" : "Dislike"}, ${post.dislikes} ${post.dislikes === 1 ? "dislike" : "dislikes"}`}
            className={`${actionBtn} ${post.disliked ? "text-secondary" : "opacity-70"}`}>
            <ThumbDown filled={post.disliked} />
            {post.dislikes > 0 && <span className="text-sm tabular-nums">{post.dislikes}</span>}
          </button>
          <Link to={`/p/${post.id}`} aria-label={`Replies, ${post.replies}`} className={`${actionBtn} opacity-70`}>
            <Bubble />
            {post.replies > 0 && <span className="text-sm tabular-nums">{post.replies}</span>}
          </Link>
        </div>
      </div>
    </article>
  );
}

function PostList({ posts, setPosts, empty }: { posts: Post[]; setPosts: (f: (p: Post[]) => Post[]) => void; empty: string }) {
  if (!posts.length) return <p className="p-10 text-center opacity-50">{empty}</p>;
  return <>{posts.map((p) => (
    <PostCard key={p.id} post={p}
      onChange={(n) => setPosts((l) => l.map((x) => (x.id === n.id ? n : x)))}
      onDelete={(id) => setPosts((l) => l.filter((x) => x.id !== id))} />
  ))}</>;
}

function Home() {
  const { call, me, id } = useApp();
  const [tab, setTab] = useState<"all" | "following">("all");
  const [posts, setPosts] = useState<Post[]>([]);
  const [more, setMore] = useState(false);
  const load = useCallback(async (before?: number) => {
    const r = await call<Post[]>("GET", `/api/feed?tab=${tab}${before ? `&before=${before}` : ""}`);
    setPosts((p) => (before ? [...p, ...r] : r)); setMore(r.length === 30);
  }, [call, tab]);
  useEffect(() => { load().catch(() => {}); }, [load]);
  return (
    <>
      <div role="tablist" className="tabs tabs-border sticky top-0 bg-base-100/90 backdrop-blur z-10">
        <button role="tab" className={`tab flex-1 ${tab === "all" ? "tab-active" : ""}`} onClick={() => setTab("all")}>For you</button>
        <button role="tab" className={`tab flex-1 ${tab === "following" ? "tab-active" : ""}`} onClick={() => setTab("following")}>Following</button>
      </div>
      {id && !me && <ClaimProfile />}
      <Composer onPosted={(p) => setPosts((l) => [p, ...l])} />
      <PostList posts={posts} setPosts={setPosts} empty={tab === "following" ? "Follow people to see their threads here." : "Nothing here yet. Be the first to spam."} />
      {more && <button className="btn btn-ghost w-full" onClick={() => load(posts[posts.length - 1].id)}>Load more</button>}
    </>
  );
}

function ClaimProfile() {
  const { act, node, setMe } = useApp();
  const [username, setUsername] = useState("");
  const [err, setErr] = useState("");
  const submit = async (e: FormEvent) => {
    e.preventDefault(); setErr("");
    try {
      if (!node) throw new Error("Node info not loaded yet.");
      const r = await act<{ user: User }>({ type: "profile", username, display_name: username, bio: "", home: node.host, seq: Date.now() });
      setMe(r.user);
    }
    catch (x) { setErr((x as Error).message); }
  };
  return (
    <form onSubmit={submit} className="p-4 border-b border-base-300 bg-base-200">
      <p className="font-semibold mb-2">Pick a username to start posting</p>
      <div className="join w-full">
        <span className="join-item btn btn-disabled">@</span>
        <input className="input join-item w-full" value={username} onChange={(e) => setUsername(e.target.value)} placeholder="username" maxLength={20} />
        <button className="btn btn-primary join-item">Claim</button>
      </div>
      {err && <p className="text-error text-sm mt-1">{err}</p>}
    </form>
  );
}

function ThreadPage() {
  const { pid } = useParams();
  const { call } = useApp();
  const [data, setData] = useState<{ post: Post; ancestors: Post[]; replies: Post[]; stale?: boolean } | null>(null);
  const [err, setErr] = useState("");
  const load = useCallback(() => call<typeof data>("GET", `/api/posts/${pid}`).then(setData).catch((e) => setErr(e.message)), [call, pid]);
  useEffect(() => { load(); }, [load]);
  const nav = useNavigate();
  if (err) return <p className="p-10 text-center opacity-60">{err}</p>;
  if (!data) return <div className="p-10 text-center"><span className="loading loading-dots" /></div>;
  const upd = (n: Post) => setData((d) => d && ({
    stale: d.stale,
    post: d.post.id === n.id ? n : d.post,
    ancestors: d.ancestors.map((x) => (x.id === n.id ? n : x)),
    replies: d.replies.map((x) => (x.id === n.id ? n : x)),
  }));
  return (
    <>
      <div className="p-3 border-b border-base-300 sticky top-0 bg-base-100/90 backdrop-blur z-10 flex items-center gap-3">
        <button className="btn btn-ghost btn-sm btn-circle" onClick={() => nav(-1)}>←</button>
        <span className="font-semibold">Thread</span>
      </div>
      {data.ancestors.map((a) => <PostCard key={a.id} post={a} onChange={upd} line />)}
      <div className="bg-base-200/60"><PostCard post={data.post} onChange={upd} onDelete={() => nav("/")} /></div>
      {data.stale && <p className="p-3 text-sm text-warning bg-warning/10 border-b border-base-300">This post lives on another node that didn't respond, so some replies may be missing.</p>}
      {data.post.uid
        ? <Composer parentUid={data.post.uid} placeholder={`Reply to @${data.post.author.username}…`} onPosted={() => load()} />
        : <p className="p-4 text-sm opacity-60 border-b border-base-300">This is an older, unsigned post, so it can't be replied to.</p>}
      {data.replies.map((r) => <PostCard key={r.id} post={r} onChange={upd} onDelete={() => load()} />)}
    </>
  );
}

function ProfilePage() {
  const { username } = useParams();
  const { call, act, me, setMe } = useApp();
  const [tab, setTab] = useState<"threads" | "replies">("threads");
  const [d, setD] = useState<{ user: User; followers: number; following: number; is_following: boolean; is_me: boolean; posts: Post[] } | null>(null);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState(false);
  const load = useCallback(() => call<typeof d>("GET", `/api/users/${username}?tab=${tab}`).then(setD).catch((e) => setErr(e.message)), [call, username, tab]);
  useEffect(() => { load(); }, [load]);
  if (err) return <p className="p-10 text-center opacity-60">{err}</p>;
  if (!d) return <div className="p-10 text-center"><span className="loading loading-dots" /></div>;
  const follow = async () => {
    await act({ type: d.is_following ? "unfollow" : "follow", target: d.user.pubkey }); load();
  };
  return (
    <>
      <div className="p-5 border-b border-base-300">
        <div className="flex items-start gap-4">
          <Avatar name={d.user.username} url={d.user.avatar_url} size={16} />
          <div className="flex-1">
            <h1 className="text-xl font-bold">{d.user.display_name}</h1>
            <p className="opacity-50">@{d.user.username}{d.user.remote && <span className="badge badge-sm badge-outline ml-2">remote</span>}</p>
          </div>
          {d.is_me
            ? <button className="btn btn-sm btn-outline rounded-full" onClick={() => setEditing(true)}>Edit profile</button>
            : me && !me.remote && <button className={`btn btn-sm rounded-full ${d.is_following ? "btn-outline" : "btn-primary"}`} onClick={follow}>{d.is_following ? "Following" : "Follow"}</button>}
        </div>
        {d.user.bio && <p className="mt-3 whitespace-pre-wrap">{d.user.bio}</p>}
        <p className="mt-3 text-sm opacity-60"><b>{d.followers}</b> followers · <b>{d.following}</b> following</p>
      </div>
      <div role="tablist" className="tabs tabs-border">
        <button role="tab" className={`tab flex-1 ${tab === "threads" ? "tab-active" : ""}`} onClick={() => setTab("threads")}>Threads</button>
        <button role="tab" className={`tab flex-1 ${tab === "replies" ? "tab-active" : ""}`} onClick={() => setTab("replies")}>Replies</button>
      </div>
      <PostList posts={d.posts} setPosts={(f) => setD((x) => x && { ...x, posts: f(x.posts) })} empty="Nothing yet." />
      {editing && <EditProfile user={d.user} onClose={() => setEditing(false)} onSaved={(u) => { setMe(u); setEditing(false); load(); }} />}
    </>
  );
}

function EditProfile({ user, onClose, onSaved }: { user: User; onClose: () => void; onSaved: (u: User) => void }) {
  const { call, act, node } = useApp();
  const [name, setName] = useState(user.display_name);
  const [bio, setBio] = useState(user.bio);
  const [avatarUrl, setAvatarUrl] = useState(user.avatar_url);
  const [preview, setPreview] = useState<string | undefined>();
  const [file, setFile] = useState<File | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);

  const pickFile = (f: File | null) => {
    setFile(f);
    setPreview(f ? URL.createObjectURL(f) : undefined);
  };

  const removeAvatar = async () => {
    try { await call("DELETE", "/api/me/avatar"); setAvatarUrl(undefined); setPreview(undefined); setFile(null); }
    catch (x) { setErr((x as Error).message); }
  };

  const save = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true); setErr("");
    try {
      let u = (await act<{ user: User }>({
        type: "profile", username: user.username, display_name: name.trim() || user.username, bio: bio.trim(),
        home: user.home || node?.host || "", seq: Date.now(),
      })).user;
      if (file) {
        const image = await fileToAvatarBase64(file);
        u = (await call<{ user: User }>("PUT", "/api/me/avatar", { image })).user;
      }
      onSaved(u);
    } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
  };

  return (
    <dialog className="modal modal-open">
      <form onSubmit={save} className="modal-box space-y-3">
        <h3 className="font-bold text-lg">Edit profile</h3>
        <div className="flex items-center gap-3">
          <Avatar name={user.username} url={preview ?? avatarUrl} size={16} />
          <div className="flex gap-2">
            <input type="file" accept="image/*" className="file-input file-input-sm"
              onChange={(e) => pickFile(e.target.files?.[0] ?? null)} />
            {(avatarUrl || preview) && <button type="button" className="btn btn-sm btn-ghost" onClick={removeAvatar}>Remove</button>}
          </div>
        </div>
        <input className="input w-full" value={name} onChange={(e) => setName(e.target.value)} maxLength={40} placeholder="Display name" />
        <textarea className="textarea w-full" value={bio} onChange={(e) => setBio(e.target.value)} maxLength={160} rows={3} placeholder="Bio" />
        {err && <p className="text-error text-sm">{err}</p>}
        <div className="modal-action"><button type="button" className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" disabled={busy}>Save</button></div>
      </form>
    </dialog>
  );
}

function FindPage() {
  const { call, me, id, node } = useApp();
  const [handle, setHandle] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const nav = useNavigate();
  const go = async (e: FormEvent) => {
    e.preventDefault(); setBusy(true); setErr("");
    try {
      const r = await call<{ username: string }>("POST", "/api/resolve", { handle });
      nav(`/u/${r.username}`);
    } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
  };
  return (
    <form onSubmit={go} className="p-6 space-y-3">
      <h1 className="text-2xl font-bold">Find someone</h1>
      <p className="opacity-70 text-sm">Anyone on any spam node: type their handle, like <span className="font-mono">name@node.example</span>.
        {node && <> You're on <b>{node.host}</b>.</>}</p>
      {!id && <p className="text-sm text-warning">Create an account first.</p>}
      <div className="join w-full">
        <input className="input join-item w-full" value={handle} onChange={(e) => setHandle(e.target.value)} placeholder="name@node.example" />
        <button className="btn btn-primary join-item" disabled={busy || !me || !handle.trim()}>Find</button>
      </div>
      {!node?.federation && <p className="text-sm opacity-60">Federation is off on this node.</p>}
      {err && <p className="text-error text-sm">{err}</p>}
    </form>
  );
}

function NodeSettings() {
  const { act, call, me, node, setMe } = useApp();
  const [target, setTarget] = useState("");
  const [from, setFrom] = useState("");
  const [msg, setMsg] = useState("");
  const [err, setErr] = useState("");
  if (!node) return null;
  const run = async (f: () => Promise<string>) => {
    setMsg(""); setErr("");
    try { setMsg(await f()); } catch (x) { setErr((x as Error).message); }
  };
  return (
    <div className="space-y-3 border-t border-base-300 pt-5">
      <h2 className="font-bold text-lg">Your node</h2>
      <p className="text-sm opacity-70">
        Your account is hosted on <b className="font-mono">{me?.remote ? me.home : node.host}</b>
        {node.single_user && " (a single-user node)"}. Your key signs every post, so you can take your threads to any node.
      </p>
      {me && !me.remote && (
        <>
          <div className="space-y-1">
            <label className="text-sm font-semibold">Import your threads from another node</label>
            <div className="join w-full">
              <input className="input input-sm join-item w-full" value={from} onChange={(e) => setFrom(e.target.value)} placeholder="old-node.example" />
              <button className="btn btn-sm join-item" disabled={!from.trim()} onClick={() => run(async () => {
                const r = await call<{ imported: number }>("POST", "/api/import", { host: from.trim() });
                return `Imported ${r.imported} events.`;
              })}>Import</button>
            </div>
          </div>
          <div className="space-y-1">
            <label className="text-sm font-semibold">Move this account to another node</label>
            <p className="text-xs opacity-60">Claim the same username on the new node first (sign in there with your phrase) and import your threads there. Then move: this node keeps a read-only copy and points people to the new home.</p>
            <div className="join w-full">
              <input className="input input-sm join-item w-full" value={target} onChange={(e) => setTarget(e.target.value)} placeholder="new-node.example" />
              <button className="btn btn-sm btn-warning join-item" disabled={!target.trim()} onClick={() => {
                if (!confirm(`Move @${me.username} to ${target.trim()}? You won't be able to post from this node afterwards.`)) return;
                run(async () => {
                  const r = await act<{ user: User }>({
                    type: "profile", username: me.username, display_name: me.display_name || me.username,
                    bio: me.bio, home: target.trim().toLowerCase(), seq: Date.now(),
                  });
                  setMe(r.user);
                  return `Moved to ${target.trim()}.`;
                });
              }}>Move</button>
            </div>
          </div>
        </>
      )}
      {msg && <p className="text-success text-sm">{msg}</p>}
      {err && <p className="text-error text-sm">{err}</p>}
    </div>
  );
}

function InstallCard() {
  const { canInstall, showIOSSteps, install } = useInstall();
  if (canInstall) {
    return (
      <div className="space-y-2 border-t border-base-300 pt-5">
        <h2 className="font-bold text-lg">Install spam</h2>
        <p className="text-sm opacity-70">Add spam to your home screen so it opens like an app.</p>
        <button className="btn btn-primary btn-sm" onClick={install}>Install app</button>
      </div>
    );
  }
  if (showIOSSteps) {
    return (
      <div className="space-y-2 border-t border-base-300 pt-5">
        <h2 className="font-bold text-lg">Add spam to your Home Screen</h2>
        <ol className="list-decimal pl-5 text-sm space-y-1 opacity-80">
          <li>In Safari, tap the <b>Share</b> button (the square with an arrow).</li>
          <li>Choose <b>Add to Home Screen</b>, then <b>Add</b>.</li>
        </ol>
        <div className="alert alert-warning alert-soft text-sm block">
          <p className="font-semibold">Back up your recovery phrase first.</p>
          <p>On iPhone, the Home Screen app keeps its own storage, separate from Safari. Open the installed app and use <b>Recover an existing account</b> with your 24 words.</p>
        </div>
      </div>
    );
  }
  return null;
}

function OfflineBanner() {
  const online = useOnline();
  if (online) return null;
  return <p className="p-2 text-center text-sm bg-warning/15 text-warning border-b border-base-300" role="status">You're offline. Posts and feeds need a connection.</p>;
}

function UnlockScreen() {
  const { unlock, logout } = useApp();
  const [pass, setPass] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const go = async (e: FormEvent) => {
    e.preventDefault(); setBusy(true); setErr("");
    try { await unlock(pass); } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
  };
  return (
    <form onSubmit={go} className="p-6 space-y-3">
      <h1 className="text-2xl font-bold">Unlock your account</h1>
      <p className="opacity-70 text-sm">This device's key is protected with a passphrase.</p>
      <input type="password" autoFocus className="input w-full" value={pass} onChange={(e) => setPass(e.target.value)} placeholder="Passphrase" autoComplete="current-password" />
      {err && <p className="text-error text-sm">{err}</p>}
      <button className="btn btn-primary w-full" disabled={busy || !pass}>{busy ? "Unlocking…" : "Unlock"}</button>
      <button type="button" className="btn btn-ghost btn-sm w-full" onClick={() => { if (confirm("Forget the protected account on this device? You'll need its recovery phrase to use it again.")) logout(); }}>
        Forgot passphrase? Use the recovery phrase instead
      </button>
    </form>
  );
}

function PassphraseSettings() {
  const { protectedKey, protect, unprotect } = useApp();
  const [a, setA] = useState("");
  const [b, setB] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  if (protectedKey) {
    return (
      <div className="space-y-2 border-t border-base-300 pt-5">
        <h2 className="font-bold text-lg">Passphrase protection is on</h2>
        <p className="text-sm opacity-70">Your key is encrypted on this device and you unlock it each visit.</p>
        <button className="btn btn-sm btn-outline" onClick={() => { if (confirm("Store the key unencrypted again?")) unprotect(); }}>Turn off</button>
      </div>
    );
  }
  const go = async (e: FormEvent) => {
    e.preventDefault(); setErr("");
    if (a !== b) { setErr("Passphrases don't match."); return; }
    setBusy(true);
    try { await protect(a); setA(""); setB(""); } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
  };
  return (
    <form onSubmit={go} className="space-y-2 border-t border-base-300 pt-5">
      <h2 className="font-bold text-lg">Protect this device's key</h2>
      <p className="text-sm opacity-70">Encrypt your key in this browser with a passphrase. It guards against someone reading your browser storage; it can't help if you forget it (your recovery phrase still works) and it isn't a substitute for keeping that phrase safe.</p>
      <input type="password" className="input input-sm w-full" value={a} onChange={(e) => setA(e.target.value)} placeholder="New passphrase (8+ characters)" autoComplete="new-password" />
      <input type="password" className="input input-sm w-full" value={b} onChange={(e) => setB(e.target.value)} placeholder="Repeat passphrase" autoComplete="new-password" />
      {err && <p className="text-error text-sm">{err}</p>}
      <button className="btn btn-sm" disabled={busy || !a}>{busy ? "Encrypting…" : "Set passphrase"}</button>
    </form>
  );
}

function AccountPage() {
  const { id, me, create, recover, logout, locked } = useApp();
  const [phrase, setPhrase] = useState("");
  const [err, setErr] = useState("");
  const [show, setShow] = useState(false);
  if (locked) return <UnlockScreen />;
  if (!id) {
    return (
      <div className="p-6 space-y-6">
        <div>
          <h1 className="text-2xl font-bold">Welcome to spam</h1>
          <p className="opacity-70 mt-1">There's no signup and no password. Your account is a secret key that lives on this device, backed up as a 24-word recovery phrase.</p>
        </div>
        <button className="btn btn-primary btn-lg w-full" onClick={create}>Create account</button>
        <div className="divider">or</div>
        <form className="space-y-2" onSubmit={(e) => { e.preventDefault(); try { recover(phrase); } catch (x) { setErr((x as Error).message); } }}>
          <label className="font-semibold">Recover an existing account</label>
          <textarea className="textarea w-full" rows={3} value={phrase} onChange={(e) => setPhrase(e.target.value)} placeholder="24 recovery words, separated by spaces" />
          {err && <p className="text-error text-sm">{err}</p>}
          <button className="btn w-full">Recover</button>
        </form>
        <InstallCard />
      </div>
    );
  }
  return (
    <div className="p-6 space-y-5">
      <h1 className="text-2xl font-bold">Your account</h1>
      {me ? <p>Signed in as <Link className="link" to={`/u/${me.username}`}>@{me.username}</Link></p> : <p className="opacity-70">No username yet — claim one on the home page.</p>}
      <div className="alert alert-warning alert-soft block">
        <p className="font-semibold">Back up your recovery phrase.</p>
        <p className="text-sm">It's the only way to get this account back on another device. Anyone with it controls your account; we can't reset it.</p>
      </div>
      <button className="btn w-full" onClick={() => setShow((s) => !s)}>{show ? "Hide" : "Reveal"} recovery phrase</button>
      <button className="btn btn-outline w-full" onClick={() => downloadPhrase(id)}>Download recovery phrase (.txt)</button>
      {show && (
        <ol className="grid grid-cols-3 gap-2 font-mono text-sm">
          {id.phrase.split(" ").map((w, i) => <li key={i} className="bg-base-200 rounded px-2 py-1"><span className="opacity-40 mr-1">{i + 1}</span>{w}</li>)}
        </ol>
      )}
      <p className="text-xs opacity-50 break-all">Public key: {id.pubkey}</p>
      <InstallCard />
      <PassphraseSettings />
      <NodeSettings />
      <button className="btn btn-error btn-outline w-full" onClick={() => { if (confirm("Remove this account from this device? Make sure your phrase is saved.")) logout(); }}>Remove from this device</button>
    </div>
  );
}

export default function App() {
  const { me, id, ready, locked } = useApp();
  const { canInstall, install } = useInstall();
  const link = ({ isActive }: { isActive: boolean }) => `btn btn-ghost btn-circle text-xl ${isActive ? "text-primary" : "opacity-60"}`;
  return (
    <div className="min-h-dvh flex justify-center bg-base-100">
      <div className="w-full max-w-xl border-x border-base-300 min-h-dvh pb-[calc(4.25rem+env(safe-area-inset-bottom))] relative">
        <header className="flex items-center justify-between p-3 pt-[calc(0.75rem+env(safe-area-inset-top))] border-b border-base-300">
          <Link to="/" className="text-2xl font-black tracking-tight text-primary">@spam</Link>
          <div className="flex items-center gap-2">
            {canInstall && <button className="btn btn-ghost btn-sm rounded-full" onClick={install}>Install</button>}
            {ready && !id && <Link to="/account" className="btn btn-primary btn-sm rounded-full">Get started</Link>}
          </div>
        </header>
        <OfflineBanner />
        {locked ? <UnlockScreen /> : <Routes>
          <Route path="/" element={<Home />} />
          <Route path="/p/:pid" element={<ThreadPage />} />
          <Route path="/u/:username" element={<ProfilePage />} />
          <Route path="/find" element={<FindPage />} />
          <Route path="/account" element={<AccountPage />} />
          <Route path="*" element={<p className="p-10 text-center opacity-60">Nothing here.</p>} />
        </Routes>}
        <nav className="fixed bottom-0 w-full max-w-xl flex justify-around border-t border-base-300 bg-base-100/95 backdrop-blur p-1 pb-[calc(0.25rem+env(safe-area-inset-bottom))]">
          <NavLink to="/" end className={link}>⌂</NavLink>
          <NavLink to="/find" className={link}>⌕</NavLink>
          {me && <NavLink to={`/u/${me.username}`} className={link}>☺</NavLink>}
          <NavLink to="/account" className={link}>⚙</NavLink>
        </nav>
      </div>
    </div>
  );
}
