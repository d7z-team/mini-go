import { nodeWorkerPort } from "../platform/port.node";
import type { RuntimeRequest, RuntimeResponse } from "./protocol";
import { runRuntimeWorker } from "./worker";
import { InstructionSet, type InstructionBinding } from "../vm/instructions";
export type { InstructionBinding, OpFrame, Operand } from "../vm/instructions";
export type { InstructionSpec } from "../vm/instruction-contract";

/** Install the trusted handlers in the worker before accepting an image. */
export function startRuntimeWorker(bindings: Iterable<InstructionBinding> = []): void {
  runRuntimeWorker(
    nodeWorkerPort<RuntimeRequest, RuntimeResponse>("runtime worker"),
    (callback) => setImmediate(callback),
    new InstructionSet(bindings),
  );
}
