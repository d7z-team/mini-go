import { createRuntime } from "./index";
import { DebugSession } from "./runtime/debug";
import type { DebugOptions } from "./runtime/debug";
import type { RuntimeClient } from "./runtime/client";

export type * from "./runtime/debug";

export function createDebugSession(
  image: Uint8Array | ArrayBuffer,
  options: DebugOptions = {},
): Promise<DebugSession> {
  return DebugSession.create(createRuntime, image, options);
}

export function attachDebugSession(
  runtime: RuntimeClient,
  options: Pick<DebugOptions, "sources" | "entry"> = {},
): Promise<DebugSession> {
  return DebugSession.attach(runtime, options);
}
