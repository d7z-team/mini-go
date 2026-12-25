export type TypeIdentity =
  | "Void"
  | "Any"
  | { Primitive: number }
  | { Pointer: TypeIdentity }
  | { Slice: TypeIdentity }
  | { Named: { module_path: string; decl_id: string } }
  | { Structural: { module: string; node: string } };

export interface HostValue {
  typ: TypeIdentity;
  data: HostData;
}

export type HostData =
  | "Nil"
  | { Bool: boolean }
  | { Integer: bigint }
  | { Unsigned: bigint }
  | { FloatBits: bigint }
  | { ComplexBits: { real: bigint; imag: bigint } }
  | { String: Uint8Array }
  | { Array: HostValue[] }
  | { Struct: Record<string, HostValue> }
  | { Interface: HostValue }
  | { Pointer: HostAddress }
  | { Slice: { storage: HostAddress; start: bigint; length: bigint; capacity: bigint } }
  | { Map: bigint }
  | { MapEntries: [HostValue, HostValue][] }
  | { Resource: bigint }
  | { Function: { module: string; function: string; captures: HostAddress[] } }
  | { DynamicFunction: HostValue }
  | { Method: { function: HostValue; receiver?: HostValue } }
  | { Channel: { capacity: bigint; closed: boolean; queued: HostValue[] } }
  | { Mutex: { locked: boolean; waiting: bigint; granted: boolean } };

export type PathElement =
  | { Field: string }
  | { Index: bigint }
  | { ArrayView: { start: bigint; length: bigint; typ: TypeIdentity } }
  | { TypeView: TypeIdentity };

export interface HostAddress {
  object: bigint;
  path: PathElement[];
}

export interface Snapshot {
  roots: HostValue[];
  objects: HostValue[];
}

/** Omitted fields use the entry point's defaults; byte/count limits are positive. */
export interface ExecutionLimits {
  /** Cumulative across calls on this instance. Zero selects 100M, -1 is unlimited. */
  maxSteps?: number | bigint;
  maxFrames?: number;
  /** Zero disables the idle frame cache. */
  maxFrameCacheBytes?: number;
  maxRetainedRevisions?: number;
  maxDynamicTypes?: number;
  maxDynamicTypeBytes?: number | bigint;
  /** Maximum admitted logical guest storage, including pending reservations. */
  maxGuestBytes?: number | bigint;
  /** Maximum resident payload, directory, card, and scratch capacity. */
  maxResidentBytes?: number | bigint;
  maxTasks?: number;
  /** Shared by in-flight host calls and registered timers. */
  maxPendingEvents?: number;
  maxFfiBytes?: number;
  maxFfiResultBytes?: number;
}

export interface LoadLimits {
  maxImageBytes?: number;
  maxArtifactBytes?: number;
  maxPackages?: number;
  maxTypeNodes?: number;
  supportedExtensions?: readonly string[];
}

export interface ResourceOptions {
  limits?: ExecutionLimits;
  load?: LoadLimits;
}

export interface ClockSample {
  seconds: bigint;
  nanoseconds: number;
}

export interface VMOptions extends ResourceOptions {
  /** Optional per-instance allowlist, intersected with the loaded program. */
  supportedExtensions?: readonly string[];
  /** Omit for elapsed time since creation. Other sources are sampled once. */
  clock?: "system" | ClockSample;
  capabilities?: string[];
  symbols?: Uint8Array;
  /** Enables opcode and function count diagnostics. */
  profile?: boolean;
  /** Adds per-instruction wall-clock samples to function diagnostics. */
  profileTiming?: boolean;
}

export interface FrameRef {
  inline?: number;
  epoch: bigint;
  task: bigint;
  depth: bigint;
}

export interface SourceLocation {
  file: string;
  line: bigint;
  column: bigint;
}

export interface Frame {
  reference: FrameRef;
  generation: bigint;
  scope: bigint;
  program_hash: string;
  module: string;
  function: string;
  pc: bigint;
  locations: SourceLocation[];
}

export interface Stats {
  state: string;
  steps: bigint;
  occupiedBytes: bigint;
  reservedBytes: bigint;
  lastMajorReachableBytes: bigint;
  residentPageBytes: bigint;
  totalAllocatedBytes: bigint;
  totalAllocations: bigint;
  minorCollections: bigint;
  majorCollections: bigint;
  copiedBytes: bigint;
  promotedBytes: bigint;
  reclaimedBytes: bigint;
  scannedRoots: bigint;
  scannedCards: bigint;
  scannedReferences: bigint;
  gcNanos: bigint;
  activeScopes: bigint;
  tasks: bigint;
  timers: bigint;
  ffiCalls: bigint;
  ffiBytes: bigint;
  generation: bigint;
  profile?: {
    dispatches: bigint;
    opcodes: Record<string, bigint>;
    functions: Record<string, { calls: bigint; steps: bigint; nanos: bigint }>;
  };
}

export type Bindings = Snapshot & { names: string[] };
