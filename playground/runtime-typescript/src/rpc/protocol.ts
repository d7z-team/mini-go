import type { WorkerConnection, WorkerPort } from "../worker-channel";
import type {
  RPCBindOptions,
  RPCConnectOptions,
  RPCContract,
  RPCMethod,
  RPCPublishOptions,
  RPCStats,
  RPCValue,
  RPCCallStages,
} from "./types";

export const CONTRACT_PROTOCOL = "minigo.rpc.contract.v4";
export const ENDPOINT_PROTOCOL = "minigo.rpc.endpoint.v14";
export const FFI_PROTOCOL = "minigo.mrpc.ffi/v7";

export interface RPCFailure {
  message: string;
  code?: string;
  metadata?: Readonly<Record<string, string>>;
  trailers?: Readonly<Record<string, string>>;
}

export type RPCConfiguration = Omit<RPCConnectOptions, "signal" | "workerUrl" | "observer"> & {
  observe?: boolean;
};

export type RPCRequest =
  | { kind: "create"; url: string; options: RPCConfiguration }
  | {
      kind: "bind";
      id: number;
      contract: RPCContract;
      options: Omit<RPCBindOptions, "signal">;
    }
  | {
      kind: "invoke";
      id: number;
      binding: number;
      method: RPCMethod;
      receiver?: number;
      arguments: readonly RPCValue[];
      encoded?: Uint8Array;
      valueTypes?: readonly string[];
      timeoutMs?: number;
      metadata?: Readonly<Record<string, string>>;
    }
  | { kind: "accept" | "discard"; id: number; result: number }
  | { kind: "closeBinding"; id: number; binding: number }
  | { kind: "closeResource"; id: number; resource: number; timeoutMs?: number }
  | {
      kind: "publish";
      id: number;
      provider: number;
      contract: RPCContract;
      options: RPCPublishOptions;
    }
  | { kind: "closePublication"; id: number; publication: number }
  | { kind: "stats"; id: number }
  | { kind: "drain"; id: number; timeoutMs?: number }
  | { kind: "cancel"; id: number }
  | {
      kind: "providerResult";
      call: number;
      values: readonly RPCValue[];
      encoded?: Uint8Array;
      valueTypes?: readonly string[];
      error?: RPCFailure;
      metadata?: Readonly<Record<string, string>>;
      trailers?: Readonly<Record<string, string>>;
      stages?: Partial<RPCCallStages>;
    }
  | { kind: "resourceClosed"; close: number; error?: RPCFailure }
  | { kind: "close" };

export type RPCResponse =
  | { kind: "callObserved"; event: import("./types").RPCCallEvent }
  | { kind: "ready" | "closed" }
  | { kind: "fatal"; error: RPCFailure }
  | { kind: "response"; id: number; value?: unknown; error?: RPCFailure }
  | {
      kind: "providerCall";
      id: number;
      provider: number;
      resource?: number;
      method: string;
      arguments: readonly RPCValue[];
      encoded?: Uint8Array;
      valueTypes?: readonly string[];
      peer: { identity: string; attributes: Record<string, string> };
      providerName: string;
      metadata: Readonly<Record<string, string>>;
      requestBytes: number;
      timeoutMs?: number;
    }
  | { kind: "providerCancel"; id: number }
  | { kind: "providerSettled"; id: number; retained: readonly number[] }
  | { kind: "resourceClose"; id: number; resource: number };

export type RPCWorkerConnection = WorkerConnection<RPCRequest, RPCResponse>;

export type RPCWorkerFactory = (options: RPCConnectOptions) => RPCWorkerConnection;

export type RPCWorkerPort = WorkerPort<RPCRequest, RPCResponse>;

export type RPCWorkerStats = RPCStats;
