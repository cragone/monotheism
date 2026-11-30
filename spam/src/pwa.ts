import { useCallback, useEffect, useState, useSyncExternalStore } from "react";

type InstallEvent = Event & { prompt: () => Promise<void>; userChoice: Promise<{ outcome: "accepted" | "dismissed" }> };

export function isStandalone(): boolean {
  return window.matchMedia("(display-mode: standalone)").matches || (navigator as Navigator & { standalone?: boolean }).standalone === true;
}

/** iPhone/iPad, including iPadOS which reports itself as a Mac. */
export function isIOS(): boolean {
  const ua = navigator.userAgent;
  return /iPad|iPhone|iPod/.test(ua) || (ua.includes("Macintosh") && navigator.maxTouchPoints > 1);
}

/** Android/desktop Chrome fires beforeinstallprompt; iOS never does and needs manual steps. */
export function useInstall() {
  const [evt, setEvt] = useState<InstallEvent | null>(null);
  const [installed, setInstalled] = useState(() => isStandalone());
  useEffect(() => {
    const onPrompt = (e: Event) => { e.preventDefault(); setEvt(e as InstallEvent); };
    const onInstalled = () => { setInstalled(true); setEvt(null); };
    window.addEventListener("beforeinstallprompt", onPrompt);
    window.addEventListener("appinstalled", onInstalled);
    return () => { window.removeEventListener("beforeinstallprompt", onPrompt); window.removeEventListener("appinstalled", onInstalled); };
  }, []);
  const install = useCallback(async () => {
    if (!evt) return;
    await evt.prompt();
    await evt.userChoice.catch(() => {});
    setEvt(null);
  }, [evt]);
  return { installed, canInstall: !!evt && !installed, showIOSSteps: isIOS() && !installed, install };
}

// navigator.onLine only knows whether there is a network *interface*; it stays true on
// captive-portal or dead Wi-Fi. So we also treat a failed request as "offline" until the
// next one succeeds.
let requestsFailing = false;
const listeners = new Set<() => void>();
export function reportNetwork(ok: boolean) {
  if (requestsFailing === !ok) return;
  requestsFailing = !ok;
  listeners.forEach((l) => l());
}
const subscribe = (cb: () => void) => {
  listeners.add(cb);
  window.addEventListener("online", cb); window.addEventListener("offline", cb);
  return () => { listeners.delete(cb); window.removeEventListener("online", cb); window.removeEventListener("offline", cb); };
};

export function useOnline(): boolean {
  const failing = useSyncExternalStore(subscribe, () => requestsFailing);
  const [onLine, setOnLine] = useState(() => navigator.onLine);
  useEffect(() => {
    const sync = () => setOnLine(navigator.onLine);
    window.addEventListener("online", sync); window.addEventListener("offline", sync);
    return () => { window.removeEventListener("online", sync); window.removeEventListener("offline", sync); };
  }, []);
  return onLine && !failing;
}

/** Ask the browser not to evict our storage: the account key lives there. */
export function requestPersistentStorage() {
  try { navigator.storage?.persist?.(); } catch { /* best effort */ }
}
