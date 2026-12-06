async function handle<T>(res: Response): Promise<T> {
  if (!res.ok) {
    const body = await res.json().catch(() => ({ error: res.statusText }));
    throw new Error(body.error || `request failed with status ${res.status}`);
  }
  return res.json() as Promise<T>;
}

export function getVolume(): Promise<{ volume: number }> {
  return fetch("/api/volume").then((res) => handle<{ volume: number }>(res));
}

export function setVolume(level: number): Promise<{ volume: number }> {
  return fetch("/api/volume", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ level }),
  }).then((res) => handle<{ volume: number }>(res));
}
