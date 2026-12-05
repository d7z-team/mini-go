import type { RPCCallEvent, RPCCallStages } from "./types";

export interface CallMetrics {
  stages: RPCCallStages;
  sentBytes: number;
  callId: number;
}
export function emptyStages(): RPCCallStages {
  return { encode: 0, queue: 0, write: 0, wait: 0, decode: 0, handler: 0, decision: 0 };
}
/** Allocated only for observed calls; clocks are read at actual owner boundaries. */
export class CallObservation {
  readonly started = performance.now();
  readonly stages = emptyStages();
  sentBytes = 0;
  callId = 0;
  waitStarted: number | undefined;
  event: Omit<RPCCallEvent, "durationMs" | "stages" | "sentBytes" | "callId"> | undefined;
  start(): number {
    return performance.now();
  }
  end(phase: keyof RPCCallStages, start: number | undefined): void {
    if (start !== undefined) this.stages[phase] += performance.now() - start;
  }
  metrics(): CallMetrics {
    return { stages: { ...this.stages }, sentBytes: this.sentBytes, callId: this.callId };
  }
  merge(stages: Partial<RPCCallStages> | undefined): void {
    if (stages)
      for (const key of Object.keys(stages) as (keyof RPCCallStages)[])
        this.stages[key] += stages[key] ?? 0;
  }
}
