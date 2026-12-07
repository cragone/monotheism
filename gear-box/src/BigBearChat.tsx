import { useEffect, useState } from "react";
import { subscribeHearEvents, type HeardEvent } from "./api/hearEvents";

interface Turn {
  question: string;
  answer: string | null;
  failed: boolean;
}

function turnFromEvent(e: HeardEvent): Turn {
  return { question: e.transcript, answer: e.kind === "answered" ? e.answer ?? "" : null, failed: e.kind === "answer_failed" };
}

// Shows wake-word questions and ursus's answers as they happen, fed by the
// same /api/hear-events stream ListenPanel reads (see sse.HeardEvent's Kind
// doc on the server). Unlike ListenPanel, this isn't "retain nothing": the
// server keeps the single most recent turn in memory (GET
// /api/big-bear/last) specifically so it's still readable here if you
// weren't looking at this tab when it happened, or sound_machine itself is
// what's not working -- the two reasons this was asked for.
export default function BigBearChat() {
  const [turns, setTurns] = useState<Turn[]>([]);

  useEffect(() => {
    let cancelled = false;
    fetch("/api/big-bear/last")
      .then((res) => (res.status === 200 ? res.json() : null))
      .then((e: HeardEvent | null) => {
        if (e && !cancelled) setTurns([turnFromEvent(e)]);
      })
      .catch(() => {}); // best-effort seed; the live subscription below still works without it
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    return subscribeHearEvents((e) => {
      if (e.kind === "asked") {
        setTurns((prev) => [...prev, { question: e.transcript, answer: null, failed: false }]);
      } else if (e.kind === "answered") {
        setTurns((prev) => updateLast(prev, e.transcript, { answer: e.answer ?? "" }));
      } else if (e.kind === "answer_failed") {
        setTurns((prev) => updateLast(prev, e.transcript, { failed: true }));
      }
    });
  }, []);

  if (turns.length === 0) {
    return null;
  }

  return (
    <div className="flex flex-col gap-3">
      <h2 className="text-lg font-semibold">big bear</h2>
      <div className="flex flex-col gap-2">
        {turns.map((t, i) => (
          <div key={i} className="flex flex-col gap-1">
            <p className="text-sm opacity-70">{t.question}</p>
            {t.failed ? (
              <p className="text-sm text-error">Sorry, I couldn't reach ursus just now.</p>
            ) : t.answer === null ? (
              <p className="text-sm opacity-60">
                <span className="loading loading-dots loading-xs" /> thinking…
              </p>
            ) : (
              <p className="text-sm">{t.answer}</p>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}

// Matches the most recent turn for the given question (there's no turn ID
// on the wire -- a heard transcript is all either event carries) and
// applies patch to it. Falls back to appending a new turn if somehow
// nothing matched (e.g. this tab connected after "asked" but before
// "answered"), so an answer is never silently dropped.
function updateLast(turns: Turn[], question: string, patch: Partial<Turn>): Turn[] {
  const idx = turns.map((t) => t.question).lastIndexOf(question);
  if (idx === -1) {
    return [...turns, { question, answer: null, failed: false, ...patch }];
  }
  const next = [...turns];
  next[idx] = { ...next[idx], ...patch };
  return next;
}
