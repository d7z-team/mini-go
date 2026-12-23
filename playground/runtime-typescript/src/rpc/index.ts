import { createRPCWorker } from "#platform";
import { RPCClient } from "./client";
import type { RPCConnectOptions, RPCConnection } from "./types";

export * from "./types";
export { ClockContract, createClockProvider, type ClockHandler } from "../runtime/clock.generated";

export function connectRPC(
  url: string | URL,
  options: RPCConnectOptions = {},
): Promise<RPCConnection> {
  return RPCClient.connect(url, options, createRPCWorker);
}
