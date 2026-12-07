import { useEffect, useState } from "react";
import { subscribeHearEvents, type HeardEvent } from "./api/hearEvents";
import Waveform from "./Waveform";

export default function ListenPanel() {
  const [latest, setLatest] = useState<HeardEvent | null>(null);

  useEffect(() => {
    // Only plain heard utterances carry a waveform worth plotting --
    // asked/answered/answer_failed are the same mic_listener utterance's
    // wake-word question making progress through ursus, not a new one
    // (see BigBearChat for those).
    return subscribeHearEvents((e) => {
      if (e.kind === "" || e.kind === "heard") setLatest(e);
    });
  }, []);

  return (
    <div className="flex flex-col gap-3">
      <h2 className="text-lg font-semibold">Listening</h2>
      {latest ? (
        <>
          <Waveform points={latest.waveform ?? []} />
          <p className="text-sm">
            {latest.transcript || <span className="opacity-60">(no speech detected)</span>}
          </p>
        </>
      ) : (
        <div className="opacity-60 text-sm">Waiting for the mic…</div>
      )}
    </div>
  );
}
