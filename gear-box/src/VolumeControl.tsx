import { useEffect, useState } from "react";
import { getVolume, setVolume } from "./api/volume";

// Kept well inside the firmware's own 0.0-1.0 hard bounds -- must match
// minSafeVolume/maxSafeVolume in server/internal/handlers/volume.go.
const MIN_VOLUME = 0.05;
const MAX_VOLUME = 0.8;

export default function VolumeControl() {
  const [level, setLevel] = useState(MIN_VOLUME);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    getVolume()
      .then((status) => setLevel(status.volume))
      .catch((err) => setError(err instanceof Error ? err.message : "failed to load volume"));
  }, []);

  async function commit(next: number) {
    setBusy(true);
    setError(null);
    try {
      const status = await setVolume(next);
      setLevel(status.volume);
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to set volume");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-1">
      <label className="flex flex-col gap-1">
        <span className="text-sm opacity-70">Volume</span>
        <input
          type="range"
          min={MIN_VOLUME}
          max={MAX_VOLUME}
          step={0.05}
          className="range range-primary"
          value={level}
          disabled={busy}
          onChange={(e) => setLevel(Number(e.target.value))}
          onMouseUp={(e) => commit(Number((e.target as HTMLInputElement).value))}
          onTouchEnd={(e) => commit(Number((e.target as HTMLInputElement).value))}
          onKeyUp={(e) => commit(Number((e.target as HTMLInputElement).value))}
        />
      </label>
      {error && <div className="alert alert-error text-sm">{error}</div>}
    </div>
  );
}
