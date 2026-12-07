// kind distinguishes a plain transcribed utterance from a wake-word
// question's progress through ursus -- see the server's sse.HeardEvent
// doc. Older/absent kind ("") is "heard", for back-compat.
export type HeardEventKind = "" | "heard" | "asked" | "answered" | "answer_failed";

export interface HeardEvent {
  kind: HeardEventKind;
  transcript: string;
  waveform?: number[];
  answer?: string;
  timestamp: string;
}

// Wraps a plain EventSource on /api/hear-events. Relies on EventSource's
// native auto-reconnect rather than writing manual retry logic -- a
// transient server restart self-heals without any extra client code.
export function subscribeHearEvents(onEvent: (e: HeardEvent) => void): () => void {
  const source = new EventSource("/api/hear-events");
  source.addEventListener("heard", (ev) => {
    onEvent(JSON.parse((ev as MessageEvent).data));
  });
  return () => source.close();
}
