import type {
  Bindings,
  Frame as PublicFrame,
  FrameRef,
  HostValue,
  Snapshot,
  Stats,
  VMOptions,
  ClockSample,
} from "./types";
import {
  executeInstruction,
  InstructionSet,
  type InstructionHandler,
  type InstructionLookup,
} from "./instructions";
import {
  CONTRACT,
  Kind,
  Opcode,
  ReflectOp,
  PrimitiveKind,
  STORAGE_COST,
} from "./contract.generated";
import { VMError, fail } from "./json";
import {
  binaryCode,
  binaryIntegerBits,
  normalizeIntegerBits,
  binaryScalar,
  compareCode,
  compareIntegerBits,
  complexDivide,
  convert,
  unaryCode,
  unaryIntegerBits,
  unaryScalar,
  OperatorCode,
  UnaryOperatorCode,
  type ScalarValue,
} from "./operators";
import {
  Program,
  byteKey,
  isNilAssignable,
  prepareScalarOperations,
  ScalarField,
  ScalarKernel,
  type LoadOptions,
  type PreparedAddressPlan,
  type PreparedExport,
  type PreparedFunction,
  type PreparedInstruction,
  type PreparedModule,
  type PreparedSelectCase,
  type PreparedTypeDispatch,
} from "./program";
import {
  advanceAddress,
  asIndex,
  assign,
  assertComparable,
  typeComparable,
  boolValue,
  cellAccess,
  cloneValue,
  decodeRune,
  dereference,
  fieldValue,
  fieldDirectory,
  fieldRecords,
  reflectKind,
  reflectLayout,
  guestEqual,
  importHostValue,
  indexValue,
  intValue,
  declaredMethods,
  implementsInterface,
  functionTypeSignature,
  isInterfaceType,
  methodIdentity,
  runtimeFields,
  selectMethod,
  nilValue,
  primitive,
  setIndex,
  snapshot,
  stringValue,
  storageAddress,
  zero,
  detachTypeClosure,
  type Address,
  type AddressLocation,
  type Cell,
  type Channel,
  type DynamicType,
  type FunctionValue,
  type RuntimeType,
  type SliceValue,
  type TypeNode,
  type TypeRegistry,
  type Value,
} from "./value";
import { GuestMemory, type GuestControlLease, type GuestControlReservation } from "./guest-memory";
import type { GuestHandle, ManagedLayout } from "./managed-heap";
import { FrameStorage, prepareScalarStorage } from "./frame-storage";
import { TypedMap } from "./typed-map";
import { TypedChannel } from "./typed-channel";
import {
  decodeStorage,
  encodeStorage,
  aggregateKind,
  packedAggregate,
  packedFields,
  packedItems,
  packedLength,
  prepareArrayStorageLayout,
  prepareStorageLayout,
  remapStorageLayout,
  resolveStorageLocation,
  storageReferences,
  writePackedField,
  type PackedAggregate,
  type PackedStorage,
  type StorageLayout,
  type StorageOwner,
} from "./aggregate-storage";

const LOCAL_OUTPUT = 0x80000000;
const DEFAULT_MAX_IMAGE_BYTES = 64 * 1024 * 1024;
const FRAME_CACHE_ENTRY_BYTES = 64;
const FRAME_CACHE_VALUE_BYTES = 16;
const TASK_INSTRUCTION_QUANTUM = 512;

function isIntegerPrimitive(kind: number | undefined): kind is number {
  return (
    kind !== undefined &&
    kind >= PrimitiveKind.PrimitiveInt &&
    kind <= PrimitiveKind.PrimitiveUintptr
  );
}
const EMPTY_CAPTURES: Address[] = [];
const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder("utf-8", { ignoreBOM: true });
const strictDecoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

function quoteBytes(bytes: Uint8Array): string {
  let text = '"';
  for (let i = 0; i < bytes.length; ) {
    const [r, width] = decodeRune(bytes, i);
    const c = String.fromCodePoint(r);
    if (r === 0xfffd && width === 1) text += "\\x" + bytes[i]!.toString(16);
    else if (c === '"' || c === "\\") text += "\\" + c;
    else if (r >= 7 && r <= 13) text += "\\" + "abtnvfr"[r - 7];
    else if (r < 32 || r === 127) text += "\\x" + r.toString(16).padStart(2, "0");
    else if (c === " " || /[\p{L}\p{N}\p{P}\p{S}\p{M}]/u.test(c)) text += c;
    else text += (r > 65535 ? "\\U" : "\\u") + r.toString(16).padStart(r > 65535 ? 8 : 4, "0");
    i += width;
  }
  return text + '"';
}
const strictTextDecoder = new TextDecoder("utf-8", { fatal: true });
function isFreshScalar(value: Value): boolean {
  return (
    value.kind === "bool" ||
    value.kind === "int" ||
    value.kind === "uint" ||
    value.kind === "float" ||
    value.kind === "complex"
  );
}

function isFreshScalarProducer(opcode: number): boolean {
  return (
    opcode === Opcode.zero ||
    opcode === Opcode.unary ||
    opcode === Opcode.binary ||
    opcode === Opcode.string_decode_rune ||
    opcode === Opcode.len ||
    opcode === Opcode.cap ||
    opcode === Opcode.copy
  );
}

function minMaxValues(values: readonly Value[], operator: string): Value {
  if (!values.length) invalid("min/max requires at least one value", "min_max");
  if (operator !== "min" && operator !== "max") invalid("invalid min/max operator", "min_max");
  const chooseMin = operator === "min";
  let best = values[0]!;
  for (let index = 1; index < values.length; index++) {
    const candidate = values[index]!;
    let replace = false;
    if (best.kind === "float" && candidate.kind === "float") {
      const left = best.value as number;
      const right = candidate.value as number;
      if (Number.isNaN(left)) continue;
      if (Number.isNaN(right)) {
        best = candidate;
        continue;
      }
      if (left === 0 && right === 0) {
        const leftNegative = Object.is(left, -0);
        const rightNegative = Object.is(right, -0);
        replace = chooseMin ? rightNegative && !leftNegative : !rightNegative && leftNegative;
      } else replace = chooseMin ? right < left : right > left;
    } else if (best.kind === "string" && candidate.kind === "string") {
      replace = compareCode(chooseMin ? OperatorCode.Less : OperatorCode.Greater, candidate, best);
    } else if ((best.kind === "int" || best.kind === "uint") && best.kind === candidate.kind) {
      const left = best.value as bigint;
      const right = candidate.value as bigint;
      replace = chooseMin ? right < left : right > left;
    } else invalid("operand types do not support min/max", "min_max");
    if (replace) best = candidate;
  }
  return best;
}

export interface HostInvocation {
  name: string;
  contractHash: string;
  receiverHash: string;
  ownership: string;
  lease: bigint;
  epoch: bigint;
  object: bigint;
  timeoutNanos: bigint;
}
export type VMAction =
  | { kind: "call"; id: number; route: string; payload: Uint8Array; invocation?: HostInvocation }
  | { kind: "cancel"; id: number }
  | { kind: "decision"; id: number; accepted: boolean }
  | { kind: "close" };

export interface VMPumpState {
  running: boolean;
  ready: boolean;
  closed: boolean;
  delay?: number;
  error?: string;
  executions: { id: number; state: string; settled: boolean; scopeError?: string }[];
}

type DeferredCall = { cell: Cell; memory: GuestControlLease };
type GroupCall = DeferredCall & { next: GroupCall | undefined; resident: { release(): void } };
type DeferGroup = {
  key: GuestHandle;
  head: GroupCall | undefined;
  memory: GuestControlLease;
  resident: { release(): void };
};

interface Frame {
  readonly fn: PreparedFunction;
  readonly scalarOperations: Int32Array;
  readonly revision: Revision;
  readonly profileKey: string;
  readonly locals: (Cell | undefined)[];
  readonly localBank: FrameStorage;
  readonly upvalues: Address[];
  readonly slotBank: FrameStorage;
  readonly resultBank: FrameStorage;
  /** Reused only for the synchronous duration of one instruction. */
  readonly inputScratch: Value[];
  readonly integerScratch: Uint32Array;
  readonly byteScratch: Uint8Array;
  readonly complexScratch: Float64Array;
  mapIterators?: (MapIteratorState | undefined)[];
  readonly returnOutputs: readonly number[];
  pc: number;
  rootPC?: number;
  defers?: (DeferredCall | DeferGroup)[];
  returning?: FrameStorage;
  returningCount?: number;
  panic?: Cell;
  recovered: boolean;
  deferred: boolean;
  memory: GuestControlLease;
  readonly resident: { release(): void };
  readonly storageBytes: number;
  scratchCapacity: number;
  initializing?: string;
  tailReturn?: boolean;
  completion?:
    | { kind: "reflectCall"; outputs: readonly number[] }
    | {
        kind: "dynamicCallback";
        outputs: readonly number[];
        resultTypes: RuntimeType[];
        reflectResults?: boolean;
      };
}

interface ReusableFrameStorage {
  fn: PreparedFunction;
  locals: (Cell | undefined)[];
  upvalues: Address[];
  localBank: FrameStorage;
  slotBank: FrameStorage;
  resultBank: FrameStorage;
  inputScratch: Value[];
  integerScratch: Uint32Array;
  byteScratch: Uint8Array;
  complexScratch: Float64Array;
  scratchCapacity: number;
  bytes: number;
  resident: { release(): void };
  cacheIndex: number;
}

interface FrameArguments {
  readonly frame: Frame;
  readonly operands: readonly (readonly [number, number])[];
  readonly start?: number;
  readonly receiver?: Value;
  readonly copies?: readonly boolean[];
}

interface PreparedFrameLayout {
  readonly scalarOperations: Int32Array;
  readonly locals: readonly StorageLayout[];
  readonly slots: readonly StorageLayout[];
  readonly results: readonly StorageLayout[];
  readonly resultTypes: readonly RuntimeType[];
  readonly logical: bigint;
  readonly types: readonly RuntimeType[];
  readonly layouts: readonly StorageLayout[];
  readonly bytes: number;
}

type LocalSlot = Value | Cell;

type MapIterators = NonNullable<Frame["mapIterators"]>;

function isLocalCell(slot: LocalSlot | undefined): slot is Cell {
  return Boolean(slot && "id" in slot);
}

function localValue(slot: LocalSlot): Value {
  return isLocalCell(slot) ? slot.read() : slot;
}

interface Task {
  readonly id: number;
  readonly scope: number;
  frames: Frame[];
  state: "runnable" | "blocked" | "done" | "failed" | "canceled";
  blocked?:
    | { kind: "send"; channel: Channel; value: Cell }
    | {
        kind: "receive";
        channel: Channel;
        outputs: readonly number[];
        receiveOK: boolean;
        reflected?: boolean;
      }
    | { kind: "select" }
    | {
        kind: "reflectSelect";
        cases: ReflectedSelectCase[];
        outputs: readonly number[];
        memory?: GuestControlLease;
      }
    | { kind: "ffi"; id: number };
  error?: VMError;
  memory?: GuestControlLease;
  /** Logical fuel paid for the current fused micro-op before it commits. */
  chargedInstructionSteps?: number;
}

interface ExecutionRecord {
  readonly id: number;
  readonly scope: number;
  state: "Running" | "Completed" | "Failed" | "Canceled";
  settled: boolean;
  result?: Snapshot;
  error?: VMError;
  scopeError?: VMError;
}

interface Scope {
  tasks: Set<number>;
  execution?: number;
  rootTask?: number;
  error?: VMError;
}

interface Revision {
  readonly initialized: Set<string>;
  readonly initializing: Set<string>;
  queries: readonly boolean[];
  handlers: readonly (InstructionHandler | undefined)[];
  debugFunctions?: Map<string, FunctionDebugInfo>;
  generation: number;
  program: Program;
  constants?: GuestHandle;
}

interface PendingHostCall {
  requestBytes: number;
  reserved: number;
  task: number;
  outputs: readonly number[];
  resultType: RuntimeType;
  memory: GuestControlLease;
  reply?: { payload: Uint8Array; error?: string; unavailable?: boolean };
  replyMemory?: GuestControlLease;
  cancelSent?: boolean;
}

interface TimerRecord {
  readonly signal: Value;
  readonly scope: number;
  readonly period: bigint;
  deadline: bigint;
  readonly memory: GuestControlLease;
}

interface ReflectedView {
  current?: Value;
  declaredType?: RuntimeType;
  target?: Address;
  addressable: boolean;
  settable: boolean;
  interfaceable: boolean;
  embeddedReadOnly: boolean;
}

interface ReflectedSelectCase {
  index: number;
  channel?: Cell;
  send?: Cell;
  receive: boolean;
  default: boolean;
}

interface MapIteratorState {
  map: TypedMap | undefined;
  entries: Uint32Array;
  offset: number;
  memory?: GuestControlLease;
  resident?: { release(): void };
}

interface DebugLocation {
  module?: string;
  file: string;
  line: number;
  column: number;
}

interface InlineSite {
  local_prefix: string;
  parent: number;
  module: string;
  function: string;
  call: DebugLocation;
}
interface FunctionDebugInfo {
  sites: InlineSite[];
  inline: Map<number, number>;
  name: string;
  locations: Map<number, DebugLocation[]>;
  locals: Map<string, { name: string; scope: number; generated: boolean; optimized: boolean }>;
  scopes: Map<number, { start: number; end: number }[]>;
}

interface DebugEvent {
  reason: "breakpoint" | "pause" | "step" | "exception";
  task: number;
}

export class VirtualMachine {
  private stableGlobalHeaders = new WeakMap<Cell, Uint8Array>();
  private revision: Revision;
  private readonly revisions = new Map<number, Revision>();
  private generation = 1;
  private nextTask = 1;
  private nextScope = 1;
  private nextHostCall = 1;
  private readonly tasks = new Map<number, Task>();
  private readonly deferGroups = new Map<string, DeferGroup>();
  private readonly runnable: number[] = [];
  private runnableHead = 0;
  private readonly scopes = new Map<number, Scope>();
  private readonly executions = new Map<number, ExecutionRecord>();
  private readonly pendingHost = new Map<number, PendingHostCall>();
  private readonly pendingActions: VMAction[] = [];
  private readonly timers = new Map<Channel, TimerRecord>();
  private readonly frameCache: ReusableFrameStorage[] = [];
  private frameCacheByFunction = new WeakMap<PreparedFunction, ReusableFrameStorage[]>();
  private frameCacheBytes = 0;
  private readonly options: VMOptions;
  private paused = false;
  private closing = false;
  private closed = false;
  private faulted = false;
  private ready = false;
  private initializationError?: VMError;
  // Keep the overwhelmingly common range as a machine Number.  Promotion is
  // one-way and happens only after the exact integer range is exhausted; all
  // public counters continue to expose BigInt.
  private steps = 0;
  private stepsOverflow?: bigint;
  private ffiCalls = 0n;
  private ffiBytes = 0n;
  private pendingFfiBytes = 0;
  private epoch = 1n;
  private readonly guestMemory: GuestMemory;
  private readonly storageOwner: StorageOwner;
  private readonly allocationRoots: GuestHandle[] = [];
  private gcNanos = 0n;
  private nextMajorBytes = 8n * 1024n * 1024n;
  /** Cell-to-handle owner table used only to publish explicit GC roots. */
  private readonly managedCells = new Map<Cell, NonNullable<Cell["managedHandle"]>>();
  private managedCellsByHandle = new Map<string, Cell>();
  private readonly managedStorageLayouts = new Map<
    string,
    { layout: StorageLayout; type: RuntimeType }
  >();
  private readonly channelHandles = new WeakMap<object, GuestHandle>();
  private readonly mapHandles = new WeakMap<object, GuestHandle>();
  private readonly managedValueHandles = new WeakMap<object, GuestHandle>();
  private readonly stringStorage = new WeakMap<
    Uint8Array,
    { handle: GuestHandle; offset: number }
  >();
  /**
   * Storage payloads use a numeric type id. Intern by registry and canonical
   * shape rather than RuntimeType object identity: registry.runtime() creates
   * fresh wrappers for the same type, and identity-only interning otherwise
   * retains one metadata entry per encode/decode cycle.
   */
  private readonly storageTypeIDs = new Map<string, number>();
  private readonly ownedTypes = new WeakMap<TypeRegistry, Map<string, RuntimeType>>();
  private readonly ownedLayouts = new WeakMap<StorageLayout, StorageLayout>();
  /** Type descriptors held by an in-progress reserve/build/publish operation. */
  private readonly storageConstructionPins = new Map<number, number>();
  private readonly storageDataPins = new Map<number, number>();
  private readonly storageConstructionOwners: Map<number, number>[] = [];
  private storageConstructionDepth = 0;
  private readonly storageAllocationScopes: {
    handles: GuestHandle[];
    done: boolean;
  }[] = [];
  private readonly storageRegistryIDs = new WeakMap<TypeRegistry, number>();
  private nextStorageRegistryID = 1;
  // Type descriptors belong to loaded programs/revisions; payload ids remain
  // stable for the VM lifetime and are released together with the VM ledger.
  private readonly storageTypes: (RuntimeType | undefined)[] = [];
  private readonly storageTypeKeys: (string | undefined)[] = [];
  private readonly freeStorageTypeIDs: number[] = [];
  private mapsByHandle = new Map<string, TypedMap>();
  private channelsByHandle = new Map<string, Channel>();
  private readonly functionHandles = new WeakMap<object, GuestHandle>();
  private readonly functionsByHandle = new Map<
    string,
    {
      module: string;
      function: string;
      revision: number;
      kind: Value["kind"];
      captures: RuntimeType[];
      receiver: boolean;
      dynamicType: RuntimeType;
    }
  >();
  private readonly preparedFrameLayouts = new WeakMap<PreparedFunction, PreparedFrameLayout>();
  private readonly storageLayouts = new WeakMap<RuntimeType, StorageLayout>();
  private interfaceCalls = new WeakMap<
    PreparedInstruction,
    Map<RuntimeType, { fn: PreparedFunction; generation: number }>
  >();
  private referencedRevisions = new Set<number>();
  private readonly dynamicTypes = new Map<string, RuntimeType>();
  private readonly dynamicTypeLeases = new Map<
    string,
    { memory: GuestControlLease; resident: { release(): void }; bytes: number }
  >();
  /** Test-only fault point; production options never expose allocation faults. */
  private testAllocationFault?: {
    phase: "reserve" | "build" | "publish";
    remaining: number;
  };
  // Reflection keys refer to descriptors owned by the loaded revision set.
  // The map is a lookup cache, not a guest root or a second storage ledger.
  private readonly reflectedTypes = new Map<string, RuntimeType>();
  private readonly reflectedTypeBytes = new WeakMap<Uint8Array, string>();
  private readonly reflectedTypeOwners = new Map<string, Set<string>>();
  /** A reflect.Type value can cross a frame boundary before its key string is
   * published into managed storage. Ownership transfers to the key backing
   * record when retainReflectedType observes that publication. */
  private readonly pendingReflectedTypes = new Set<string>();
  private dynamicTypeBytes = 0;
  private debugStepDepth = Infinity;
  private debugStepInstruction = false;
  private readonly debugBreakpoints = new Set<string>();
  private readonly debugEventsQueue: Record<string, unknown>[] = [];
  private readonly debugFrames = new Map<number, FrameRef>();
  private readonly debugVariables = new Map<number, FrameRef>();
  private readonly debugSources = new Map<string, { module: string; path: string; text: string }>();
  private debugEntry = "default";
  private debugExecution?: number;
  private debugTerminated = false;
  private debugConfigured = false;
  private nextDebugHandle = 1;
  private debugIgnoreBreakpoint = "";
  private debugStepTask: number | undefined;
  private readonly opcodeProfile = new Map<string, bigint>();
  private profileDispatches = 0n;
  private readonly functionProfile = new Map<
    string,
    { calls: bigint; steps: bigint; nanos: bigint }
  >();
  private readonly profileTiming: boolean;
  private readonly maxSteps: bigint | undefined;
  private readonly maxStepsNumber: number | undefined;

  readonly maxImageBytes: number;

  private constructor(
    program: Program,
    options: VMOptions,
    private readonly clockOffset: bigint,
    readonly maxInputBytes: number,
    readonly maxHostResultBytes: number,
    private readonly lookupInstruction: InstructionLookup,
  ) {
    this.options = options;
    this.profileTiming = options.profile === true && options.profileTiming === true;
    this.guestMemory = new GuestMemory(options.limits);
    this.guestMemory.managedHeap.onReclaim = (slot, generation) => {
      const key = `${slot}:${generation}`;
      this.reflectedTypeOwners.delete(key);
      const cell = this.managedCellsByHandle.get(key);
      if (cell) this.managedCells.delete(cell);
      this.managedCellsByHandle.delete(key);
      this.managedStorageLayouts.delete(key);
      const map = this.mapsByHandle.get(key);
      if (map) map.close();
      this.mapsByHandle.delete(key);
      const channel = this.channelsByHandle.get(key);
      if (channel) channel.close();
      this.channelsByHandle.delete(key);
      this.functionsByHandle.delete(key);
    };
    this.storageOwner = {
      heap: this.guestMemory.managedHeap,
      // Collection-owned containers pin their layouts after construction has
      // registered all descriptors. Keep registration itself unpinned so a
      // failed reserve/build/publish sequence can release every lease.
      registerLayout: (layout) => this.guestMemory.managedHeap.registerLayout(layout),
      retainLayout: (layout) => this.guestMemory.managedHeap.pinLayout(layout),
      releaseLayout: (layout) => this.guestMemory.managedHeap.unpinLayout(layout),
      allocate: (layout, count, logical) => this.allocatePayload(layout, count, logical),
      release: (handle) => {
        for (let index = this.allocationRoots.length - 1; index >= 0; index--) {
          const candidate = this.allocationRoots[index]!;
          if (candidate.slot === handle.slot && candidate.generation === handle.generation)
            this.allocationRoots.splice(index, 1);
        }
        this.guestMemory.managedHeap.release(handle);
      },
      beginAllocation: () => this.beginStorageAllocation(),
      encode: (value, layout, type) => {
        const releaseConstruction = this.beginStorageConstruction();
        try {
          return this.encodePayload(value, layout, type);
        } finally {
          releaseConstruction();
        }
      },
      encodeInto: (value, layout, type, target) => {
        const releaseConstruction = this.beginStorageConstruction();
        try {
          return this.encodePayload(value, layout, type, target);
        } finally {
          releaseConstruction();
        }
      },
      decode: (type, layout, bytes) => this.decodePayload(type, layout, bytes),
      copyAggregate: (value) => {
        this.allocationRoots.push(...this.referencesInValue(value));
        return this.managedCell(value).read();
      },
      beginConstruction: () => this.beginStorageConstruction(),
      retainDynamic: (layout, bytes) => this.retainStorageDynamic(layout, bytes),
      retain: (layout, bytes) =>
        this.allocationRoots.push(
          ...storageReferences(
            layout,
            new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength),
          ),
        ),
    };
    const limits = options.limits;
    const configuredMaxSteps = limits?.maxSteps;
    this.maxSteps =
      configuredMaxSteps === undefined || configuredMaxSteps === 0 || configuredMaxSteps === 0n
        ? 100_000_000n
        : configuredMaxSteps === -1 || configuredMaxSteps === -1n
          ? undefined
          : BigInt(configuredMaxSteps);
    this.maxStepsNumber =
      this.maxSteps !== undefined && this.maxSteps <= BigInt(Number.MAX_SAFE_INTEGER)
        ? Number(this.maxSteps)
        : undefined;
    this.revision = {
      initialized: new Set(),
      initializing: new Set(),
      generation: this.generation,
      program,
      ...program.bindOperations(options.supportedExtensions, lookupInstruction),
    };
    this.revisions.set(this.generation, this.revision);
    this.maxImageBytes = options.load?.maxImageBytes ?? DEFAULT_MAX_IMAGE_BYTES;
    this.attachManagedGlobals();
    this.initializeRoot();
    this.collectHeap(true);
  }

  static async create(
    image: Uint8Array,
    config: VMOptions,
    sampleClock?: (
      maxBytes: number,
      maxResultBytes: number,
    ) => Promise<(ClockSample & { received: number }) | undefined>,
    instructions?: InstructionSet,
  ): Promise<VirtualMachine> {
    let origin = performance.now();
    // A patch uses the same host policy as the initial load.
    const options = {
      ...config,
      load: loadOptions(config),
      limits: { ...config.limits },
      capabilities: [...(config.capabilities ?? [])],
      ...(config.supportedExtensions && { supportedExtensions: [...config.supportedExtensions] }),
    };
    const program = await Program.load(image, options.load);
    const capabilities = new Set(options.capabilities);
    const unavailable = program.capabilities.find((capability) => !capabilities.has(capability));
    if (unavailable)
      throw new VMError(
        `host capability is unavailable: ${unavailable}`,
        "capability_unavailable",
        "image.capabilities",
      );
    const maxInputBytes = options.limits?.maxFfiBytes ?? 8 * 1024 * 1024;
    const maxHostResultBytes = options.limits?.maxFfiResultBytes ?? 8 * 1024 * 1024;
    for (const n of [maxInputBytes, maxHostResultBytes, options.limits?.maxPendingEvents ?? 1024])
      if (!Number.isSafeInteger(n) || n <= 0)
        throw new RangeError("FFI limits must be positive integers");

    let base = 0n;
    let sample: ClockSample | undefined;
    if (options.clock === "system") {
      base = BigInt(Date.now()) * 1_000_000n;
      origin = performance.now();
    } else if (options.clock !== undefined) {
      sample = options.clock;
    } else if (program.readsClock && sampleClock) {
      const reading = await sampleClock(maxInputBytes, maxHostResultBytes);
      if (reading) {
        sample = reading;
        origin = reading.received;
      }
    }
    if (sample !== undefined) {
      if (
        typeof sample?.seconds !== "bigint" ||
        BigInt.asIntN(64, sample.seconds) !== sample.seconds ||
        !Number.isInteger(sample.nanoseconds) ||
        sample.nanoseconds < 0 ||
        sample.nanoseconds >= 1_000_000_000
      )
        throw new RangeError("invalid clock sample");
      base = sample.seconds * 1_000_000_000n + BigInt(sample.nanoseconds);
    }
    const offset = base - BigInt(Math.floor(origin * 1_000_000));
    const machine = new VirtualMachine(
      program,
      options,
      offset,
      maxInputBytes,
      maxHostResultBytes,
      InstructionSet.withStandard(instructions),
    );
    if (options.symbols) await machine.loadDebugSymbols(options.symbols);
    return machine;
  }

  private initializeRoot(): void {
    const root = this.revision.program.root;
    const module = this.revision.program.module(root);
    if (!module) fail("root module is unavailable", "image.root", "link_error");
    const initializer = module.functions.get("fn.init");
    if (!initializer) {
      this.revision.initialized.add(root);
      this.ready = true;
      return;
    }
    const scope: Scope = { tasks: new Set() };
    this.scopes.set(0, scope);
    this.revision.initializing.add(root);
    const task = this.createTask(0, initializer, [], []);
    task.frames[0]!.initializing = root;
  }

  private attachManagedGlobals(revision = this.revision): void {
    let count = 0;
    for (const module of revision.program.moduleValues())
      count +=
        module.globals.length + module.constants.filter((value) => value.kind === "slice").length;
    const heap = this.guestMemory.managedHeap;
    const anchor = this.allocatePayload(
      { stride: 8, references: [0] },
      count,
      BigInt(STORAGE_COST.record_header + count * 8),
    );
    revision.constants = anchor;
    let offset = 0;
    for (const module of revision.program.moduleValues()) {
      for (const constant of module.constants) {
        if (constant.kind !== "slice") continue;
        const slice = constant.value as SliceValue;
        if (!slice.storage.root.managedHandle)
          slice.storage = {
            root: this.managedCell(slice.storage.root.read()),
            path: slice.storage.path,
          };
        heap.writeReference(anchor, offset, slice.storage.root.managedHandle!);
        offset += 8;
      }
      for (let index = 0; index < module.globals.length; index++) {
        const global = module.globals[index]!;
        if (!global.managedHandle) module.globals[index] = this.managedCell(global.read());
        heap.writeReference(anchor, offset, module.globals[index]!.managedHandle!);
        offset += 8;
      }
    }
  }

  private async loadDebugSymbols(input: Uint8Array): Promise<void> {
    let bytes = Uint8Array.from(input);
    const maximum = this.options.load?.maxArtifactBytes ?? 64 * 1024 * 1024;
    if (bytes[0] === 0x1f && bytes[1] === 0x8b) {
      if (typeof DecompressionStream !== "function")
        throw new VMError("gzip symbols are unavailable", "invalid_symbols", "symbols");
      const reader = new Blob([bytes.buffer])
        .stream()
        .pipeThrough(new DecompressionStream("gzip"))
        .getReader();
      const chunks: Uint8Array[] = [];
      let length = 0;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        length += value.byteLength;
        if (length > maximum) {
          await reader.cancel();
          throw new VMError("symbols exceed byte limit", "load_limit", "symbols");
        }
        chunks.push(value);
      }
      bytes = new Uint8Array(length);
      let offset = 0;
      for (const chunk of chunks) {
        bytes.set(chunk, offset);
        offset += chunk.byteLength;
      }
    }
    if (bytes.byteLength > maximum)
      throw new VMError("symbols exceed byte limit", "load_limit", "symbols");
    let symbols: unknown;
    try {
      symbols = JSON.parse(strictTextDecoder.decode(bytes));
    } catch {
      throw new VMError("invalid program symbols", "invalid_symbols", "symbols");
    }
    if (!symbols || typeof symbols !== "object")
      throw new VMError("invalid program symbols", "invalid_symbols", "symbols");
    const document = symbols as {
      format?: unknown;
      version?: unknown;
      program_hash?: unknown;
      packages?: unknown;
    };
    if (
      document.format !== "mini-go-program-symbols" ||
      document.version !== CONTRACT.spec.symbols_version ||
      document.program_hash !== this.revision.program.hash ||
      !document.packages ||
      typeof document.packages !== "object"
    )
      throw new VMError("program symbols do not match the image", "invalid_symbols", "symbols");
    const functions = new Map<string, FunctionDebugInfo>();
    const filesByModule = new Map<string, Map<string, string>>();
    for (const [modulePath, unknownPackage] of Object.entries(document.packages)) {
      if (!unknownPackage || typeof unknownPackage !== "object") continue;
      const packageSymbols = unknownPackage as { files?: unknown; functions?: unknown };
      const files = new Map<string, string>();
      if (Array.isArray(packageSymbols.files))
        for (const item of packageSymbols.files) {
          if (!item || typeof item !== "object") continue;
          const file = item as { id?: unknown; path?: unknown };
          if (typeof file.id === "string" && typeof file.path === "string") {
            files.set(file.id, file.path);
            files.set(file.path, file.path);
          }
        }
      filesByModule.set(modulePath, files);
    }
    for (const [modulePath, unknownPackage] of Object.entries(document.packages)) {
      if (!unknownPackage || typeof unknownPackage !== "object") continue;
      const packageSymbols = unknownPackage as { functions?: unknown };
      const resolveFile = (file: string, owner?: string) => {
        const path = filesByModule.get(owner || modulePath)?.get(file);
        if (!path && owner)
          throw new VMError("unknown inline source file", "invalid_symbols", "symbols");
        return path ?? file;
      };
      if (!Array.isArray(packageSymbols.functions)) continue;
      for (const item of packageSymbols.functions) {
        if (!item || typeof item !== "object") continue;
        const fn = item as {
          id?: unknown;
          name?: unknown;
          inline_sites?: InlineSite[];
          scopes?: { id: number; ranges?: { start: number; end: number }[] }[];
          locals?: unknown;
          locations?: unknown;
        };
        if (typeof fn.id !== "string") continue;
        const info: FunctionDebugInfo = {
          name: typeof fn.name === "string" && fn.name ? fn.name : fn.id,
          sites: [],
          inline: new Map(),
          locations: new Map(),
          locals: new Map(),
          scopes: new Map(),
        };
        for (const site of fn.inline_sites ?? []) {
          const parent = site?.parent ?? 0;
          if (
            !Number.isSafeInteger(parent) ||
            parent < 0 ||
            parent > info.sites.length ||
            typeof site?.local_prefix !== "string" ||
            !site.local_prefix ||
            typeof site?.module !== "string" ||
            typeof site?.function !== "string" ||
            typeof site?.call?.file !== "string" ||
            !Number.isSafeInteger(site.call.line) ||
            !Number.isSafeInteger(site.call.column)
          )
            throw new VMError("invalid inline site", "invalid_symbols", "symbols");
          if (!filesByModule.has(site.module))
            throw new VMError("unknown inline module", "invalid_symbols", "symbols");
          info.sites.push({
            ...site,
            parent,
            call: { ...site.call, file: resolveFile(site.call.file, site.call.module) },
          });
        }
        for (const scope of fn.scopes ?? []) info.scopes.set(scope.id, scope.ranges ?? []);
        if (Array.isArray(fn.locals))
          for (const unknownLocal of fn.locals) {
            if (!unknownLocal || typeof unknownLocal !== "object") continue;
            const local = unknownLocal as {
              id?: unknown;
              name?: unknown;
              scope?: number;
              generated?: boolean;
              optimized?: boolean;
            };
            if (typeof local.id === "string")
              info.locals.set(local.id, {
                name: typeof local.name === "string" && local.name ? local.name : local.id,
                scope: local.scope ?? 0,
                generated: local.generated ?? false,
                optimized: local.optimized ?? false,
              });
          }
        if (Array.isArray(fn.locations))
          for (const unknownLocation of fn.locations) {
            if (!unknownLocation || typeof unknownLocation !== "object") continue;
            const location = unknownLocation as { pc?: unknown; points?: unknown; inline?: number };
            if (!Number.isSafeInteger(location.pc) || !Array.isArray(location.points)) continue;
            const points: DebugLocation[] = [];
            for (const unknownPoint of location.points) {
              if (!unknownPoint || typeof unknownPoint !== "object") continue;
              const point = unknownPoint as {
                module?: unknown;
                file?: unknown;
                line?: unknown;
                column?: unknown;
              };
              if (
                typeof point.file === "string" &&
                Number.isSafeInteger(point.line) &&
                Number.isSafeInteger(point.column)
              )
                points.push({
                  ...(typeof point.module === "string" ? { module: point.module } : {}),
                  file: resolveFile(
                    point.file,
                    typeof point.module === "string" ? point.module : undefined,
                  ),
                  line: point.line as number,
                  column: point.column as number,
                });
            }
            const pc = location.pc as number;
            if (location.inline !== undefined) {
              if (
                !Number.isInteger(location.inline) ||
                location.inline < 0 ||
                location.inline > info.sites.length
              )
                throw new VMError("invalid inline location", "invalid_symbols", "symbols");
              info.inline.set(pc, location.inline);
            }
            if (points.length && pc !== undefined)
              info.locations.set(pc, [...(info.locations.get(pc) ?? []), ...points]);
          }
        functions.set(`${modulePath}\0${fn.id}`, info);
      }
    }
    this.revision.debugFunctions = functions;
  }

  start(entryName: string, arguments_: HostValue[]): number {
    if (this.faulted) throw new VMError("instance faulted", "instruction_failure", "instance");
    if (!this.ready || this.closing)
      throw new VMError("instance is unavailable", "closed", "instance");
    const entry = this.revision.program.entry(entryName);
    if (!entry) throw new VMError(`unknown entry ${entryName}`, "missing_entry", "entry");
    const fn = this.revision.program.function(entry.module, entry.function);
    if (arguments_.length !== fn.signature.params.length)
      throw new VMError("entry argument count mismatch", "invalid_argument", "arguments");
    const values = arguments_.map((value, index) =>
      this.convertValue(importHostValue(value, fn.module.registry), fn.localTypes[index]!),
    );
    const scopeID = this.nextScope++;
    const executionID = scopeID;
    this.scopes.set(scopeID, { tasks: new Set(), execution: executionID });
    this.executions.set(executionID, {
      id: executionID,
      scope: scopeID,
      state: "Running",
      settled: false,
    });
    let task: Task;
    const operationRootCount = this.allocationRoots.length;
    this.allocationRoots.push(...values.flatMap((value) => [...this.referencesInValue(value)]));
    try {
      task = this.createTask(scopeID, fn, values, []);
    } catch (error) {
      this.allocationRoots.length = operationRootCount;
      this.scopes.delete(scopeID);
      this.executions.delete(executionID);
      this.collectHeap(true);
      if (error instanceof VMError && error.code === "collection_required")
        throw new VMError("guest memory budget exceeded", "allocation_limit", "memory");
      throw error;
    }
    this.allocationRoots.length = operationRootCount;
    this.scopes.get(scopeID)!.rootTask = task.id;
    return executionID;
  }

  private createTask(
    scope: number,
    fn: PreparedFunction,
    arguments_: Value[],
    captures: Address[],
    revision: Revision = this.revision,
  ): Task {
    const maxTasks = this.options.limits?.maxTasks ?? 256;
    if (this.tasks.size >= maxTasks)
      throw new VMError("task limit exceeded", "task_limit", "scheduler");
    const taskMemory = this.reserveControl(BigInt(STORAGE_COST.control_record));
    const task: Task = {
      id: this.nextTask++,
      scope,
      frames: [],
      state: "runnable",
    };
    try {
      this.pushFrame(task, this.createFrame(fn, revision, arguments_, captures, [], false));
      task.memory = taskMemory.commit();
      this.tasks.set(task.id, task);
      this.scopes.get(scope)!.tasks.add(task.id);
      this.runnable.push(task.id);
      return task;
    } catch (error) {
      taskMemory.abort();
      task.memory?.release();
      throw error;
    }
  }

  private localCell(frame: Frame, index: number): Cell {
    const type = frame.fn.localTypes[index];
    if (!type) invalid("local index is invalid", frame.fn.id);
    const slot = frame.locals[index] ?? frame.localBank.read(index) ?? zero(type);
    if (isLocalCell(slot)) return slot;
    const root = this.managedCell(slot);
    frame.locals[index] = root;

    return root;
  }

  private frameLocal(frame: Frame, index: number): LocalSlot {
    const slot = frame.locals[index];
    if (slot) return slot;
    if (frame.fn.cellLocals.has(index)) return this.localCell(frame, index);
    const value = frame.localBank.read(index);
    if (!value) invalid("local index is invalid", frame.fn.id);
    return value;
  }

  private frameSlot(frame: Frame, index: number): Value {
    const value = frame.slotBank.read(index);
    if (!value) invalid("temporary is not initialized", "operand");
    return value;
  }

  private scalarOperand(frame: Frame, operand: readonly [number, number]): ScalarValue {
    return this.scalarOperandAt(frame, operand[0], operand[1]);
  }

  private scalarOperandAt(frame: Frame, kind: number, index: number): ScalarValue {
    const value =
      kind === 3
        ? frame.localBank.root.readScalar(index)
        : kind === 0
          ? frame.slotBank.readScalar(index)
          : kind === 1
            ? (frame.fn.module.constants[index]?.value as ScalarValue | undefined)
            : kind === 2
              ? frame.localBank.readScalar(index)
              : undefined;
    if (value === undefined) invalid("scalar operand is not initialized", "operand");
    return value;
  }

  private integerOperandBits(
    frame: Frame,
    operand: readonly [number, number],
    targetOffset: number,
  ): void {
    this.integerOperandBitsAt(frame, operand[0], operand[1], targetOffset);
  }

  private integerOperandBitsAt(
    frame: Frame,
    kind: number,
    index: number,
    targetOffset: number,
  ): void {
    let found = false;
    if (kind === 3)
      found = frame.localBank.root.readIntegerBits(index, frame.integerScratch, targetOffset);
    else if (kind === 0)
      found = frame.slotBank.readIntegerBits(index, frame.integerScratch, targetOffset);
    else if (kind === 1) {
      const bits = frame.fn.module.constantIntegerBits;
      frame.integerScratch[targetOffset] = bits[index * 2]!;
      frame.integerScratch[targetOffset + 1] = bits[index * 2 + 1]!;
      found = true;
    } else if (kind === 2)
      found = frame.localBank.readIntegerBits(index, frame.integerScratch, targetOffset);
    if (!found) invalid("integer operand is not initialized", "operand");
  }

  private writeIntegerOutput(frame: Frame, target: number, low: number, high: number): void {
    const physical = (target & 0x40000000) !== 0;
    const bank = physical
      ? frame.localBank.root
      : (target & LOCAL_OUTPUT) !== 0
        ? frame.localBank
        : frame.slotBank;
    const index = physical
      ? target & ~0x40000000
      : (target & LOCAL_OUTPUT) !== 0
        ? target & ~LOCAL_OUTPUT
        : target;
    if (!bank.writeIntegerBits(index, low, high))
      invalid("integer output storage mismatch", frame.fn.id);
  }

  private writeScalarOutput(frame: Frame, target: number, value: ScalarValue): void {
    const physical = (target & 0x40000000) !== 0;
    const bank = physical
      ? frame.localBank.root
      : (target & LOCAL_OUTPUT) !== 0
        ? frame.localBank
        : frame.slotBank;
    const index = physical
      ? target & ~0x40000000
      : (target & LOCAL_OUTPUT) !== 0
        ? target & ~LOCAL_OUTPUT
        : target;
    if (!bank.writeScalar(index, value)) invalid("scalar output storage mismatch", frame.fn.id);
  }

  /** Create a stable cell and publish its backing payload in the managed
   * directory. Bytes/string data are read from the managed page. */
  private managedCell(
    value: Value,
    storageLayout = this.storageLayoutForManagedValue(value),
  ): Cell {
    if (storageLayout.dynamics.length === 0) return this.createManagedCell(value, storageLayout);
    const releaseConstruction = this.beginStorageConstruction();
    try {
      return this.createManagedCell(value, storageLayout);
    } finally {
      releaseConstruction();
    }
  }

  private createManagedCell(value: Value, storageLayout: StorageLayout): Cell {
    const storedType = this.ownedType(value.type);
    const sourceLayout = storageLayout;
    storageLayout =
      this.ownedLayouts.get(sourceLayout) ??
      remapStorageLayout(sourceLayout, (type) => this.ownedType(type));
    this.ownedLayouts.set(sourceLayout, storageLayout);
    const initial = value.kind === "bytes" ? (value.value as Uint8Array) : undefined;
    const codec = value.kind !== "bytes";
    const payload = codec ? this.encodePayload(value, storageLayout) : initial;
    const bytes =
      BigInt(STORAGE_COST.record_header) +
      (initial ? BigInt(initial.length) : storageLayout.logical);
    const payloadLength = payload?.byteLength ?? storageLayout.size;
    const handle = this.allocatePayload(
      {
        stride: Math.max(8, payloadLength),
        references: codec ? storageLayout.references : [],
        dynamics: codec ? storageLayout.dynamics : [],
      },
      1,
      bytes,
      payload,
    );
    const kind = value.kind;
    const packedStorage: PackedStorage = {
      handle,
      read: (offset, length) => this.guestMemory.managedHeap.read(handle, offset, length),
      write: (offset, bytes) => this.guestMemory.managedHeap.write(handle, bytes, offset),
    };
    let root: Cell;
    root = cellAccess(
      () => {
        const aggregate =
          codec && (aggregateKind(storedType) ?? (storageLayout.element ? "array" : undefined));
        if (aggregate)
          return {
            type: storedType,
            kind: aggregate,
            value: {
              storage: packedStorage,
              offset: 0,
              layout: storageLayout,
              type: storedType,
              owner: this.storageOwner,
            } satisfies PackedAggregate,
          };
        if (codec)
          return this.decodePayload(
            storedType,
            storageLayout,
            this.guestMemory.managedHeap.read(handle, 0, payloadLength),
          );
        return {
          type: storedType,
          kind,
          value: this.guestMemory.managedHeap.read(handle, 0, payloadLength),
        };
      },
      (next) => {
        const releaseConstruction = this.beginStorageConstruction();
        try {
          const encoded = codec
            ? this.encodePayload(next, storageLayout, storedType)
            : (next.value as Uint8Array);
          if (encoded.byteLength !== payloadLength)
            invalid("cell assignment changes its storage layout", "memory.cell");
          this.guestMemory.managedHeap.write(handle, encoded);
        } finally {
          releaseConstruction();
        }
      },
    );
    root.managedHandle = handle;
    root.managedLocation = { handle, offset: 0, type: storedType, layout: storageLayout };
    root.readLocation = (location) => {
      if (location.handle.slot !== handle.slot || location.handle.generation !== handle.generation)
        return undefined;
      const aggregate =
        aggregateKind(location.type) ?? (location.layout.element ? "array" : undefined);
      if (aggregate)
        return {
          type: location.type,
          kind: aggregate,
          value: {
            storage: packedStorage,
            offset: location.offset,
            layout: location.layout,
            type: location.type,
            owner: this.storageOwner,
          } satisfies PackedAggregate,
        };
      return this.decodePayload(
        location.type,
        location.layout,
        this.guestMemory.managedHeap.read(handle, location.offset, location.layout.size),
      );
    };
    root.writeLocation = (location, next) => {
      if (location.handle.slot !== handle.slot || location.handle.generation !== handle.generation)
        return false;
      const releaseConstruction = this.beginStorageConstruction();
      try {
        const encoded = this.encodePayload(next, location.layout, location.type);
        this.guestMemory.managedHeap.write(handle, encoded, location.offset);
        return true;
      } finally {
        releaseConstruction();
      }
    };
    this.managedStorageLayouts.set(`${handle.slot}:${handle.generation}`, {
      layout: storageLayout,
      type: storedType,
    });
    (this.managedCellsByHandle ?? (this.managedCellsByHandle = new Map())).set(
      `${handle.slot}:${handle.generation}`,
      root,
    );
    if (this.managedCells) this.managedCells.set(root, root.managedHandle);
    return root;
  }

  private storageLayoutForManagedValue(value: Value): StorageLayout {
    if (value.kind === "bytes")
      return prepareArrayStorageLayout(
        primitive(value.type.registry, PrimitiveKind.PrimitiveUint8),
        (value.value as Uint8Array).length,
      );
    if (
      value.kind === "array" &&
      value.type.registry.underlying(value.type).ref.kind === Kind.Slice
    )
      return prepareArrayStorageLayout(
        this.elementType(value.type),
        packedLength(value) ?? (value.value as Value[]).length,
      );
    const cached = this.storageLayouts.get(value.type);
    if (cached) return cached;
    const layout = prepareStorageLayout(value.type);
    this.storageLayouts.set(value.type, layout);
    return layout;
  }

  private storageLayout(type: RuntimeType): StorageLayout {
    const cached = this.storageLayouts.get(type);
    if (cached) return cached;
    const layout = prepareStorageLayout(type);
    this.storageLayouts.set(type, layout);
    return layout;
  }

  private ownedType(type: RuntimeType): RuntimeType {
    let entries = this.ownedTypes.get(type.registry);
    const key = type.registry.key(type);
    const known = entries?.get(key);
    if (known) return known;
    const closure = detachTypeClosure(type);
    for (const [source, detached] of closure.entries) {
      let sourceEntries = this.ownedTypes.get(source.registry);
      if (!sourceEntries) this.ownedTypes.set(source.registry, (sourceEntries = new Map()));
      sourceEntries.set(source.registry.key(source), detached);
      let detachedEntries = this.ownedTypes.get(detached.registry);
      if (!detachedEntries) this.ownedTypes.set(detached.registry, (detachedEntries = new Map()));
      detachedEntries.set(detached.registry.key(detached), detached);
    }
    entries = this.ownedTypes.get(type.registry);
    return entries?.get(key) ?? closure.root;
  }

  private storageTypeID(type: RuntimeType): number {
    type = this.ownedType(type);
    let registryID = this.storageRegistryIDs.get(type.registry);
    if (registryID === undefined) {
      registryID = this.nextStorageRegistryID++;
      this.storageRegistryIDs.set(type.registry, registryID);
    }
    const key = `${registryID}:${type.registry.key(type)}`;
    const known = this.storageTypeIDs.get(key);
    if (known !== undefined) {
      if (this.storageConstructionDepth > 0) {
        this.storageConstructionPins.set(known, (this.storageConstructionPins.get(known) ?? 0) + 1);
        const owner = this.storageConstructionOwners[this.storageConstructionOwners.length - 1];
        if (owner) owner.set(known, (owner.get(known) ?? 0) + 1);
      }
      return known;
    }
    const id = this.freeStorageTypeIDs.pop() ?? this.storageTypes.length + 1;
    if (id > 0xffff_ffff) fail("storage type index overflow", "memory.type", "allocation_limit");
    this.storageTypes[id - 1] = type;
    this.storageTypeKeys[id - 1] = key;
    this.storageTypeIDs.set(key, id);
    if (this.storageConstructionDepth > 0) {
      this.storageConstructionPins.set(id, (this.storageConstructionPins.get(id) ?? 0) + 1);
      const owner = this.storageConstructionOwners[this.storageConstructionOwners.length - 1];
      if (owner) owner.set(id, (owner.get(id) ?? 0) + 1);
    }
    return id;
  }

  private beginStorageConstruction(): () => void {
    this.storageConstructionDepth++;
    const owned = new Map<number, number>();
    this.storageConstructionOwners.push(owned);
    return () => {
      const owner = this.storageConstructionOwners.pop();
      if (owner)
        for (const [id, ownedCount] of owner) {
          const count = this.storageConstructionPins.get(id) ?? 0;
          if (count <= ownedCount) this.storageConstructionPins.delete(id);
          else this.storageConstructionPins.set(id, count - ownedCount);
        }
      this.storageConstructionDepth--;
    };
  }

  /**
   * Container mutation scope for allocations made while encoding a pending
   * entry. Nested allocations are merged into the parent on commit; aborting
   * releases only handles created by this scope, so borrowed input roots stay
   * untouched.
   */
  private beginStorageAllocation(): { commit(): void; abort(): void } {
    const scope = { handles: [] as GuestHandle[], done: false };
    this.storageAllocationScopes.push(scope);
    const finish = (commit: boolean): void => {
      if (scope.done) return;
      scope.done = true;
      const current = this.storageAllocationScopes.pop();
      if (current !== scope) invalid("storage allocation scopes are unbalanced", "memory.scope");
      if (commit) {
        const parent = this.storageAllocationScopes[this.storageAllocationScopes.length - 1];
        parent?.handles.push(...scope.handles);
        return;
      }
      for (let index = scope.handles.length - 1; index >= 0; index--) {
        const handle = scope.handles[index]!;
        if (this.guestMemory.managedHeap.has(handle)) this.storageOwner.release(handle);
      }
    };
    return { commit: () => finish(true), abort: () => finish(false) };
  }

  private retainStorageDynamic(layout: StorageLayout, bytes: Uint8Array): () => void {
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const ids = new Map<number, number>();
    for (const offset of layout.dynamics) {
      const id = view.getUint32(offset, true);
      if (!id) continue;
      ids.set(id, (ids.get(id) ?? 0) + 1);
      this.storageDataPins.set(id, (this.storageDataPins.get(id) ?? 0) + 1);
    }
    return () => {
      for (const [id, count] of ids) {
        const current = this.storageDataPins.get(id) ?? 0;
        if (current <= count) this.storageDataPins.delete(id);
        else this.storageDataPins.set(id, current - count);
      }
    };
  }

  private storageType(id: number): RuntimeType {
    const type = this.storageTypes[id - 1];
    if (!type) invalid("dynamic storage type is unavailable", "memory.type");
    return type;
  }

  private storageBox(handle: GuestHandle): Value {
    const cell = this.managedCellsByHandle.get(`${handle.slot}:${handle.generation}`);
    if (!cell) invalid("dynamic storage box is unavailable", "memory.handle");
    return cell.read();
  }

  private collectionReferenceHandle(value: Value | undefined): GuestHandle | undefined {
    if (!value) return undefined;
    switch (value.kind) {
      case "pointer":
        return (value.value as Address).root.managedHandle;
      case "slice":
        return (value.value as SliceValue).storage.root.managedHandle;
      case "map":
        return this.mapHandles.get(value.value as object);
      case "channel":
        return this.channelHandles.get(value.value as object);
      case "function":
      case "method":
      case "dynamicFunction":
        return this.storeFunction(value);
      case "string":
      case "bytes":
      case "bool":
      case "int":
      case "uint":
      case "float":
      case "complex":
      case "array":
      case "struct": {
        const object = value as object;
        const existing = this.managedValueHandles.get(object);
        if (existing && this.guestMemory.managedHeap.has(existing)) return existing;
        const handle = this.managedCell(value).managedHandle;
        if (handle) this.managedValueHandles.set(object, handle);
        return handle;
      }
      default:
        return undefined;
    }
  }

  private *referencesInValue(
    value: Value,
    seen = new Set<object>(),
  ): IterableIterator<GuestHandle> {
    const packed = packedAggregate(value);
    if (packed) {
      if (packed.storage.handle) {
        yield packed.storage.handle;
      } else {
        const bytes = packed.storage.read(packed.offset, packed.layout.size);
        yield* storageReferences(
          packed.layout,
          new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength),
        );
      }
      return;
    }
    const keep = (handle: GuestHandle | undefined): GuestHandle[] =>
      handle && this.guestMemory.managedHeap.has(handle) ? [handle] : [];
    switch (value.kind) {
      case "pointer":
        yield* keep((value.value as Address).root.managedHandle);
        return;
      case "slice":
        yield* keep((value.value as SliceValue).storage.root.managedHandle);
        return;
      case "map": {
        const handle = this.mapHandles.get(value.value as object);
        yield* keep(handle);
        return;
      }
      case "channel": {
        const handle = this.channelHandles.get(value.value as object);
        yield* keep(handle);
        return;
      }
      case "function":
      case "dynamicFunction":
      case "method": {
        const handle = this.functionHandles.get(value.value as object);
        yield* keep(handle);
        if (value.kind === "method") {
          const method = value.value as { function: Value; receiver?: Value };
          yield* this.referencesInValue(method.function, seen);
          if (method.receiver) yield* this.referencesInValue(method.receiver, seen);
        }
        return;
      }
      case "string":
      case "bytes": {
        const storage = this.stringStorage.get(value.value as Uint8Array);
        yield* keep(storage?.handle);
        return;
      }
      case "interface":
        yield* this.referencesInValue(value.value as Value, seen);
        return;
      case "array":
        if (seen.has(value.value as object)) return;
        seen.add(value.value as object);
        for (const item of packedItems(value) ?? (value.value as Value[]))
          yield* this.referencesInValue(item, seen);
        return;
      case "struct":
        if (seen.has(value.value as object)) return;
        seen.add(value.value as object);
        for (const [, item] of packedFields(value) ?? (value.value as Map<string, Value>))
          yield* this.referencesInValue(item, seen);
        return;
      default:
        return;
    }
  }

  private storeFunction(value: Value): GuestHandle {
    const releaseConstruction = this.beginStorageConstruction();
    try {
      return this.createFunctionRecord(value);
    } finally {
      releaseConstruction();
    }
  }

  private createFunctionRecord(value: Value): GuestHandle {
    const fn =
      value.kind === "dynamicFunction"
        ? (value.value as { callback: FunctionValue }).callback
        : (value.value as FunctionValue);
    const identity = value.value as object;
    const existing = this.functionHandles.get(identity);
    if (existing && this.guestMemory.managedHeap.has(existing)) return existing;
    const registry = value.type.registry;
    const dynamicType = this.ownedType(
      registry.runtime({
        kind: Kind.Any,
        primitive: 0,
        named: emptyKey(),
        node: "",
      }),
    );
    const captures = fn.captures.map((address) =>
      this.ownedType(
        this.dynamicType(registry, {
          kind: Kind.Pointer,
          elem: dereference(address).type,
        }),
      ),
    );
    const size = captures.length * 24 + 32;
    const bytes = new Uint8Array(size);
    for (let index = 0; index < captures.length; index++) {
      const type = captures[index]!;
      bytes.set(
        this.encodePayload(
          { type, kind: "pointer", value: fn.captures[index] },
          this.storageLayout(type),
        ),
        index * 24,
      );
    }
    if (fn.receiver)
      bytes.set(
        this.encodePayload(
          { type: dynamicType, kind: "interface", value: fn.receiver },
          this.storageLayout(dynamicType),
        ),
        captures.length * 24,
      );
    const constants = fn.revision ? this.revisions.get(fn.revision)?.constants : undefined;
    if (constants) {
      const view = new DataView(bytes.buffer);
      view.setUint32(size - 8, constants.slot, true);
      view.setUint32(size - 4, constants.generation, true);
    }
    const handle = this.allocatePayload(
      {
        stride: size,
        references: [...captures.map((_, index) => index * 24), size - 8],
        dynamics: [captures.length * 24],
      },
      1,
      BigInt(STORAGE_COST.record_header + STORAGE_COST.reference) +
        BigInt(captures.length) * BigInt(STORAGE_COST.reference) +
        BigInt(fn.receiver ? STORAGE_COST.dynamic : 0),
      bytes,
    );
    this.functionsByHandle.set(`${handle.slot}:${handle.generation}`, {
      module: fn.module,
      function: fn.function,
      revision: fn.revision,
      kind: value.kind,
      captures,
      receiver: fn.receiver !== undefined,
      dynamicType,
    });
    this.functionHandles.set(identity, handle);
    return handle;
  }

  private loadFunction(handle: GuestHandle, type: RuntimeType): Value {
    const record = this.functionsByHandle.get(`${handle.slot}:${handle.generation}`);
    if (!record) invalid("function record is unavailable", "memory.handle");
    const heap = this.guestMemory.managedHeap;
    const captures = record.captures.map(
      (type, index) =>
        this.decodePayload(type, this.storageLayout(type), heap.read(handle, index * 24, 24))
          .value as Address,
    );
    const fn: FunctionValue = {
      module: record.module,
      function: record.function,
      revision: record.revision,
      captures,
    };
    if (record.receiver)
      fn.receiver = this.decodePayload(
        record.dynamicType,
        this.storageLayout(record.dynamicType),
        heap.read(handle, captures.length * 24, 24),
      ).value as Value;
    const payload = record.kind === "dynamicFunction" ? { callback: fn } : fn;
    this.functionHandles.set(payload, handle);
    return { type, kind: record.kind, value: payload };
  }

  private setLocal(frame: Frame, index: number, value: Value): void {
    if (index < 0 || index >= frame.locals.length) invalid("local index is invalid", frame.fn.id);
    const slot = frame.locals[index];
    if (slot) slot.write(this.coerceForStorage(value, frame.fn.localTypes[index]!));
    else if (frame.fn.cellLocals.has(index)) frame.locals[index] = this.managedCell(value);
    else if (
      !frame.localBank.write(index, this.coerceForStorage(value, frame.fn.localTypes[index]!))
    )
      invalid("local storage type mismatch", frame.fn.id);
  }

  private clearFrameSlot(frame: Frame, slot: number): void {
    frame.slotBank.clear(slot);
  }

  private mapIterators(frame: Frame): MapIterators {
    return (frame.mapIterators ??= []);
  }

  private reserveControl(bytes: bigint): GuestControlReservation {
    try {
      this.injectAllocationFault("reserve");
      return this.guestMemory.reserveControl(bytes);
    } catch (error) {
      if (!(error instanceof VMError) || error.code !== "collection_required") throw error;
      this.collectHeap(true);
      try {
        return this.guestMemory.reserveControl(bytes);
      } catch (retryError) {
        if (retryError instanceof VMError && retryError.code === "collection_required")
          throw new VMError("guest memory budget exceeded", "allocation_limit", "memory");
        throw retryError;
      }
    }
  }

  private reserveResident(bytes: bigint): { release(): void } {
    try {
      return this.guestMemory.managedHeap.reserveResident(bytes);
    } catch (error) {
      if (!(error instanceof VMError) || error.code !== "allocation_limit") throw error;
      this.collectHeap(true);
      return this.guestMemory.managedHeap.reserveResident(bytes);
    }
  }

  private setReturning(frame: Frame, values: readonly Value[]): void {
    this.releaseReturning(frame);
    const types = this.preparedFrameLayout(frame.fn).resultTypes;
    if (values.length > types.length) invalid("return count exceeds signature", frame.fn.id);
    // The result region belongs to this frame activation and stays rooted
    // through deferred calls. Only its payload is reset between activations.
    frame.returning = frame.resultBank;
    frame.returningCount = values.length;
    for (let index = 0; index < values.length; index++) {
      const value = this.coerceForStorage(values[index]!, types[index]!);
      if (!frame.resultBank.write(index, value)) invalid("return storage mismatch", frame.fn.id);
    }
  }

  private releaseReturning(frame: Frame): void {
    frame.resultBank.reset();
    delete frame.returning;
    delete frame.returningCount;
  }

  private releaseMapIterator(iterator: MapIteratorState): void {
    iterator.memory?.release();
    delete iterator.memory;
    iterator.resident?.release();
    delete iterator.resident;
  }

  private releaseMapIterators(frame: Frame): void {
    for (const iterator of frame.mapIterators ?? [])
      if (iterator) this.releaseMapIterator(iterator);
    frame.mapIterators?.splice(0);
  }

  private preparedFrameLayout(fn: PreparedFunction): PreparedFrameLayout {
    const cached = this.preparedFrameLayouts.get(fn);
    if (cached) return cached;
    const locals = fn.localTypes.map((type) => this.storageLayout(type));
    const slots = fn.slotTypes.map((type) => this.storageLayout(type));
    const resultTypes = fn.signature.results.map((type) => fn.module.registry.runtime(type));
    const results = resultTypes.map((type) => this.storageLayout(type));
    const logical =
      locals.reduce(
        (bytes, layout, index) =>
          bytes + (fn.cellLocals.has(index) ? 8n : FrameStorage.logicalByteLength([layout])),
        0n,
      ) +
      FrameStorage.logicalByteLength(slots) +
      FrameStorage.logicalByteLength(results);
    const types = [...fn.localTypes, ...fn.slotTypes, ...resultTypes];
    const layouts = [...locals, ...slots, ...results];
    const prepared = {
      scalarOperations: prepareScalarOperations(fn, prepareScalarStorage(types).offsets),
      locals,
      slots,
      results,
      resultTypes,
      logical,
      types,
      layouts,
      bytes: FrameStorage.byteLength(types, layouts),
    } satisfies PreparedFrameLayout;
    this.preparedFrameLayouts.set(fn, prepared);
    return prepared;
  }

  private acquireFrameStorage(fn: PreparedFunction): ReusableFrameStorage | undefined {
    const bucket = this.frameCacheByFunction.get(fn);
    const storage = bucket?.pop();
    if (!storage) return undefined;
    if (bucket?.length === 0) this.frameCacheByFunction.delete(fn);
    const index = storage.cacheIndex;
    const last = this.frameCache.pop()!;
    if (last !== storage) {
      this.frameCache[index] = last;
      last.cacheIndex = index;
    }
    this.frameCacheBytes -= storage.bytes;
    return storage;
  }

  private recycleFrame(frame: Frame): void {
    this.releaseReturning(frame);
    this.releaseMapIterators(frame);
    for (const deferred of frame.defers ?? []) {
      if ("head" in deferred) this.releaseDeferGroup(deferred);
      else deferred.memory.release();
    }
    frame.defers?.splice(0);
    frame.memory.release();
    frame.inputScratch.length = 0;
    frame.locals.length = 0;
    frame.upvalues.length = 0;
    frame.localBank.reset();
    frame.slotBank.reset();
    const limit = this.options.limits?.maxFrameCacheBytes ?? 8 * 1024 * 1024;
    const bytes = frame.storageBytes;
    if (this.closing || this.closed || bytes > limit || this.frameCacheBytes + bytes > limit) {
      frame.resident.release();
      return;
    }
    const storage: ReusableFrameStorage = {
      fn: frame.fn,
      locals: frame.locals,
      upvalues: frame.upvalues,
      localBank: frame.localBank,
      slotBank: frame.slotBank,
      resultBank: frame.resultBank,
      inputScratch: frame.inputScratch,
      integerScratch: frame.integerScratch,
      byteScratch: frame.byteScratch,
      complexScratch: frame.complexScratch,
      scratchCapacity: frame.scratchCapacity,
      bytes,
      resident: frame.resident,
      cacheIndex: this.frameCache.length,
    };
    this.frameCache.push(storage);
    let bucket = this.frameCacheByFunction.get(frame.fn);
    if (!bucket) this.frameCacheByFunction.set(frame.fn, (bucket = []));
    bucket.push(storage);
    this.frameCacheBytes += bytes;
  }

  private createFrame(
    fn: PreparedFunction,
    revision: Revision,
    arguments_: Value[] | FrameArguments,
    captures: Address[],
    returnOutputs: readonly number[],
    deferred: boolean,
  ): Frame {
    const releaseConstruction = this.beginStorageConstruction();
    try {
      return this.createFrameInternal(fn, revision, arguments_, captures, returnOutputs, deferred);
    } finally {
      releaseConstruction();
    }
  }

  private createFrameInternal(
    fn: PreparedFunction,
    revision: Revision,
    arguments_: Value[] | FrameArguments,
    captures: Address[],
    returnOutputs: readonly number[],
    deferred: boolean,
  ): Frame {
    const source = Array.isArray(arguments_) ? undefined : arguments_;
    const argumentCount = source
      ? source.operands.length - (source.start ?? 0)
      : (arguments_ as Value[]).length;
    if (argumentCount !== fn.signature.params.length)
      throw new VMError("call argument count mismatch", "invalid_call", fn.id);
    if (captures.length !== fn.upvalueTypes.length)
      throw new VMError("closure capture count mismatch", "invalid_call", fn.id);
    const profileKey = this.options.profile ? `${fn.module.path}.${fn.id}` : "";
    const prepared = this.preparedFrameLayout(fn);
    const guestFrameBytes = BigInt(STORAGE_COST.frame_header) + prepared.logical;
    const reservation = this.reserveControl(guestFrameBytes);
    const storage = this.acquireFrameStorage(fn);
    const storageBytes =
      storage?.bytes ??
      FRAME_CACHE_ENTRY_BYTES +
        prepared.bytes +
        (fn.localTypes.length + fn.upvalueTypes.length + fn.maxInputArity) *
          FRAME_CACHE_VALUE_BYTES +
        6 * Uint32Array.BYTES_PER_ELEMENT +
        4 +
        6 * Float64Array.BYTES_PER_ELEMENT;
    let resident;
    try {
      resident = storage?.resident ?? this.reserveResident(BigInt(storageBytes));
    } catch (error) {
      reservation.abort();
      throw error;
    }
    let localBank: FrameStorage | undefined;
    let slotBank: FrameStorage | undefined;
    let resultBank: FrameStorage | undefined;
    try {
      const locals: (Cell | undefined)[] = storage?.locals ?? new Array(fn.localTypes.length);
      const upvalues = storage?.upvalues ?? new Array<Address>(captures.length);
      if (storage) {
        localBank = storage.localBank;
        slotBank = storage.slotBank;
        resultBank = storage.resultBank;
      } else {
        const bank = new FrameStorage(prepared.types, this.storageOwner, prepared.layouts);
        localBank = new FrameStorage(fn.localTypes, this.storageOwner, undefined, {
          bank,
          start: 0,
        });
        slotBank = new FrameStorage(fn.slotTypes, this.storageOwner, undefined, {
          bank,
          start: fn.localTypes.length,
        });
        resultBank = new FrameStorage(prepared.resultTypes, this.storageOwner, undefined, {
          bank,
          start: fn.localTypes.length + fn.slotTypes.length,
        });
      }
      for (let index = 0; index < fn.localTypes.length; index++) {
        locals[index] = undefined;
        if (index >= argumentCount && !fn.cellLocals.has(index)) localBank.initializeZero(index);
      }
      for (let index = 0; index < argumentCount; index++) {
        const operand = source?.operands[index + (source.start ?? 0)];
        const receiver = index === 0 ? source?.receiver : undefined;
        const sourceBank =
          source && operand && !receiver ? this.operandBank(source.frame, operand) : undefined;
        if (!fn.cellLocals.has(index) && sourceBank) {
          if (source?.copies?.[index]) {
            localBank.copyPreparedFrom(index, sourceBank, operand![1]);
            continue;
          }
          if (localBank.copyFrom(index, sourceBank, operand![1])) continue;
        }
        const argument =
          receiver ??
          (source && operand
            ? this.readOperand(source.frame, operand)
            : (arguments_ as Value[])[index]!);
        const value = this.coerceForStorage(argument, fn.localTypes[index]!);
        if (fn.cellLocals.has(index)) locals[index] = this.managedCell(value);
        else if (!localBank.write(index, value)) invalid("frame argument storage mismatch", fn.id);
      }
      for (let index = 0; index < captures.length; index++) upvalues[index] = captures[index]!;
      const memory = reservation.commit();
      const frame: Frame = {
        fn,
        scalarOperations: prepared.scalarOperations,
        revision,
        profileKey,
        locals,
        localBank,
        upvalues,
        slotBank,
        resultBank,
        inputScratch: storage?.inputScratch ?? [],
        integerScratch: storage?.integerScratch ?? new Uint32Array(6),
        byteScratch: storage?.byteScratch ?? new Uint8Array(4),
        complexScratch: storage?.complexScratch ?? new Float64Array(6),
        returnOutputs,
        pc: 0,
        recovered: false,
        deferred,
        memory,
        resident,
        storageBytes,
        scratchCapacity: Math.max(storage?.scratchCapacity ?? 0, fn.maxInputArity),
      };
      return frame;
    } catch (error) {
      localBank?.reset();
      slotBank?.reset();
      resultBank?.reset();
      reservation.abort();
      resident.release();
      throw error;
    }
  }

  private pushFrame(task: Task, frame: Frame): void {
    if (task.frames.length >= (this.options.limits?.maxFrames ?? 512)) {
      this.recycleFrame(frame);
      throw new VMError("frame limit exceeded", "frame_limit", frame.fn.id);
    }
    task.frames.push(frame);
    if (frame.profileKey) {
      const profile = this.functionProfile.get(frame.profileKey) ?? {
        calls: 0n,
        steps: 0n,
        nanos: 0n,
      };
      profile.calls++;
      this.functionProfile.set(frame.profileKey, profile);
    }
  }

  private checkSequence(length: number, path: string): void {
    if (!Number.isSafeInteger(length) || length < 0 || length > 0xffff_ffff)
      throw new VMError("sequence length exceeds representation range", "allocation_limit", path);
  }

  pump(budget: number): VMPumpState {
    if (this.closed) return this.pumpState(false);
    for (const [id, pending] of this.pendingHost)
      if (pending.reply) this.processHostReply(id, pending);
    this.fireTimers();
    if (this.paused) return this.pumpState(false);
    let remaining = Math.max(0, Math.floor(budget));
    while (remaining > 0 && this.runnableHead < this.runnable.length) {
      const id = this.runnable[this.runnableHead++]!;
      const task = this.tasks.get(id);
      if (!task || task.state !== "runnable") continue;
      let executed = 0;
      while (
        remaining > 0 &&
        executed < TASK_INSTRUCTION_QUANTUM &&
        task.state === "runnable" &&
        !this.paused
      ) {
        const fastFrame = task.frames[task.frames.length - 1];
        const fastCost =
          (fastFrame?.scalarOperations[fastFrame.pc * ScalarField.Width + ScalarField.Cost] ??
            0) >>> 0;
        if (
          fastFrame &&
          !fastFrame.returning &&
          fastCost > 0 &&
          this.stepsOverflow === undefined &&
          !this.options.profile &&
          !this.profileTiming &&
          !this.debugConfigured &&
          this.debugStepTask === undefined &&
          !task.chargedInstructionSteps
        ) {
          const grant = Math.min(
            remaining,
            TASK_INSTRUCTION_QUANTUM - executed,
            (this.maxStepsNumber ?? Number.MAX_SAFE_INTEGER) - this.steps,
          );
          const fastSteps = this.executeScalarRegion(fastFrame, grant);
          if (fastSteps) {
            this.steps += fastSteps;
            remaining -= fastSteps;
            executed += fastSteps;
            this.allocationRoots.length = 0;
            continue;
          }
        }
        if (!task.chargedInstructionSteps && this.shouldStopBeforeInstruction(task)) break;
        const beforeSteps = this.steps;
        const beforeOverflow = this.stepsOverflow;
        let counted = false;
        try {
          const frame = task.frames[task.frames.length - 1];
          const profileKey = frame?.profileKey ?? "";
          const profileStarted = this.profileTiming && profileKey ? performance.now() : 0;
          try {
            counted = this.step(task);
          } finally {
            if (this.profileTiming && profileKey) {
              const profile = this.functionProfile.get(profileKey)!;
              profile.nanos += BigInt(
                Math.max(0, Math.floor((performance.now() - profileStarted) * 1_000_000)),
              );
            }
          }
        } catch (error) {
          counted = this.steps !== beforeSteps || this.stepsOverflow !== beforeOverflow;
          const runtimeError = toVMError(error);
          if (
            (runtimeError.code === "panic" || runtimeError.code === "integer_divide") &&
            task.frames.length
          ) {
            const frame = task.frames[task.frames.length - 1]!;
            const value = stringValue(
              frame.fn.module.registry,
              textEncoder.encode(runtimeError.message),
            );
            const registry = frame.revision.program.module("goimpl/runtime")?.registry;
            if (
              runtimeError.code === "integer_divide" &&
              registry?.hasNamed("goimpl/runtime", "errorString")
            ) {
              value.type = registry.runtime({
                kind: Kind.Named,
                primitive: 0,
                named: { module_path: "goimpl/runtime", decl_id: "errorString" },
                node: "",
              });
            }
            frame.panic = this.managedCell(value);
            this.setReturning(frame, []);
          } else {
            this.failTask(task, runtimeError);
          }
        }
        if (counted) {
          remaining--;
          executed++;
        }
        if (this.debugStepTask === id && this.tasks.has(id) && counted) {
          const frames = this.debugStack(task);
          const current = task.frames.at(-1);
          if (
            current &&
            !current.returning &&
            frames.length <= this.debugStepDepth &&
            (this.debugStepInstruction ||
              !current.revision.debugFunctions ||
              this.stopLocations(current))
          ) {
            this.debugStepTask = undefined;
            this.stopForDebugging("step", task);
          }
        }
        this.allocationRoots.length = 0;
      }
      if (task.state === "runnable") this.runnable.push(id);
      if (this.paused) break;
    }
    if (this.runnableHead) {
      this.runnable.splice(0, this.runnableHead);
      this.runnableHead = 0;
    }
    if (this.closing && this.tasks.size === 0 && this.pendingHost.size === 0) {
      this.finishClose();
    }
    return this.pumpState(this.runnable.length > 0);
  }

  private stopLocations(frame: Frame): DebugLocation[] | undefined {
    const info = frame.revision.debugFunctions?.get(`${frame.fn.module.path}\0${frame.fn.id}`);
    const points = info?.locations.get(frame.pc);
    if (!info || !points) return undefined;
    const site = info.inline.get(frame.pc);
    if (!site || site !== info.inline.get(frame.pc - 1)) return points;
    const previous = info.locations.get(frame.pc - 1);
    if (
      previous?.length === points.length &&
      points.every((point, i) => {
        const prev = previous[i]!;
        return (
          point.module === prev.module &&
          point.file === prev.file &&
          point.line === prev.line &&
          point.column === prev.column
        );
      })
    )
      return undefined;
    return points;
  }

  private shouldStopBeforeInstruction(task: Task): boolean {
    if (!this.debugConfigured || !task.frames.length) return false;
    const current = task.frames[task.frames.length - 1]!;
    if (current.returning || current.pc >= current.fn.instructions.length) return false;
    if (!current.revision.debugFunctions) return false;
    const key = `${task.id}:${current.fn.module.path}:${current.fn.id}:${current.pc}`;
    if (this.debugIgnoreBreakpoint === key) {
      this.debugIgnoreBreakpoint = "";
      return false;
    }
    const locations = this.stopLocations(current);
    if (
      !locations?.some((location) =>
        this.debugBreakpoints.has(
          `${location.module ?? current.fn.module.path}\0${location.file}\0${location.line}`,
        ),
      )
    )
      return false;
    this.debugIgnoreBreakpoint = key;
    this.stopForDebugging("breakpoint", task);
    return true;
  }

  private stopForDebugging(reason: DebugEvent["reason"], task: Task): void {
    this.paused = true;
    this.epoch++;
    this.debugFrames.clear();
    this.debugVariables.clear();
    this.debugEventsQueue.push({
      event: "stopped",
      body: { reason, threadId: task.id, allThreadsStopped: true },
    });
  }

  private pumpState(running: boolean): VMPumpState {
    let delay: number | undefined;
    const now = BigInt(Math.floor(performance.now() * 1_000_000));
    for (const timer of this.timers.values()) {
      delay = Math.min(delay ?? Infinity, Math.max(0, Number(timer.deadline - now) / 1_000_000));
    }
    const state: VMPumpState = {
      running,
      ready: this.ready,
      closed: this.closed,
      executions: [...this.executions.values()].map((execution) => {
        const status: VMPumpState["executions"][number] = {
          id: execution.id,
          state: execution.state,
          settled: execution.settled,
        };
        if (execution.scopeError) status.scopeError = execution.scopeError.message;
        return status;
      }),
    };
    if (delay !== undefined) state.delay = delay;
    if (this.initializationError) state.error = this.initializationError.message;
    return state;
  }

  private step(task: Task): boolean {
    if (!task.frames.length) {
      this.completeTask(task, []);
      return false;
    }
    const frame = task.frames[task.frames.length - 1]!;
    if (frame.returning) {
      this.finishFrame(task, frame);
      return false;
    }
    if (frame.pc >= frame.fn.instructions.length) {
      this.setReturning(frame, this.namedResults(frame));
      this.finishFrame(task, frame);
      return false;
    }
    if (
      this.maxSteps !== undefined &&
      (this.maxStepsNumber !== undefined
        ? this.steps >= this.maxStepsNumber
        : (this.stepsOverflow ?? BigInt(this.steps)) >= this.maxSteps)
    )
      throw new VMError("step limit exceeded", "step_limit", "execution");
    frame.rootPC = frame.pc;
    const instruction = frame.fn.instructions[frame.pc]!;
    if (this.stepsOverflow !== undefined) this.stepsOverflow++;
    else if (this.steps === Number.MAX_SAFE_INTEGER) this.stepsOverflow = BigInt(this.steps) + 1n;
    else this.steps++;
    if (frame.profileKey) {
      const profile = this.functionProfile.get(frame.profileKey);
      if (profile) profile.steps++;
    }
    const charged = (task.chargedInstructionSteps ?? 0) + 1;
    if (charged < instruction.logicalCost) {
      task.chargedInstructionSteps = charged;
      return true;
    }
    delete task.chargedInstructionSteps;
    const instructionPC = frame.pc++;
    if (frame.profileKey) {
      const name = instruction.extension?.key ?? instruction.name;
      this.opcodeProfile.set(name, (this.opcodeProfile.get(name) ?? 0n) + 1n);
      this.profileDispatches++;
    }
    for (const slot of instruction.operands.releaseBefore) this.clearFrameSlot(frame, slot);
    try {
      this.execute(task, frame, instruction);
    } finally {
      frame.inputScratch.length = 0;
      if (task.state === "runnable" && task.frames[task.frames.length - 1] === frame)
        delete frame.rootPC;
    }
    // A suspended instruction may rewind its PC to retry after wakeup. Its
    // inputs remain live until that instruction actually completes.
    if (task.state !== "blocked" || frame.pc !== instructionPC)
      for (const slot of instruction.operands.release) this.clearFrameSlot(frame, slot);
    return true;
  }

  private executeScalarRegion(frame: Frame, allowance: number): number {
    const operations = frame.scalarOperations;
    const bank = frame.localBank.root;
    const { integerLow: low, integerHigh: high, numbers, bools, initialized } = bank;
    const constants = frame.fn.module.constants;
    const bits = frame.fn.module.constantIntegerBits;
    const scratch = frame.integerScratch;
    let pc = frame.pc;
    let steps = 0;
    for (let count = 0; count < 64; count++) {
      const at = pc * ScalarField.Width;
      const kernel = operations[at + ScalarField.Kernel] ?? ScalarKernel.Boundary;
      if (kernel === ScalarKernel.Boundary) break;
      const cost = operations[at + ScalarField.Cost]! >>> 0;
      if (cost > allowance - steps) break;
      const primitive = operations[at + ScalarField.Primitive]!;
      const operator = operations[at + ScalarField.Operator]!;
      const left = operations[at + ScalarField.Left]!;
      const right = operations[at + ScalarField.Right]!;
      const output = operations[at + ScalarField.Output]!;
      let next = pc + 1;
      switch (kernel) {
        case ScalarKernel.Query: {
          const condition = frame.revision.queries[left]!;
          bools[output] = Number(condition);
          const branchCost = operations[at + ScalarField.BranchCost]! >>> 0;
          if (branchCost > 0 && count < 63 && cost + branchCost <= allowance - steps) {
            next =
              condition !== Boolean(operations[at + ScalarField.Negate])
                ? operations[at + ScalarField.Target]!
                : pc + 2;
            steps += branchCost;
            count++;
          }
          break;
        }
        case ScalarKernel.Instruction: {
          const instruction = frame.fn.instructions[pc]!;
          for (const slot of instruction.operands.releaseBefore) this.clearFrameSlot(frame, slot);
          frame.pc = next;
          this.executeScalar(frame, instruction);
          for (const slot of instruction.operands.release) this.clearFrameSlot(frame, slot);
          next = frame.pc;
          break;
        }
        case ScalarKernel.Zero:
          if (isIntegerPrimitive(primitive)) low[output] = high[output] = 0;
          else if (primitive === PrimitiveKind.PrimitiveBool) bools[output] = 0;
          else numbers[output] = 0;
          break;
        case ScalarKernel.CopyInteger:
        case ScalarKernel.UnaryInteger:
        case ScalarKernel.BinaryInteger:
        case ScalarKernel.CompareInteger: {
          const a = left < 0 ? bits[~left * 2]! : low[left]!;
          const ah = left < 0 ? bits[~left * 2 + 1]! : high[left]!;
          if (kernel === ScalarKernel.CopyInteger) {
            scratch[4] = a;
            scratch[5] = ah;
            normalizeIntegerBits(primitive, scratch, 4);
          } else if (kernel === ScalarKernel.UnaryInteger)
            unaryIntegerBits(operator, primitive, a, ah, scratch, 4);
          else {
            const b = right < 0 ? bits[~right * 2]! : low[right]!;
            const bh = right < 0 ? bits[~right * 2 + 1]! : high[right]!;
            if (kernel === ScalarKernel.CompareInteger) {
              const condition = compareIntegerBits(operator, primitive, a, ah, b, bh);
              bools[output] = Number(condition);
              const branchCost = operations[at + ScalarField.BranchCost]! >>> 0;
              if (branchCost > 0 && count < 63 && cost + branchCost <= allowance - steps) {
                next =
                  condition !== Boolean(operations[at + ScalarField.Negate])
                    ? operations[at + ScalarField.Target]!
                    : pc + 2;
                steps += branchCost;
                count++;
              }
              break;
            }
            binaryIntegerBits(operator, primitive, a, ah, b, bh, scratch, 4);
          }
          low[output] = scratch[4]!;
          high[output] = scratch[5]!;
          break;
        }
        case ScalarKernel.CopyFloat:
        case ScalarKernel.UnaryFloat:
        case ScalarKernel.BinaryFloat:
        case ScalarKernel.CompareFloat: {
          const a = left < 0 ? (constants[~left]!.value as number) : numbers[left]!;
          let result: ScalarValue = a;
          if (kernel === ScalarKernel.UnaryFloat) result = unaryScalar(operator, primitive, a);
          else if (kernel !== ScalarKernel.CopyFloat) {
            const b = right < 0 ? (constants[~right]!.value as number) : numbers[right]!;
            result = binaryScalar(operator, primitive, a, b);
          }
          if (kernel === ScalarKernel.CompareFloat) bools[output] = Number(result);
          else
            numbers[output] =
              primitive === PrimitiveKind.PrimitiveFloat32
                ? Math.fround(result as number)
                : (result as number);
          break;
        }
        case ScalarKernel.CopyBool:
        case ScalarKernel.UnaryBool:
        case ScalarKernel.BinaryBool: {
          const a = left < 0 ? (constants[~left]!.value as boolean) : bools[left] !== 0;
          const result =
            kernel === ScalarKernel.CopyBool
              ? a
              : kernel === ScalarKernel.UnaryBool
                ? unaryScalar(operator, primitive, a)
                : binaryScalar(
                    operator,
                    primitive,
                    a,
                    right < 0 ? (constants[~right]!.value as boolean) : bools[right] !== 0,
                  );
          bools[output] = Number(result);
          break;
        }
        case ScalarKernel.Branch: {
          const condition = left < 0 ? (constants[~left]!.value as boolean) : bools[left] !== 0;
          if (condition !== Boolean(operations[at + ScalarField.Negate]))
            next = operations[at + ScalarField.Target]!;
          break;
        }
        case ScalarKernel.Jump:
          next = operations[at + ScalarField.Target]!;
          break;
      }
      if (
        kernel !== ScalarKernel.Instruction &&
        kernel !== ScalarKernel.Branch &&
        kernel !== ScalarKernel.Jump
      )
        initialized[operations[at + ScalarField.OutputSlot]!] = 1;
      pc = next;
      steps += cost;
    }
    frame.pc = pc;
    return steps;
  }

  private executeScalar(frame: Frame, instruction: PreparedInstruction): void {
    const primitive = instruction.scalarPrimitive;
    const operator = instruction.operatorCode!;
    const output = instruction.scalarOutput ?? instruction.output0!;
    const input0 = instruction.scalarInput0 ?? instruction.input0!;
    const input1 = instruction.scalarInput1 ?? instruction.input1!;
    switch (instruction.opcode) {
      case Opcode.zero:
        if (isIntegerPrimitive(primitive)) this.writeIntegerOutput(frame, output, 0, 0);
        else
          this.writeScalarOutput(
            frame,
            output,
            primitive === PrimitiveKind.PrimitiveBool ? false : 0,
          );
        return;
      case Opcode.convert: {
        const target = instruction.type!.registry.underlying(instruction.type!).ref.primitive;
        if (isIntegerPrimitive(primitive) && isIntegerPrimitive(target)) {
          this.integerOperandBitsAt(frame, input0[0], input0[1], 0);
          normalizeIntegerBits(target, frame.integerScratch, 0);
          this.writeIntegerOutput(
            frame,
            output,
            frame.integerScratch[0]!,
            frame.integerScratch[1]!,
          );
        } else {
          const value = this.scalarOperandAt(frame, input0[0], input0[1]);
          this.writeScalarOutput(
            frame,
            output,
            target === PrimitiveKind.PrimitiveBool
              ? value
              : target === PrimitiveKind.PrimitiveFloat32
                ? Math.fround(Number(value))
                : Number(value),
          );
        }
        return;
      }
      case Opcode.unary:
        if (isIntegerPrimitive(primitive)) {
          this.integerOperandBitsAt(frame, input0[0], input0[1], 0);
          unaryIntegerBits(
            operator,
            primitive,
            frame.integerScratch[0]!,
            frame.integerScratch[1]!,
            frame.integerScratch,
            4,
          );
          this.writeIntegerOutput(
            frame,
            output,
            frame.integerScratch[4]!,
            frame.integerScratch[5]!,
          );
        } else
          this.writeScalarOutput(
            frame,
            output,
            unaryScalar(operator, primitive!, this.scalarOperandAt(frame, input0[0], input0[1])),
          );
        return;
      case Opcode.binary:
        if (isIntegerPrimitive(primitive)) {
          this.integerOperandBitsAt(frame, input0[0], input0[1], 0);
          this.integerOperandBitsAt(frame, input1[0], input1[1], 2);
          if (operator >= OperatorCode.Equal && operator <= OperatorCode.GreaterEqual) {
            const condition = compareIntegerBits(
              operator,
              primitive,
              frame.integerScratch[0]!,
              frame.integerScratch[1]!,
              frame.integerScratch[2]!,
              frame.integerScratch[3]!,
            );
            this.writeScalarOutput(frame, output, condition);
          } else {
            binaryIntegerBits(
              operator,
              primitive,
              frame.integerScratch[0]!,
              frame.integerScratch[1]!,
              frame.integerScratch[2]!,
              frame.integerScratch[3]!,
              frame.integerScratch,
              4,
            );
            this.writeIntegerOutput(
              frame,
              output,
              frame.integerScratch[4]!,
              frame.integerScratch[5]!,
            );
          }
        } else
          this.writeScalarOutput(
            frame,
            output,
            binaryScalar(
              operator,
              primitive!,
              this.scalarOperandAt(frame, input0[0], input0[1]),
              this.scalarOperandAt(frame, input1[0], input1[1]),
            ),
          );
        return;
      case Opcode.load_local: {
        const local = instruction.local ?? instruction.input0![1];
        if (isIntegerPrimitive(primitive)) {
          if (!frame.localBank.readIntegerBits(local, frame.integerScratch, 0))
            invalid("local integer storage mismatch", frame.fn.id);
          this.writeIntegerOutput(
            frame,
            output,
            frame.integerScratch[0]!,
            frame.integerScratch[1]!,
          );
        } else this.writeScalarOutput(frame, output, frame.localBank.readScalar(local)!);
        return;
      }
      case Opcode.store_local: {
        const local = instruction.local ?? instruction.input0![1];
        if (isIntegerPrimitive(primitive)) {
          this.integerOperandBitsAt(frame, input0[0], input0[1], 0);
          if (
            !frame.localBank.writeIntegerBits(
              local,
              frame.integerScratch[0]!,
              frame.integerScratch[1]!,
            )
          )
            invalid("local integer storage mismatch", frame.fn.id);
        } else if (
          !frame.localBank.writeScalar(local, this.scalarOperandAt(frame, input0[0], input0[1]))
        )
          invalid("local scalar storage mismatch", frame.fn.id);
        return;
      }
      case Opcode.jump:
        frame.pc = instruction.target!;
        return;
      case Opcode.jump_if: {
        const condition = this.scalarOperandAt(frame, input0[0], input0[1]);
        if (condition !== Boolean(instruction.negate)) frame.pc = instruction.target!;
        return;
      }
      default:
        invalid("invalid private scalar opcode", instruction.name);
    }
  }

  private executeComplex(frame: Frame, instruction: PreparedInstruction): boolean {
    const access = instruction.complexAccess!;
    const scratch = frame.complexScratch;
    const read = (operand: readonly [number, number], primitive: number, offset: number): void => {
      if (
        primitive === PrimitiveKind.PrimitiveComplex64 ||
        primitive === PrimitiveKind.PrimitiveComplex128
      ) {
        const bank = this.operandBank(frame, operand);
        if (bank?.readComplex(operand[1], scratch, offset)) return;
        const value = this.readOperand(frame, operand).value as { real: number; imag: number };
        scratch[offset] = value.real;
        scratch[offset + 1] = value.imag;
      } else {
        scratch[offset] = Number(this.scalarOperand(frame, operand));
        scratch[offset + 1] = 0;
      }
    };
    let real = 0,
      imag = 0;
    let scalar: number | boolean | undefined;
    if (instruction.opcode !== Opcode.zero) {
      read(instruction.input0!, access.left, 0);
      real = scratch[0]!;
      imag = scratch[1]!;
      if (instruction.opcode === Opcode.unary) {
        if (instruction.operatorCode === UnaryOperatorCode.Minus) {
          real = -real;
          imag = -imag;
        } else if (instruction.operatorCode === UnaryOperatorCode.Real) scalar = real;
        else if (instruction.operatorCode === UnaryOperatorCode.Imag) scalar = imag;
        else if (instruction.operatorCode !== UnaryOperatorCode.Plus) return false;
      } else if (instruction.opcode === Opcode.binary) {
        read(instruction.input1!, access.right, 2);
        const rightReal = scratch[2]!,
          rightImag = scratch[3]!;
        switch (instruction.operatorCode) {
          case OperatorCode.Complex:
            imag = rightReal;
            break;
          case OperatorCode.Add:
            real += rightReal;
            imag += rightImag;
            break;
          case OperatorCode.Subtract:
            real -= rightReal;
            imag -= rightImag;
            break;
          case OperatorCode.Multiply:
            real = scratch[0]! * rightReal - scratch[1]! * rightImag;
            imag = scratch[0]! * rightImag + scratch[1]! * rightReal;
            break;
          case OperatorCode.Divide:
            complexDivide(real, imag, rightReal, rightImag, scratch, 4);
            real = scratch[4]!;
            imag = scratch[5]!;
            break;
          case OperatorCode.Equal:
            scalar = real === rightReal && imag === rightImag;
            break;
          case OperatorCode.NotEqual:
            scalar = real !== rightReal || imag !== rightImag;
            break;
          default:
            return false;
        }
      }
    }
    const output = instruction.output0!;
    if (scalar !== undefined) {
      this.writeScalarOutput(frame, output, scalar);
      return true;
    }
    const local = output & ~LOCAL_OUTPUT;
    if ((output & LOCAL_OUTPUT) !== 0 && (frame.locals[local] || frame.fn.cellLocals.has(local)))
      return false;
    if (access.result === PrimitiveKind.PrimitiveComplex64) {
      real = Math.fround(real);
      imag = Math.fround(imag);
    }
    return (output & LOCAL_OUTPUT) !== 0
      ? frame.localBank.writeComplex(local, real, imag)
      : frame.slotBank.writeComplex(output, real, imag);
  }

  private execute(task: Task, frame: Frame, instruction: PreparedInstruction): void {
    if (instruction.complexAccess && this.executeComplex(frame, instruction)) return;
    const address = instruction.sliceAddress;
    if (address && !frame.locals[address.local] && !frame.locals[address.index]) {
      const target = instruction.output0!;
      const destination = this.outputBank(frame, target);
      if (destination && frame.localBank.readIntegerBits(address.index, frame.integerScratch, 0)) {
        const low = frame.integerScratch[0]!,
          high = frame.integerScratch[1]!;
        if (high > 0x1fffff) fail("slice index out of range", "address", "panic");
        if (
          frame.localBank.writeSliceAddress(
            address.local,
            high * 0x100000000 + low,
            address.stride,
            destination,
            target & ~LOCAL_OUTPUT,
          )
        )
          return;
      }
    }
    if (instruction.elementAccess || instruction.indirectAccess) {
      const source = this.operandBank(frame, instruction.input0!);
      if (source) {
        const access = instruction.elementAccess ?? instruction.indirectAccess!;
        if (instruction.opcode === Opcode.store_indirect) {
          let scalar = 0;
          if (isIntegerPrimitive(access.primitive))
            this.integerOperandBits(frame, instruction.input1!, 0);
          else scalar = Number(this.scalarOperand(frame, instruction.input1!));
          if (
            source.writePointer(
              instruction.input0![1],
              access.primitive,
              access.width,
              frame.integerScratch[0]!,
              frame.integerScratch[1]!,
              scalar,
            )
          )
            return;
        } else {
          const target = instruction.output0!;
          const destination = this.outputBank(frame, target);
          if (destination) {
            if (instruction.elementAccess) {
              this.integerOperandBits(frame, instruction.input1!, 0);
              const low = frame.integerScratch[0]!,
                high = frame.integerScratch[1]!;
              if (high > 0x1fffff) fail("index out of range", "index", "panic");
              if (
                source.readElement(
                  instruction.input0![1],
                  high * 0x100000000 + low,
                  access.primitive,
                  access.width,
                  destination,
                  target & ~LOCAL_OUTPUT,
                )
              )
                return;
            } else if (
              source.readPointer(
                instruction.input0![1],
                access.primitive,
                access.width,
                destination,
                target & ~LOCAL_OUTPUT,
              )
            )
              return;
          }
        }
      }
    }
    if (
      instruction.opcode === Opcode.store_local &&
      (!instruction.rebind || !frame.fn.cellLocals.has(instruction.local!))
    ) {
      const source = this.operandBank(frame, instruction.input0!);
      const cell = frame.locals[instruction.local!];
      if (
        source &&
        (cell?.managedLocation
          ? source.storeManaged(instruction.input0![1], cell.managedLocation)
          : !frame.fn.cellLocals.has(instruction.local!) &&
            frame.localBank.copyFrom(instruction.local!, source, instruction.input0![1]))
      )
        return;
    }
    if (
      instruction.opcode === Opcode.load_local ||
      instruction.opcode === Opcode.load_global ||
      instruction.opcode === Opcode.load_upvalue
    ) {
      const target = instruction.output0!;
      const local = target & ~LOCAL_OUTPUT;
      const destination = this.outputBank(frame, target);
      if (destination) {
        let location: AddressLocation | undefined;
        if (instruction.opcode === Opcode.load_local) {
          const source = instruction.local!;
          const kind = frame.fn.localTypes[source]!.registry.underlying(
            frame.fn.localTypes[source]!,
          ).ref.kind;
          const copyValue =
            (target & LOCAL_OUTPUT) !== 0 || (kind !== Kind.Array && kind !== Kind.Struct);
          if (copyValue) location = frame.locals[source]?.managedLocation;
          if (
            !frame.locals[source] &&
            !frame.fn.cellLocals.has(source) &&
            copyValue &&
            destination.copyFrom(local, frame.localBank, source)
          )
            return;
        } else if (instruction.opcode === Opcode.load_global) {
          const global = frame.fn.module.globals[instruction.global!]!;
          location = global.managedLocation;
          if (instruction.stableGlobal && frame.revision.initialized.has(frame.fn.module.path)) {
            if (
              location &&
              location.layout.size <= 48 &&
              location.layout.kind !== Kind.Array &&
              location.layout.kind !== Kind.Struct &&
              !location.layout.dynamics.length
            ) {
              let bytes = this.stableGlobalHeaders.get(global);
              if (!bytes) {
                bytes = new Uint8Array(location.layout.size);
                this.guestMemory.managedHeap.readInto(location.handle, location.offset, bytes);
                this.stableGlobalHeaders.set(global, bytes);
              }
              if (destination.loadSnapshot(local, bytes)) return;
            }
          }
        } else {
          const address = frame.upvalues[instruction.upvalue!]!;
          location =
            address.location ??
            (address.path.length === 0 ? address.root.managedLocation : undefined);
        }
        if (location && destination.loadManaged(local, location)) return;
      }
    }
    if (instruction.opcode === Opcode.store_global || instruction.opcode === Opcode.store_upvalue) {
      const source = this.operandBank(frame, instruction.input0!);
      const address =
        instruction.opcode === Opcode.store_upvalue
          ? frame.upvalues[instruction.upvalue!]
          : undefined;
      const location = address
        ? (address.location ??
          (address.path.length === 0 ? address.root.managedLocation : undefined))
        : frame.fn.module.globals[instruction.global!]!.managedLocation;
      if (source && location && source.storeManaged(instruction.input0![1], location)) return;
    }
    if (instruction.stringAccess !== undefined) {
      const [kind, slot] = instruction.input0!;
      const bank =
        kind === 0
          ? frame.slotBank
          : kind === 2 && !frame.locals[slot] && !frame.fn.cellLocals.has(slot)
            ? frame.localBank
            : undefined;
      if (bank) {
        this.integerOperandBits(frame, instruction.input1!, 0);
        const low = frame.integerScratch[0]!,
          high = frame.integerScratch[1]!;
        if (high > 0x1fffff) fail("index out of range", "index", "panic");
        const index = high * 0x100000000 + low;
        const count = bank.readString(
          slot,
          index,
          frame.byteScratch,
          instruction.stringAccess === Opcode.load_index ? 1 : 4,
        );
        if (count !== undefined) {
          if (count === 0) fail("string index out of range", "string", "panic");
          let result = frame.byteScratch[0]!;
          if (instruction.stringAccess === Opcode.string_decode_rune) {
            const [rune, width] = decodeRune(frame.byteScratch.subarray(0, count), 0);
            result = rune;
            const next = index + width;
            this.writeIntegerOutput(
              frame,
              instruction.output1!,
              next >>> 0,
              Math.floor(next / 0x100000000),
            );
          }
          this.writeIntegerOutput(frame, instruction.output0!, result >>> 0, 0);
          return;
        }
      }
    }
    if (
      instruction.opcode === Opcode.call_direct ||
      instruction.opcode === Opcode.tail_call_direct ||
      instruction.opcode === Opcode.call_value
    ) {
      this.call(task, frame, instruction);
      return;
    }
    if (instruction.opcode === Opcode.return) {
      this.releaseReturning(frame);
      frame.returning = frame.resultBank;
      frame.returningCount = instruction.operands.inputs.length;
      for (let index = 0; index < instruction.operands.inputs.length; index++) {
        const operand = instruction.operands.inputs[index]!;
        const source = this.operandBank(frame, operand);
        if (source && frame.resultBank.copyFrom(index, source, operand[1])) continue;
        const value = this.coerceForStorage(
          this.readOperand(frame, operand),
          this.preparedFrameLayout(frame.fn).resultTypes[index]!,
        );
        if (!frame.resultBank.write(index, value)) invalid("return storage mismatch", frame.fn.id);
      }
      return;
    }
    if (instruction.opcode === Opcode.call_interface) {
      this.callInterface(task, frame, instruction);
      return;
    }
    if (instruction.scalarPrimitive !== undefined) {
      switch (instruction.opcode) {
        case Opcode.zero:
        case Opcode.unary:
        case Opcode.binary:
        case Opcode.load_local:
        case Opcode.store_local:
        case Opcode.jump_if:
        case Opcode.convert:
          this.executeScalar(frame, instruction);
          return;
      }
    }
    // Variable-arity operations and min_max retain the frame scratch buffer.
    // Read their operands once so input0/input1 do not clone the first two
    // values again. The scratch buffer is only valid for this instruction.
    let inputs: Value[] | undefined;
    let input0: Value | undefined;
    let input1: Value | undefined;
    if (instruction.inputScratch) {
      inputs = this.inputs(frame, instruction);
      input0 = inputs[0];
      input1 = inputs[1];
    } else if (instruction.scalarPrimitive === undefined) {
      input0 = instruction.input0 ? this.readOperand(frame, instruction.input0) : undefined;
      input1 = instruction.input1 ? this.readOperand(frame, instruction.input1) : undefined;
    }
    switch (instruction.opcode) {
      case Opcode.type_dispatch:
        this.typeDispatch(frame, instruction.typeDispatch!);
        return;
      case Opcode.select:
        this.select(task, frame, instruction);
        return;
      case Opcode.zero:
        this.outputOne(frame, instruction, zero(this.outputType(frame, instruction.output0!)));
        return;
      case Opcode.unary:
        this.outputOne(frame, instruction, unaryCode(instruction.operatorCode!, input0!));
        return;
      case Opcode.binary:
        this.outputOne(frame, instruction, binaryCode(instruction.operatorCode!, input0!, input1!));
        return;
      case Opcode.load_local:
        this.outputOne(frame, instruction, localValue(this.frameLocal(frame, instruction.local!)));
        return;
      case Opcode.store_local: {
        const index = instruction.local!;
        const value = this.coerceForStorage(input0!, frame.fn.localTypes[index]!);
        if (instruction.rebind && frame.fn.cellLocals.has(index))
          frame.locals[index] = this.managedCell(value);
        else this.setLocal(frame, index, value);
        return;
      }
      case Opcode.load_upvalue:
      case Opcode.store_upvalue: {
        const index = instruction.upvalue!;
        const address = frame.upvalues[index]!;
        if (instruction.opcode === Opcode.load_upvalue)
          this.outputOne(frame, instruction, dereference(address));
        else {
          assign(address, this.coerceForStorage(input0!, frame.fn.upvalueTypes[index]!));
        }
        return;
      }
      case Opcode.load_global:
      case Opcode.store_global: {
        const index = instruction.global!;
        if (instruction.opcode === Opcode.load_global)
          this.outputOne(frame, instruction, frame.fn.module.globals[index]!.read());
        else {
          frame.fn.module.globals[index]!.write(
            this.coerceForStorage(input0!, frame.fn.module.globals[index]!.read().type),
          );
        }
        return;
      }
      case Opcode.switch_value:
        frame.pc = instruction.valueSwitch!.target(
          input0!.kind === "string"
            ? byteKey(input0!.value as Uint8Array)
            : (input0!.value as bigint),
        );
        return;
      case Opcode.jump:
        frame.pc = instruction.target!;
        return;
      case Opcode.jump_if: {
        const condition = this.scalarOperand(frame, instruction.input0!);
        if (typeof condition !== "boolean") invalid("jump condition is not bool", "jump_if");
        if (condition !== Boolean(instruction.negate)) frame.pc = instruction.target!;
        return;
      }
      case Opcode.panic:
        frame.panic = this.managedCell(
          input0!.kind === "nil"
            ? stringValue(
                frame.fn.module.registry,
                textEncoder.encode("panic called with nil argument"),
              )
            : input0!,
        );
        this.setReturning(frame, []);
        return;
      case Opcode.recover:
        this.outputOne(frame, instruction, this.recover(task, frame));
        return;
      case Opcode.defer_group:
      case Opcode.defer_push:
      case Opcode.defer_push_to: {
        const opcode = instruction.opcode;
        const key = opcode === Opcode.defer_push ? undefined : this.deferGroupKey(input0!);
        const id = key && `${key.slot}:${key.generation}`;
        const group = id === undefined ? undefined : this.deferGroups.get(id);
        if (opcode === Opcode.defer_group) {
          if (group || !key || id === undefined) invalid("invalid defer group key", "defer");
          const reservation = this.reserveControl(BigInt(STORAGE_COST.control_record));
          try {
            const resident = this.reserveResident(BigInt(STORAGE_COST.control_record));
            const record: DeferGroup = {
              key,
              head: undefined,
              memory: reservation.commit(),
              resident,
            };
            (frame.defers ??= []).push(record);
            this.deferGroups.set(id, record);
          } catch (error) {
            reservation.abort();
            throw error;
          }
          return;
        }
        if (opcode === Opcode.defer_push_to && !group)
          invalid("defer group is no longer active", "defer");
        const value = opcode === Opcode.defer_push_to ? input1 : input0;
        if (value?.kind !== "function") invalid("deferred value is not callable", "defer");
        const reservation = this.reserveControl(BigInt(STORAGE_COST.control_record));
        let resident: { release(): void } | undefined;
        try {
          if (group) resident = this.reserveResident(BigInt(STORAGE_COST.control_record));
          const call = { cell: this.managedCell(value), memory: reservation.commit() };
          if (group && resident) group.head = { ...call, next: group.head, resident };
          else (frame.defers ??= []).push(call);
        } catch (error) {
          resident?.release();
          reservation.abort();
          throw error;
        }
        return;
      }
      case Opcode.make_closure:
        this.outputOne(frame, instruction, this.makeClosure(frame, instruction));
        return;
      case Opcode.make_sequence:
        this.outputOne(frame, instruction, this.makeSequence(instruction, inputs!));
        return;
      case Opcode.make_map:
        this.outputOne(frame, instruction, this.makeMap(instruction, inputs!));
        return;
      case Opcode.make_struct:
        this.outputOne(frame, instruction, this.makeStruct(instruction, inputs!));
        return;
      case Opcode.make_slice:
        this.outputOne(
          frame,
          instruction,
          this.makeSlice(instruction.type!, Boolean(instruction.hasCapacity), inputs!),
        );
        return;
      case Opcode.make_waitable:
        this.outputOne(frame, instruction, this.makeChannel(instruction, input0!));
        return;
      case Opcode.load_index: {
        const [value] = this.loadIndex(input0!, input1!);
        this.outputOne(frame, instruction, value);
        return;
      }
      case Opcode.load_index_ok: {
        const [value, ok] = this.loadIndex(input0!, input1!);
        this.outputTwo(frame, instruction, value, boolValue(frame.fn.module.registry, ok));
        return;
      }
      case Opcode.string_decode_rune: {
        const bytes = expectBytes(input0!, "string_decode_rune");
        const index = asIndex(input1!);
        if (index >= bytes.length) fail("string index out of range", "string", "panic");
        const [rune, width] = decodeRune(bytes, index);
        this.outputTwo(
          frame,
          instruction,
          {
            type: this.outputType(frame, instruction.output0!),
            kind: "int",
            value: BigInt(rune),
          },
          intValue(frame.fn.module.registry, BigInt(index + width)),
        );
        return;
      }
      case Opcode.slice:
        this.outputOne(frame, instruction, this.slice(frame, inputs!));
        return;
      case Opcode.len:
      case Opcode.cap:
        this.outputOne(
          frame,
          instruction,
          intValue(
            frame.fn.module.registry,
            BigInt(this.measureLength(input0!, instruction.opcode === Opcode.cap)),
          ),
        );
        return;
      case Opcode.append: {
        const values = inputs!;
        const target = instruction.output0!;
        if ((target & LOCAL_OUTPUT) === 0 && frame.slotBank.read(target) === undefined) {
          // Publish the existing slice as the temporary output root before an
          // append can mutate shared backing. A pressure trace then sees both
          // the reserved root and the source throughout backing allocation.
          this.writeOutput(frame, target, values[0]!);
        }
        this.outputOne(frame, instruction, this.append(Boolean(instruction.expand), values));
        return;
      }
      case Opcode.delete:
        this.deleteMap(input0!, input1!);
        return;
      case Opcode.clear:
        this.clear(input0!);
        return;
      case Opcode.copy:
        this.outputOne(
          frame,
          instruction,
          intValue(frame.fn.module.registry, BigInt(this.copy(input0!, input1!))),
        );
        return;
      case Opcode.map_iter_init:
        if (instruction.iteratorLocal === undefined)
          invalid("map iterator local is unavailable", "map_iter_init");
        this.mapIterInit(frame, instruction.iteratorLocal, input0!);
        return;
      case Opcode.map_iter_next:
        this.outputs(frame, instruction.operands.outputs, this.mapIterNext(frame, instruction));
        return;
      case Opcode.map_iter_close:
        {
          const local = instruction.iteratorLocal;
          if (local === undefined) invalid("map iterator local is unavailable", "map_iter_close");
          const iterator = frame.mapIterators?.[local];
          if (iterator) this.releaseMapIterator(iterator);
          if (frame.mapIterators) frame.mapIterators[local] = undefined;
        }
        return;
      case Opcode.load_field:
        this.outputOne(frame, instruction, fieldValue(input0!, instruction.field!));
        return;
      case Opcode.store_index:
        this.storeIndex(input0!, input1!, inputs![2]!);
        return;
      case Opcode.store_field:
        this.storeField(input0!, instruction.field!, input1!);
        return;
      case Opcode.type_assert:
      case Opcode.type_assert_ok: {
        const type = instruction.type!;
        const asserted = this.assertType(input0!, type);
        if (instruction.opcode === Opcode.type_assert) {
          if (!asserted) fail("interface conversion failed", "type_assert", "panic");
          this.outputOne(frame, instruction, asserted);
        } else
          this.outputTwo(
            frame,
            instruction,
            asserted ?? zero(type),
            boolValue(frame.fn.module.registry, Boolean(asserted)),
          );
        return;
      }
      case Opcode.convert:
        this.outputOne(frame, instruction, this.convertValue(input0!, instruction.type!));
        return;
      case Opcode.address_of:
        this.outputOne(frame, instruction, this.addressOf(frame, instruction.address!));
        return;
      case Opcode.load_indirect: {
        if (input0!.kind !== "pointer") fail("nil pointer dereference", "load_indirect", "panic");
        this.outputOne(frame, instruction, dereference(input0!.value as Address));
        return;
      }
      case Opcode.store_indirect: {
        if (input0!.kind !== "pointer") fail("nil pointer dereference", "store_indirect", "panic");
        const address = input0!.value as Address;

        assign(address, input1!);
        return;
      }
      case Opcode.waitable_send:
        this.send(task, input0!, input1!);
        return;
      case Opcode.waitable_recv:
      case Opcode.waitable_recv_ok:
        this.receive(
          task,
          frame,
          instruction,
          input0!,
          instruction.opcode === Opcode.waitable_recv_ok,
        );
        return;
      case Opcode.waitable_close:
        this.closeChannel(input0!);
        this.wakeSelects();
        return;
      case Opcode.init_module:
        this.initializeModule(task, frame, instruction.modulePath!);
        return;
      case Opcode.load_export:
        this.outputOne(
          frame,
          instruction,
          this.loadExport(frame, instruction.exportModule!, instruction.exported!),
        );
        return;
      case Opcode.spawn:
        this.spawn(task, frame, instruction, inputs!);
        return;
      case Opcode.call_import:
        if (instruction.hostImport || instruction.importName === "host.call_bytes_v1")
          this.callFFI(task, frame, instruction, inputs!);
        else this.hostImport(frame, instruction, instruction.importName!, inputs!);
        return;
      case Opcode.reinterpret: {
        const type = this.outputType(frame, instruction.operands.outputs[0]!);
        const width =
          type.ref.primitive === PrimitiveKind.PrimitiveFloat32 ||
          type.ref.primitive === PrimitiveKind.PrimitiveUint32
            ? 32
            : 64;
        this.outputOne(
          frame,
          instruction,
          input0!.kind === "float"
            ? { type, kind: "uint", value: floatBits(input0!.value as number, width) }
            : { type, kind: "float", value: bitsFloat(input0!.value as bigint, width) },
        );
        return;
      }
      case Opcode.timer_arm: {
        const signal = input0!;
        const channel = this.channel(signal);
        const delay = input1!.value as bigint;
        const period = inputs![2]!.value as bigint;
        if (period < 0n || channel.capacity !== 1 || channel.closed || this.timers.has(channel))
          invalid("invalid timer registration", instruction.name);
        if (
          this.timers.size + this.pendingHost.size >=
          (this.options.limits?.maxPendingEvents ?? 1024)
        )
          fail("timer limit exceeded", instruction.name, "task_limit");
        const memory = this.reserveControl(BigInt(STORAGE_COST.control_record)).commit();
        this.timers.set(channel, {
          signal,
          scope: task.scope,
          period,
          deadline: BigInt(Math.floor(performance.now() * 1_000_000)) + (delay > 0n ? delay : 0n),
          memory,
        });
        return;
      }
      case Opcode.timer_disarm: {
        const channel = this.channel(input0!);
        const timer = this.timers.get(channel);
        if (timer) {
          this.closeChannel(timer.signal);
          this.wakeSelects();
          this.releaseTimer(channel, timer);
        }
        this.outputOne(frame, instruction, boolValue(frame.fn.module.registry, Boolean(timer)));
        return;
      }
      case Opcode.mutex_try_lock: {
        const mutex = this.mutex(input0!);
        const acquired = mutex.length === 0;
        if (acquired) mutex.push(boolValue(frame.fn.module.registry, true));
        this.outputOne(frame, instruction, boolValue(frame.fn.module.registry, acquired));
        return;
      }
      case Opcode.mutex_unlock: {
        const mutex = this.mutex(input0!);
        if (mutex.length === 0) fail("unlock of unlocked mutex", instruction.name, "panic");
        mutex.shift();
        this.wakeSelects();
        return;
      }
      case Opcode.mutex_lock: {
        const mutex = this.mutex(input0!);
        if (mutex.length === 0) {
          mutex.push(boolValue(frame.fn.module.registry, true));
          return;
        }
        frame.pc--;
        this.block(task, { kind: "select" });
        return;
      }
      case Opcode.get_path:
        this.outputOne(
          frame,
          instruction,
          this.getPath(instruction.type!, input0!, instruction.fieldPath!),
        );
        return;
      case Opcode.min_max:
        this.outputOne(frame, instruction, minMaxValues(inputs!, instruction.minMax!));
        return;
      case Opcode.extension: {
        const plan = instruction.extension!;
        const handler = frame.revision.handlers[plan.id];
        if (!handler || this.faulted)
          fail(`instruction unavailable at PC ${frame.pc - 1}`, plan.key, "unavailable_operation");
        try {
          executeInstruction(
            plan,
            handler,
            inputs!,
            this.storageOwner,
            frame.pc - 1,
            (n) => this.reserveResident(n),
            (values) => this.outputs(frame, instruction.operands.outputs, values),
          );
        } catch (e) {
          if (e instanceof VMError && e.code === "instruction_failure") this.faulted = true;
          throw e;
        }
        return;
      }
      case Opcode.has_ops:
        this.outputOne(
          frame,
          instruction,
          boolValue(frame.fn.module.registry, frame.revision.queries[instruction.queryID!]!),
        );
        return;
      case Opcode.reflect:
        this.executeReflection(task, frame, instruction, inputs!);
        return;
    }
  }

  private inputs(frame: Frame, instruction: PreparedInstruction): Value[] {
    const values = frame.inputScratch;
    values.length = 0;
    for (const [kind, index] of instruction.operands.inputs) {
      if (kind === 0) {
        values.push(this.frameSlot(frame, index));
        continue;
      }
      if (kind === 1) {
        const value = frame.fn.module.constants[index];
        if (!value) invalid("constant index is invalid", "operand");
        values.push(value);
        continue;
      }
      if (kind === 2) {
        values.push(localValue(this.frameLocal(frame, index)));
        continue;
      }
      invalid("unknown operand kind", "operand");
    }
    return values;
  }

  private readOperand(frame: Frame, operand: readonly [number, number]): Value {
    const [kind, index] = operand;
    if (kind === 0) {
      return this.frameSlot(frame, index);
    }
    if (kind === 1) {
      const value = frame.fn.module.constants[index];
      if (!value) invalid("constant index is invalid", "operand");
      return value;
    }
    if (kind === 2) {
      return localValue(this.frameLocal(frame, index));
    }
    invalid("unknown operand kind", "operand");
  }

  private operandBank(frame: Frame, operand: readonly [number, number]): FrameStorage | undefined {
    const [kind, index] = operand;
    if (kind === 0) return frame.slotBank;
    if (kind === 2 && !frame.locals[index] && !frame.fn.cellLocals.has(index))
      return frame.localBank;
    return undefined;
  }

  private outputBank(frame: Frame, target: number): FrameStorage | undefined {
    if ((target & LOCAL_OUTPUT) === 0) return frame.slotBank;
    const local = target & ~LOCAL_OUTPUT;
    return !frame.locals[local] && !frame.fn.cellLocals.has(local) ? frame.localBank : undefined;
  }

  private outputs(frame: Frame, targets: readonly number[], values: Value[]): void {
    if (targets.length !== values.length)
      invalid(
        `result count mismatch: expected ${targets.length}, received ${values.length}`,
        frame.fn.id,
      );
    // Producers materialize all values before this loop. Direct targets are
    // verifier-checked as distinct private locals, while call results and map
    // entries retain their own child/map owner. The per-write overlap scratch
    // in FrameStorage therefore covers the only aliasing case: a value that
    // already points into its target bank.
    for (let index = 0; index < targets.length; index++)
      this.writeOutput(frame, targets[index]!, values[index]!);
  }

  private outputOne(frame: Frame, instruction: PreparedInstruction, value: Value): void {
    const target = instruction.output0;
    if (instruction.operands.outputs.length !== 1 || target === undefined)
      invalid("result count mismatch", frame.fn.id);
    this.writeOutput(frame, target, value, isFreshScalarProducer(instruction.opcode));
  }

  private outputTwo(
    frame: Frame,
    instruction: PreparedInstruction,
    first: Value,
    second: Value,
  ): void {
    const firstTarget = instruction.output0;
    const secondTarget = instruction.output1;
    if (
      instruction.operands.outputs.length !== 2 ||
      firstTarget === undefined ||
      secondTarget === undefined
    )
      invalid("result count mismatch", frame.fn.id);
    this.writeOutput(frame, firstTarget, first);
    this.writeOutput(frame, secondTarget, second);
  }

  private writeOutput(frame: Frame, target: number, value: Value, fresh = false): void {
    if ((target & LOCAL_OUTPUT) !== 0) {
      const local = target & ~LOCAL_OUTPUT;
      const type = frame.fn.localTypes[local]!;
      this.setLocal(
        frame,
        local,
        fresh && value.type === type && isFreshScalar(value)
          ? value
          : this.coerceForStorage(value, type),
      );
      return;
    }
    if (target >= frame.fn.slotTypes.length) invalid("slot output index is invalid", frame.fn.id);

    const type = frame.fn.slotTypes[target]!;
    const stored =
      fresh && value.type === type && isFreshScalar(value)
        ? value
        : this.coerceForStorage(value, type);
    if (!frame.slotBank.write(target, stored))
      invalid("temporary storage type mismatch", frame.fn.id);
  }

  private outputType(frame: Frame, target: number): RuntimeType {
    if ((target & LOCAL_OUTPUT) !== 0) return frame.fn.localTypes[target & ~LOCAL_OUTPUT]!;
    const type = frame.fn.slotTypes[target];
    if (!type) invalid("output type is unavailable", frame.fn.id);
    return type;
  }

  private namedResults(frame: Frame): Value[] {
    return frame.fn.resultLocals.map((index) => localValue(this.frameLocal(frame, index)));
  }

  private deferGroupKey(value: Value): GuestHandle {
    if (value.kind !== "pointer") invalid("invalid defer group key", "defer");
    const address = value.value as Address;
    const key = address.location?.handle ?? address.root.managedHandle;
    if (!key || (address.location?.offset ?? 0) !== 0 || address.path.length)
      invalid("invalid defer group key", "defer");
    return key;
  }

  private sealDeferGroup(group: DeferGroup): void {
    const id = `${group.key.slot}:${group.key.generation}`;
    if (this.deferGroups.get(id) === group) this.deferGroups.delete(id);
  }

  private releaseDeferGroup(group: DeferGroup): void {
    this.sealDeferGroup(group);
    for (let call = group.head; call; call = call.next) {
      call.memory.release();
      call.resident.release();
    }
    group.head = undefined;
    group.memory.release();
    group.resident.release();
  }

  private finishFrame(task: Task, frame: Frame): void {
    while (frame.defers?.length) {
      const record = frame.defers[frame.defers.length - 1]!;
      let call: DeferredCall;
      if ("head" in record) {
        this.sealDeferGroup(record);
        const last = record.head;
        if (!last) {
          this.releaseDeferGroup(record);
          frame.defers.pop();
          continue;
        }
        record.head = last.next;
        last.resident.release();
        call = last;
      } else {
        frame.defers.pop();
        call = record;
      }
      const deferredCell = call.cell;
      call.memory.release();
      this.allocationRoots.push(deferredCell.managedHandle!);
      const deferred = deferredCell.read().value as FunctionValue;
      const revision = this.functionRevision(deferred);
      const fn = revision.program.function(deferred.module, deferred.function);
      this.pushFrame(task, this.createFrame(fn, revision, [], deferred.captures, [], true));
      return;
    }
    if (!frame.returning) this.setReturning(frame, this.namedResults(frame));
    const returning = frame.returning!;
    this.allocationRoots.push(...returning.allReferences());
    const directCaller = task.frames[task.frames.length - 2];
    if (
      directCaller &&
      !frame.panic &&
      !frame.recovered &&
      !frame.deferred &&
      !frame.completion &&
      !frame.tailReturn &&
      frame.fn.resultLocals.length === 0 &&
      frame.returningCount === frame.returnOutputs.length &&
      frame.returnOutputs.every((target, index) => {
        const local = target & ~LOCAL_OUTPUT;
        if ((target & LOCAL_OUTPUT) !== 0)
          return (
            !directCaller.locals[local] &&
            !directCaller.fn.cellLocals.has(local) &&
            directCaller.localBank.canCopyFrom(local, returning, index)
          );
        return directCaller.slotBank.canCopyFrom(target, returning, index);
      })
    ) {
      for (let index = 0; index < frame.returnOutputs.length; index++) {
        const target = frame.returnOutputs[index]!;
        if ((target & LOCAL_OUTPUT) !== 0)
          directCaller.localBank.copyPreparedFrom(target & ~LOCAL_OUTPUT, returning, index);
        else directCaller.slotBank.copyPreparedFrom(target, returning, index);
      }
      task.frames.pop();
      if (frame.initializing) {
        frame.revision.initializing.delete(frame.initializing);
        frame.revision.initialized.add(frame.initializing);
      }
      delete directCaller.rootPC;
      this.recycleFrame(frame);
      return;
    }
    let results = returning.values(frame.returningCount);

    frame.memory.release();
    task.frames.pop();
    if (frame.initializing) {
      frame.revision.initializing.delete(frame.initializing);
      frame.revision.initialized.add(frame.initializing);
    }
    if (frame.panic && !frame.recovered) {
      if (!task.frames.length) {
        this.failTask(task, new VMError(formatPanic(frame.panic.read()), "panic", "panic"));
        this.recycleFrame(frame);
        return;
      }
      const caller = task.frames[task.frames.length - 1]!;
      caller.panic = frame.panic;
      this.setReturning(caller, []);
      this.recycleFrame(frame);
      return;
    }
    if (frame.recovered || frame.fn.resultLocals.length > 0) results = this.namedResults(frame);
    if (frame.deferred) results = [];
    if (!task.frames.length) {
      this.completeTask(task, results);
      this.recycleFrame(frame);
      return;
    }
    const caller = task.frames[task.frames.length - 1]!;
    if (frame.completion?.kind === "reflectCall") {
      const sliceType = this.outputType(caller, frame.completion.outputs[0]!);
      const elementType = this.elementType(sliceType);
      const reflected = results.map((value) =>
        this.reflectValue(caller, elementType, this.ownedView(value)),
      );
      this.outputs(caller, frame.completion.outputs, [
        this.sliceFromValues(sliceType, reflected),
        stringValue(caller.fn.module.registry, new Uint8Array()),
        boolValue(caller.fn.module.registry, true),
      ]);
    } else if (frame.completion?.kind === "dynamicCallback") {
      if (results.length !== 1)
        fail("reflect: MakeFunc callback returned wrong result count", "adapt_function", "panic");
      const reflected = this.sliceValues(results[0]!);
      if (reflected.length !== frame.completion.resultTypes.length)
        fail("reflect: MakeFunc callback returned wrong result count", "adapt_function", "panic");
      const values = reflected.map((value, index) => {
        const current = this.reflectedView(value).current;
        if (!current)
          fail("reflect: MakeFunc callback returned invalid Value", "adapt_function", "panic");
        try {
          return this.coerce(
            current,
            frame.completion!.kind === "dynamicCallback"
              ? frame.completion!.resultTypes[index]!
              : current.type,
          );
        } catch (error) {
          fail(error instanceof Error ? error.message : String(error), "adapt_function", "panic");
        }
      });
      if (frame.completion.reflectResults) {
        const sliceType = this.outputType(caller, frame.completion.outputs[0]!);
        const elementType = this.elementType(sliceType);
        this.outputs(caller, frame.completion.outputs, [
          this.sliceFromValues(
            sliceType,
            values.map((value) => this.reflectValue(caller, elementType, this.ownedView(value))),
          ),
          stringValue(caller.fn.module.registry, new Uint8Array()),
          boolValue(caller.fn.module.registry, true),
        ]);
      } else this.outputs(caller, frame.completion.outputs, values);
    } else if (frame.tailReturn) this.setReturning(caller, results);
    else this.outputs(caller, frame.returnOutputs, results);
    delete caller.rootPC;
    this.recycleFrame(frame);
  }

  private recover(task: Task, frame: Frame): Value {
    let deferredIndex = task.frames.length - 1;
    if (!frame.deferred) deferredIndex--;
    const deferred = task.frames[deferredIndex];
    const owner = task.frames[deferredIndex - 1];
    if (!deferred?.deferred || !owner)
      return nilValue(
        frame.fn.module.registry.runtime({
          kind: Kind.Any,
          primitive: 0,
          named: emptyKey(),
          node: "",
        }),
      );
    if (!owner.panic || owner.recovered)
      return nilValue(
        frame.fn.module.registry.runtime({
          kind: Kind.Any,
          primitive: 0,
          named: emptyKey(),
          node: "",
        }),
      );
    owner.recovered = true;
    return {
      type: frame.fn.module.registry.runtime({
        kind: Kind.Any,
        primitive: 0,
        named: emptyKey(),
        node: "",
      }),
      kind: "interface",
      value: cloneValue(owner.panic.read()),
    };
  }

  private call(task: Task, frame: Frame, instruction: PreparedInstruction): void {
    const indirect = instruction.opcode === Opcode.call_value;
    const tail = instruction.opcode === Opcode.tail_call_direct;
    let arguments_: Value[] | FrameArguments = {
      frame,
      operands: instruction.operands.inputs,
      ...(instruction.argumentCopies ? { copies: instruction.argumentCopies } : {}),
    };
    let revision: Revision;
    let fn: PreparedFunction;
    let captures: Address[] = EMPTY_CAPTURES;
    if (indirect) {
      const callee = this.readOperand(frame, instruction.input0!);
      arguments_ = { frame, operands: instruction.operands.inputs, start: 1 };
      if (
        !callee ||
        (callee.kind !== "function" &&
          callee.kind !== "method" &&
          callee.kind !== "dynamicFunction")
      )
        fail("call of nil function", "call", "panic");
      if (callee.kind === "dynamicFunction") {
        this.callDynamicFunction(
          task,
          frame,
          instruction,
          callee,
          this.inputs(frame, instruction).slice(1),
        );
        return;
      }
      const fnValue = callee.value as FunctionValue;
      if (callee.kind === "method" && fnValue.receiver)
        arguments_ = [cloneValue(fnValue.receiver), ...this.inputs(frame, instruction).slice(1)];
      revision = this.functionRevision(fnValue);
      fn = revision.program.function(fnValue.module, fnValue.function);
      captures = fnValue.captures;
    } else {
      const source = instruction.callTarget!;
      revision = frame.revision;
      fn = source;
    }
    const child = this.createFrame(
      fn,
      revision,
      arguments_,
      captures,
      tail && !frame.defers?.length ? frame.returnOutputs : instruction.operands.outputs,
      false,
    );
    if (tail && !frame.defers?.length) {
      task.frames[task.frames.length - 1] = child;
      child.deferred = frame.deferred;
      if (frame.completion) child.completion = frame.completion;
      if (frame.initializing) child.initializing = frame.initializing;
      if (frame.tailReturn) child.tailReturn = frame.tailReturn;
      this.recycleFrame(frame);
      if (child.profileKey) {
        const profile = this.functionProfile.get(child.profileKey) ?? {
          calls: 0n,
          steps: 0n,
          nanos: 0n,
        };
        profile.calls++;
        this.functionProfile.set(child.profileKey, profile);
      }
    } else {
      child.tailReturn = tail;
      this.pushFrame(task, child);
    }
  }

  private functionRevision(fn: FunctionValue): Revision {
    const revision = this.revisions.get(fn.revision);
    if (!revision)
      throw new VMError("function revision is no longer available", "stale_revision", "call");
    return revision;
  }

  private callDynamicFunction(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    callee: Value,
    arguments_: Value[],
    reflectResults = false,
  ): void {
    const dynamic = callee.value as { callback: FunctionValue };
    const signature = functionTypeSignature(callee.type);
    if (!signature || signature.params.length !== arguments_.length)
      fail("reflect: dynamic call argument count mismatch", "adapt_function", "panic");
    const revision = this.functionRevision(dynamic.callback);
    const callback = revision.program.function(dynamic.callback.module, dynamic.callback.function);
    if (callback.signature.params.length !== 1)
      fail("reflect: invalid MakeFunc callback", "adapt_function", "panic");
    const sliceType = callback.module.registry.runtime(callback.signature.params[0]!.type);
    const elementType = this.elementType(sliceType);
    const reflected = arguments_.map((value) =>
      this.reflectValue(frame, elementType, this.ownedView(value)),
    );
    const child = this.createFrame(
      callback,
      revision,
      [this.sliceFromValues(sliceType, reflected)],
      dynamic.callback.captures,
      [],
      false,
    );
    child.completion = {
      kind: "dynamicCallback",
      outputs: instruction.operands.outputs,
      resultTypes: signature.results,
      reflectResults,
    };
    this.pushFrame(task, child);
  }

  private makeClosure(frame: Frame, instruction: PreparedInstruction): Value {
    const captures = instruction.captures!.map((capture) => this.resolveAddress(frame, capture));
    const target = instruction.callTarget!;
    return {
      type: frame.fn.module.registry.runtime({
        kind: Kind.Function,
        primitive: 0,
        named: emptyKey(),
        node: "",
      }),
      kind: "function",
      value: {
        module: target.module.path,
        function: target.id,
        captures,
        revision: frame.revision.generation,
      } satisfies FunctionValue,
    };
  }

  private makeSequence(instruction: PreparedInstruction, inputs: Value[]): Value {
    this.checkSequence(inputs.length, "make_sequence");
    const type = instruction.type!;
    const kind = type.registry.underlying(type).ref.kind;
    if (kind === Kind.Slice) {
      const storage = this.managedCell({ type, kind: "array", value: inputs.map(cloneValue) });
      return {
        type,
        kind: "slice",
        value: {
          storage: { root: storage, path: [] },
          start: 0,
          length: inputs.length,
          capacity: inputs.length,
        } satisfies SliceValue,
      };
    }
    return { type, kind: "array", value: inputs.map(cloneValue) };
  }

  private makeStruct(instruction: PreparedInstruction, inputs: Value[]): Value {
    const type = instruction.type!;
    const node = type.registry.node(type.registry.underlying(type));
    const values = new Map<string, Value>();
    for (const field of node?.fields ?? [])
      values.set(field.name, zero(type.registry.runtime(field.type)));
    const names = instruction.structFields!;
    for (let index = 0; index < names.length; index++)
      values.set(names[index]!, cloneValue(inputs[index]!));
    return { type, kind: "struct", value: values };
  }

  private allocatePayload(
    layout: number | ManagedLayout,
    count: number,
    logical: bigint,
    bytes?: Uint8Array,
  ): GuestHandle {
    const heap = this.guestMemory.managedHeap;
    const layoutID = typeof layout === "number" ? layout : heap.registerLayout(layout);
    // This operation owns its pin through every reserve/collection retry.
    // Container owners retain separate pins for future backing allocations.
    heap.pinLayout(layoutID);
    try {
      if (heap.oldGuestBytes > this.nextMajorBytes) this.collectHeap(true);
      let reservation;
      try {
        this.injectAllocationFault("reserve");
        reservation = heap.reserve(layoutID, count, logical);
      } catch (error) {
        if (
          !(error instanceof VMError) ||
          !["collection_required", "allocation_limit"].includes(error.code)
        )
          throw error;
        this.collectHeap(false);
        try {
          reservation = heap.reserve(layoutID, count, logical);
        } catch (retryError) {
          if (
            !(retryError instanceof VMError) ||
            !["collection_required", "allocation_limit"].includes(retryError.code)
          )
            throw retryError;
          this.collectHeap(true);
          try {
            reservation = heap.reserve(layoutID, count, logical);
          } catch (finalError) {
            if (finalError instanceof VMError && finalError.code === "collection_required")
              throw new VMError("guest memory budget exceeded", "allocation_limit", "memory");
            throw finalError;
          }
        }
      }
      try {
        this.injectAllocationFault("build");
        if (bytes) reservation.bytes().set(bytes);
        this.injectAllocationFault("publish");
        const handle = reservation.commit();
        this.allocationRoots.push(handle);
        const scope = this.storageAllocationScopes[this.storageAllocationScopes.length - 1];
        scope?.handles.push(handle);
        return handle;
      } catch (error) {
        reservation.abort();
        throw error;
      }
    } finally {
      heap.unpinLayout(layoutID);
    }
  }

  private injectAllocationFault(phase: "reserve" | "build" | "publish"): void {
    const fault = this.testAllocationFault;
    if (!fault || fault.phase !== phase || fault.remaining <= 0) return;
    fault.remaining--;
    if (fault.remaining === 0)
      throw new VMError(`injected ${phase} allocation failure`, "injected_fault", "memory");
  }

  private encodePayload(
    value: Value,
    layout: StorageLayout,
    expectedType: RuntimeType = value.type,
    target?: Uint8Array,
  ): Uint8Array {
    const heap = this.guestMemory.managedHeap;
    const bytes = target ?? new Uint8Array(layout.size);
    if (bytes.byteLength < layout.size) invalid("storage target is too small", "memory.layout");
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    encodeStorage(
      value,
      layout,
      bytes,
      0,
      {
        typeID: (type) => this.storageTypeID(type),
        encodeBox: (value) => this.managedCell(value).managedHandle!,
        writeReference: (offset, handle) => {
          if (!handle) return;
          view.setUint32(offset, handle.slot, true);
          view.setUint32(offset + 4, handle.generation, true);
        },
        readReference: () => undefined,
        encodeReference: (nested) => this.collectionReferenceHandle(nested),
        encodeBytes: (payload) => {
          const reflectedKey = this.reflectedTypeBytes.get(payload);
          const existing = this.stringStorage.get(payload);
          if (existing && heap.has(existing.handle)) {
            if (reflectedKey) this.retainReflectedType(existing.handle, reflectedKey);
            return { ...existing, type: value.type };
          }
          const handle = this.allocatePayload(
            { stride: 1 },
            payload.length,
            BigInt(STORAGE_COST.record_header + payload.length),
            payload,
          );
          this.stringStorage.set(payload, { handle, offset: 0 });
          if (reflectedKey) this.retainReflectedType(handle, reflectedKey);
          return { handle, offset: 0, type: value.type };
        },
        encodeAddress: (address) => {
          const location = storageAddress(address);
          if (location) return location;
          const handle = address.root.managedHandle;
          if (!handle) invalid("address has no managed owner", "memory.handle");
          const storage = this.managedStorageLayouts.get(`${handle.slot}:${handle.generation}`);
          if (!storage) invalid("address layout is unavailable", "memory.handle");
          return resolveStorageLocation(
            { handle, offset: 0, type: storage.type },
            storage.layout,
            address.path,
          );
        },
      },
      expectedType,
    );
    return bytes;
  }

  private decodePayload(valueType: RuntimeType, layout: StorageLayout, bytes: Uint8Array): Value {
    const heap = this.guestMemory.managedHeap;
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    return decodeStorage(valueType, layout, bytes, 0, {
      typeByID: (id) => this.storageType(id),
      decodeBox: (handle) => this.storageBox(handle),
      writeReference: () => undefined,
      readReference: (offset) => ({
        slot: view.getUint32(offset, true),
        generation: view.getUint32(offset + 4, true),
      }),
      decodeBytes: (location, length) => {
        const bytes = heap.read(location.handle, location.offset, length);
        this.stringStorage.set(bytes, { handle: location.handle, offset: location.offset });
        return bytes;
      },
      decodeAddress: (location) => {
        const key = `${location.handle.slot}:${location.handle.generation}`;
        const root = this.managedCellsByHandle.get(key);
        const storage = this.managedStorageLayouts.get(key);
        if (!root || !storage) invalid("address owner is unavailable", "memory.handle");
        const targetLayout = location.layout ?? prepareStorageLayout(location.type);
        if (
          !Number.isSafeInteger(location.offset) ||
          location.offset < 0 ||
          location.offset + targetLayout.size > storage.layout.size
        )
          invalid(
            `address offset ${location.offset} is invalid for ${storage.type.registry.key(storage.type)} (${storage.layout.size} bytes) targeting ${location.type.registry.key(location.type)}`,
            "memory.handle",
          );
        return {
          root,
          path: [],
          location: {
            handle: location.handle,
            offset: location.offset,
            type: location.type,
            layout: targetLayout,
          },
        };
      },
      resolveValue: (handle, type) => {
        const key = `${handle.slot}:${handle.generation}`;
        const map = this.mapsByHandle.get(key);
        if (map) return { type, kind: "map", value: map };
        const channel = this.channelsByHandle.get(key);
        if (channel) return { type, kind: "channel", value: channel };
        if (this.functionsByHandle.has(key)) return this.loadFunction(handle, type);
        invalid("reference owner is unavailable", "memory.handle");
      },
    });
  }

  private createMap(type: RuntimeType): TypedMap {
    const underlying = type.registry.underlying(type);
    const node = underlying.registry.node(underlying);
    const keyType =
      underlying.dynamic?.key ?? (node?.key ? underlying.registry.runtime(node.key) : undefined);
    const valueType =
      underlying.dynamic?.elem ?? (node?.elem ? underlying.registry.runtime(node.elem) : undefined);
    if (!keyType || !valueType) invalid("map type is missing key or element", "map");
    const ownedKeyType = this.ownedType(keyType);
    const ownedValueType = this.ownedType(valueType);
    const map = new TypedMap(
      this.storageOwner,
      ownedKeyType,
      ownedValueType,
      remapStorageLayout(this.storageLayout(keyType), (item) => this.ownedType(item)),
      remapStorageLayout(this.storageLayout(valueType), (item) => this.ownedType(item)),
    );
    this.mapHandles.set(map, map.handle);
    this.mapsByHandle.set(`${map.handle.slot}:${map.handle.generation}`, map);
    return map;
  }

  private makeMap(instruction: PreparedInstruction, inputs: Value[]): Value {
    const type = instruction.type!;
    const map = this.createMap(type);
    const count = instruction.entryCount!;
    this.checkSequence(count, "make_map");
    for (let index = 0; index < count; index++) {
      const key = inputs[index * 2]!;
      const value = inputs[index * 2 + 1]!;
      assertComparable(key);
      map.set(key, value);
    }
    return { type, kind: "map", value: map };
  }

  private makeSlice(type: RuntimeType, hasCapacity: boolean, inputs: Value[]): Value {
    const length = asIndex(inputs[0]!);
    const capacity = hasCapacity ? asIndex(inputs[1]!) : length;
    if (length > capacity) fail("slice length exceeds capacity", "make_slice", "panic");
    this.checkSequence(capacity, "make_slice");
    const element = this.elementType(type);
    const byteSlice =
      element.registry.underlying(element).ref.kind === Kind.Primitive &&
      element.registry.underlying(element).ref.primitive === PrimitiveKind.PrimitiveUint8;
    const backing: Value = byteSlice
      ? { type, kind: "bytes", value: new Uint8Array(capacity) }
      : { type, kind: "array", value: [] };
    return {
      type,
      kind: "slice",
      value: {
        storage: {
          root: this.managedCell(backing, prepareArrayStorageLayout(element, capacity)),
          path: [],
        },
        start: 0,
        length,
        capacity,
      } satisfies SliceValue,
    };
  }

  private createChannel(type: RuntimeType, capacity: number): TypedChannel {
    this.checkSequence(capacity, "make_waitable");
    const element = this.channelElement(type);
    const channel = new TypedChannel(this.storageOwner, this.ownedType(element), capacity);
    this.channelHandles.set(channel, channel.handle);
    this.channelsByHandle.set(`${channel.handle.slot}:${channel.handle.generation}`, channel);
    return channel;
  }

  private makeChannel(instruction: PreparedInstruction, capacity: Value): Value {
    const type = instruction.type!;
    const size = asIndex(capacity);
    this.checkSequence(size, "make_waitable");
    const channel = this.createChannel(type, size);
    return {
      type,
      kind: "channel",
      value: channel,
    };
  }

  private elementType(type: RuntimeType): RuntimeType {
    const element = type.registry.element(type);
    if (!element) invalid("container has no element type", "type");
    return element;
  }

  private loadIndex(object: Value, key: Value): [Value, boolean] {
    if (object.kind === "map") {
      const value = (object.value as TypedMap).getValue(key);
      return [value ?? zero(this.elementType(object.type)), value !== undefined];
    }
    if (
      object.kind === "nil" &&
      object.type.registry.underlying(object.type).ref.kind === Kind.Map
    ) {
      assertComparable(key);
      return [zero(this.elementType(object.type)), false];
    }
    return [indexValue(object, asIndex(key)), true];
  }

  private storeIndex(object: Value, key: Value, value: Value): void {
    if (object.kind === "map") {
      assertComparable(key);

      const map = object.value as TypedMap;
      map.set(key, value);
      return;
    }
    if (
      object.kind === "nil" &&
      object.type.registry.underlying(object.type).ref.kind === Kind.Map
    ) {
      assertComparable(key);
      fail("assignment to entry in nil map", "store_index", "panic");
    }
    const index = asIndex(key);
    setIndex(object, index, value);
  }

  private storeField(object: Value, name: string, value: Value): void {
    if (object.kind === "pointer") object = dereference(object.value as Address);
    if (object.kind !== "struct") invalid("field store targets non-struct", "store_field");
    if (writePackedField(object, name, value)) return;
    const fields = object.value as Map<string, Value>;
    const previous = fields.get(name);
    if (!previous) invalid("unknown field", name);
    fields.set(name, cloneValue(value));
  }

  private slice(frame: Frame, inputs: Value[]): Value {
    let object = inputs[0]!;
    let storage: Address | undefined;
    const low = asIndex(inputs[1]!);
    const high = asIndex(inputs[2]!);
    const maxValue = inputs[3]!;
    const explicitMax =
      maxValue.kind !== "nil" && (maxValue.kind !== "int" || (maxValue.value as bigint) >= 0n);
    const max = explicitMax ? asIndex(maxValue) : undefined;
    if (object.kind === "nil") {
      const kind = object.type.registry.underlying(object.type).ref.kind;
      if (kind === Kind.Slice) {
        if (low !== 0 || high !== 0 || (max !== undefined && max !== 0))
          fail("slice bounds out of range", "slice", "panic");
        return cloneValue(object);
      }
    }
    if (object.kind === "pointer") {
      storage = object.value as Address;
      object = dereference(storage);
    }
    if (object.kind === "string") {
      const bytes = object.value as Uint8Array;
      if (max !== undefined || low > high || high > bytes.length)
        fail("slice bounds out of range", "slice", "panic");
      return { ...object, value: bytes.slice(low, high) };
    }
    if (object.kind === "array" || object.kind === "bytes") {
      const capacity =
        object.kind === "array"
          ? (packedLength(object) ?? (object.value as Value[]).length)
          : (object.value as Uint8Array).length;
      if (low > high || high > (max ?? capacity) || (max ?? capacity) > capacity)
        fail("slice bounds out of range", "slice", "panic");
      const type = this.outputType(
        frame,
        frame.fn.instructions[frame.pc - 1]!.operands.outputs[0]!,
      );
      return {
        type,
        kind: "slice",
        value: {
          storage: storage ?? { root: this.managedCell(object), path: [] },
          start: low,
          length: high - low,
          capacity: (max ?? capacity) - low,
        } satisfies SliceValue,
      };
    }
    if (object.kind === "slice") {
      const original = object.value as SliceValue;
      const limit = max ?? original.capacity;
      if (low > high || high > limit || limit > original.capacity)
        fail("slice bounds out of range", "slice", "panic");
      return {
        ...object,
        value: {
          ...original,
          start: original.start + low,
          length: high - low,
          capacity: limit - low,
        },
      };
    }
    fail("value is not sliceable", "slice", "type_error");
  }

  private measureLength(value: Value, wantCapacity: boolean): number {
    if (value.kind === "pointer") value = dereference(value.value as Address);
    if (value.kind === "nil") {
      const underlying = value.type.registry.underlying(value.type);
      if (underlying.ref.kind === Kind.Pointer) {
        const element = value.type.registry.element(underlying);
        const node = element && element.registry.node(element.registry.underlying(element));
        if (node?.kind === Kind.Array) return node.length;
      }
      return 0;
    }
    if (value.kind === "string" && !wantCapacity) return (value.value as Uint8Array).length;
    if (value.kind === "array") return packedLength(value) ?? (value.value as Value[]).length;
    if (value.kind === "bytes") return (value.value as Uint8Array).length;
    if (value.kind === "slice")
      return wantCapacity
        ? (value.value as SliceValue).capacity
        : (value.value as SliceValue).length;
    if (value.kind === "map" && !wantCapacity) return (value.value as TypedMap).size;
    if (value.kind === "channel")
      return wantCapacity
        ? (value.value as Channel).capacity
        : (value.value as Channel).queue.length;
    invalid("value has no length", wantCapacity ? "cap" : "len");
  }

  private append(expand: boolean, inputs: Value[]): Value {
    const original = inputs[0]!;
    if (original.kind !== "slice" && original.kind !== "nil")
      invalid("append target is not slice", "append");
    const element = this.elementType(original.type);
    const underlyingElement = element.registry.underlying(element);
    const isByteSlice =
      underlyingElement.ref.kind === Kind.Primitive &&
      underlyingElement.ref.primitive === PrimitiveKind.PrimitiveUint8;
    const originalBytes =
      isByteSlice && original.kind === "slice" ? this.byteSliceView(original) : undefined;
    let values: Value[] = [];
    let appendedBytes: Uint8Array | undefined;
    let appendedByte: number | undefined;
    if (expand) {
      const source = inputs[1]!;
      const sourceBytes = isByteSlice ? this.byteSliceView(source) : undefined;
      if (sourceBytes)
        appendedBytes = sourceBytes.bytes.subarray(
          sourceBytes.offset,
          sourceBytes.offset + sourceBytes.length,
        );
      else values = this.sliceValues(source);
    } else {
      values = inputs.slice(1);
      if (isByteSlice) {
        if (values.length === 1) {
          const value = values[0]!;
          if (value.kind === "uint" || value.kind === "int")
            appendedByte = Number(value.value as bigint);
        } else if (values.length > 1) {
          const bytes = new Uint8Array(values.length);
          let valid = true;
          for (let index = 0; index < values.length; index++) {
            const value = values[index]!;
            if (value.kind !== "uint" && value.kind !== "int") {
              valid = false;
              break;
            }
            bytes[index] = Number(value.value as bigint);
          }
          if (valid) appendedBytes = bytes;
        }
      }
    }
    if (
      (appendedBytes || appendedByte !== undefined) &&
      original.kind === "slice" &&
      !originalBytes
    ) {
      if (expand && values.length === 0) values = this.sliceValues(inputs[1]!);
      appendedBytes = undefined;
      appendedByte = undefined;
    }
    const appendLength = appendedBytes?.length ?? (appendedByte === undefined ? values.length : 1);
    if (appendLength === 0) return original;
    let slice: SliceValue;
    if (original.kind === "nil") {
      slice = {
        storage: {
          root: this.managedCell({ type: original.type, kind: "array", value: [] }),
          path: [],
        },
        start: 0,
        length: 0,
        capacity: 0,
      };
    } else slice = original.value as SliceValue;
    const needed = slice.length + appendLength;
    this.checkSequence(needed, "append");
    if (needed > slice.capacity) {
      const capacity = Math.max(needed, Math.max(1, slice.capacity * 2));
      this.checkSequence(capacity, "append capacity");
      const oldBytes =
        (appendedBytes || appendedByte !== undefined) && original.kind === "slice"
          ? originalBytes
          : undefined;
      const old = oldBytes ? undefined : this.sliceValues(original);

      const backing: Value =
        appendedBytes || appendedByte !== undefined
          ? { type: original.type, kind: "bytes", value: new Uint8Array(capacity) }
          : {
              type: original.type,
              kind: "array",
              value: Array.from({ length: capacity }, () => zero(element)),
            };
      if (oldBytes)
        (backing.value as Uint8Array).set(
          oldBytes.bytes.subarray(oldBytes.offset, oldBytes.offset + oldBytes.length),
        );
      else for (let index = 0; index < old!.length; index++) setIndex(backing, index, old![index]!);
      const root = this.managedCell(backing);

      slice = {
        storage: { root, path: [] },
        start: 0,
        length: oldBytes?.length ?? old!.length,
        capacity,
      };
    }
    const result: Value = {
      type: original.type,
      kind: "slice",
      value: { ...slice, length: needed },
    };
    if (appendedBytes || appendedByte !== undefined) {
      const target = this.byteSliceView(result);
      if (!target) invalid("append byte backing is not addressable", "append");
      if (appendedBytes) target.bytes.set(appendedBytes, target.offset + slice.length);
      else target.bytes[target.offset + slice.length] = appendedByte!;
      target.commit?.();
    } else
      for (let index = 0; index < values.length; index++)
        setIndex(result, slice.length + index, values[index]!);

    return result;
  }

  private sliceValues(value: Value): Value[] {
    if (value.kind === "nil") return [];
    if (value.kind === "string")
      return [...(value.value as Uint8Array)].map((byte) => ({
        type: primitive(value.type.registry, PrimitiveKind.PrimitiveUint8),
        kind: "uint" as const,
        value: BigInt(byte),
      }));
    if (value.kind === "array")
      return [...(packedItems(value) ?? (value.value as Value[]))].map(cloneValue);
    if (value.kind !== "slice") invalid("expected slice", "slice");
    const slice = value.value as SliceValue;
    return Array.from({ length: slice.length }, (_, index) => cloneValue(indexValue(value, index)));
  }

  private byteSliceView(
    value: Value,
  ): { bytes: Uint8Array; offset: number; length: number; commit?: () => void } | undefined {
    if (value.kind === "string" || value.kind === "bytes")
      return {
        bytes: value.value as Uint8Array,
        offset: 0,
        length: (value.value as Uint8Array).length,
      };
    if (value.kind !== "slice") return undefined;
    const elementType = this.elementType(value.type);
    const element = elementType.registry.underlying(elementType);
    if (
      element.ref.kind !== Kind.Primitive ||
      element.ref.primitive !== PrimitiveKind.PrimitiveUint8
    )
      return undefined;
    const slice = value.value as SliceValue;
    const location = storageAddress(slice.storage);
    if (!location) invalid("byte slice has no managed backing", "memory.handle");
    const handle = location.handle;
    const offset = location.offset + slice.start;
    const bytes = this.guestMemory.managedHeap.read(handle, offset, slice.capacity);
    return {
      bytes,
      offset: 0,
      length: slice.length,
      commit: () => this.guestMemory.managedHeap.write(handle, bytes, offset),
    };
  }

  private copy(destination: Value, source: Value): number {
    if (destination.kind === "nil") {
      if (destination.type.registry.underlying(destination.type).ref.kind !== Kind.Slice)
        invalid("copy destination is not slice", "copy");
      return 0;
    }
    if (destination.kind !== "slice") invalid("copy destination is not slice", "copy");
    const slice = destination.value as SliceValue;
    const destinationBytes = this.byteSliceView(destination);
    const sourceBytes = this.byteSliceView(source);
    if (destinationBytes && sourceBytes) {
      const count = Math.min(destinationBytes.length, sourceBytes.length);
      destinationBytes.bytes.set(
        sourceBytes.bytes.subarray(sourceBytes.offset, sourceBytes.offset + count),
        destinationBytes.offset,
      );
      destinationBytes.commit?.();
      return count;
    }
    const values = this.sliceValues(source);
    const count = Math.min(slice.length, values.length);

    for (let index = 0; index < count; index++) setIndex(destination, index, values[index]!);
    return count;
  }

  private deleteMap(value: Value, key: Value): void {
    assertComparable(key);
    if (value.kind === "nil") return;
    if (value.kind !== "map") invalid("delete target is not map", "delete");
    (value.value as TypedMap).delete(key);
  }

  private clear(value: Value): void {
    if (value.kind === "nil") return;
    if (value.kind === "map") {
      (value.value as TypedMap).clear();
    } else if (value.kind === "slice") {
      const slice = value.value as SliceValue;
      const element = this.elementType(value.type);
      for (let index = 0; index < slice.length; index++) setIndex(value, index, zero(element));
    } else invalid("clear target is not map or slice", "clear");
  }

  private mapIterInit(frame: Frame, local: number, value: Value): void {
    const map = value.kind === "nil" ? undefined : (value.value as TypedMap);
    const iterators = this.mapIterators(frame);
    const previous = iterators[local];
    const bytes = BigInt(STORAGE_COST.control_record + (map?.size ?? 0) * 8);
    const reservation = this.reserveControl(bytes);
    let resident: { release(): void } | undefined;
    let entries: Uint32Array;
    try {
      resident = this.reserveResident(bytes);
      entries = map?.snapshot() ?? new Uint32Array();
    } catch (error) {
      resident?.release();
      reservation.abort();
      throw error;
    }
    const memory = reservation.commit();
    if (previous) this.releaseMapIterator(previous);
    iterators[local] = {
      map,
      entries,
      offset: 0,
      memory,
      resident,
    };
  }

  private mapIterNext(frame: Frame, instruction: PreparedInstruction): Value[] {
    const local = instruction.iteratorLocal;
    if (local === undefined) invalid("map iterator local is unavailable", "map_iter_next");
    const iterator = frame.mapIterators?.[local];
    if (!iterator) invalid("map iterator is not initialized", "map_iter_next");
    while (iterator.offset < iterator.entries.length) {
      const index = iterator.entries[iterator.offset++]!;
      const generation = iterator.entries[iterator.offset++]!;
      const current = iterator.map?.entry(index, generation);
      if (current) return [current.key, current.value, boolValue(frame.fn.module.registry, true)];
    }
    const currentInstruction = frame.fn.instructions[frame.pc - 1]!;
    return [
      zero(this.outputType(frame, currentInstruction.operands.outputs[0]!)),
      zero(this.outputType(frame, currentInstruction.operands.outputs[1]!)),
      boolValue(frame.fn.module.registry, false),
    ];
  }

  private addressOf(frame: Frame, plan: PreparedAddressPlan): Value {
    const address = this.resolveAddress(frame, plan);
    const type = this.dynamicType(frame.fn.module.registry, {
      kind: Kind.Pointer,
      elem: plan.targetType,
    });
    return { type, kind: "pointer", value: address };
  }

  private resolveAddress(frame: Frame, plan: PreparedAddressPlan): Address {
    let address: Address;
    if (plan.kind === "local") address = { root: this.localCell(frame, plan.index), path: [] };
    else if (plan.kind === "upvalue") address = frame.upvalues[plan.index]!;
    else if (plan.kind === "global")
      address = { root: frame.fn.module.globals[plan.index]!, path: [] };
    else address = { root: plan.module!.globals[plan.index]!, path: [] };
    for (const segment of plan.path) {
      if (segment.kind === "field") {
        let current = dereference(address!);
        if (current.kind === "interface") current = current.value as Value;
        if (
          current.kind === "nil" &&
          current.type.registry.underlying(current.type).ref.kind === Kind.Pointer
        )
          fail("nil pointer dereference", "address", "panic");
        if (current.kind === "pointer") {
          address = current.value as Address;
        }
        address = advanceAddress(address!, { kind: "field", name: segment.field });
      } else if (segment.kind === "index") {
        let index = asIndex(localValue(this.frameLocal(frame, segment.local)));
        let current = dereference(address!);
        if (current.kind === "pointer") {
          address = current.value as Address;
          current = dereference(address);
        }
        if (current.kind === "slice") {
          const slice = current.value as SliceValue;
          if (index >= slice.length) fail("slice index out of range", "address", "panic");
          address = slice.storage;
          index += slice.start;
        }
        address = advanceAddress(address!, { kind: "index", index });
      } else {
        const current = dereference(address!);
        if (current.kind !== "pointer") fail("nil pointer dereference", "address", "panic");
        address = current.value as Address;
      }
    }
    return address!;
  }

  private assertType(value: Value, type: RuntimeType): Value | undefined {
    const dynamic = value.kind === "interface" ? (value.value as Value) : value;
    if (value.kind === "nil" && isInterfaceType(value.type)) return undefined;
    if (type.registry.identical(dynamic.type, type)) return cloneValue(dynamic);
    if (isInterfaceType(type) && implementsInterface(dynamic.type, type))
      return { type, kind: "interface", value: cloneValue(dynamic) };
    return undefined;
  }

  private coerce(value: Value, type: RuntimeType): Value {
    if (type.registry.identical(value.type, type)) return { ...cloneValue(value), type };
    if (isInterfaceType(type)) {
      let dynamic = value;
      if (value.kind === "interface") dynamic = value.value as Value;
      if (value.kind === "nil" && isInterfaceType(value.type)) return nilValue(type);
      if (!implementsInterface(dynamic.type, type))
        invalid("dynamic type does not implement interface", "assignment");
      return { type, kind: "interface", value: cloneValue(dynamic) };
    }
    if (value.kind === "nil" && isInterfaceType(value.type)) return zero(type);
    const source = value.type.registry.underlying(value.type);
    const destination = type.registry.underlying(type);
    if (
      source.registry.identical(source, destination) ||
      (source.ref.kind === destination.ref.kind &&
        source.ref.kind !== Kind.Primitive &&
        source.ref.kind !== Kind.Named)
    )
      return { ...cloneValue(value), type };
    if (value.kind === "function" && destination.ref.kind === Kind.Function)
      return { ...cloneValue(value), type };
    invalid("value is not assignable", "assignment");
  }

  /**
   * Storage writers already establish value ownership. Avoid materializing an
   * intermediate clone when the prepared destination has the exact type.
   */
  private coerceForStorage(value: Value, type: RuntimeType): Value {
    return value.type.registry.identical(value.type, type) ? value : this.coerce(value, type);
  }

  private convertValue(value: Value, type: RuntimeType): Value {
    if (isInterfaceType(type) || value.kind === "function") return this.coerce(value, type);
    const target = type.registry.underlying(type);
    const source = value.type.registry.underlying(value.type);
    if (
      target.ref.kind === Kind.Pointer &&
      source.ref.kind === Kind.Pointer &&
      (value.kind === "pointer" || value.kind === "nil")
    )
      return { ...cloneValue(value), type };
    if (target.ref.kind === Kind.Array && source.ref.kind === Kind.Slice) {
      const n = target.dynamic?.length ?? target.registry.node(target)?.length ?? 0;
      if ((value.kind === "nil" ? 0 : (value.value as SliceValue).length) < n)
        fail("slice is too short for array conversion", "convert", "panic");
      return {
        type,
        kind: "array",
        value: Array.from({ length: n }, (_, i) => cloneValue(indexValue(value, i))),
      };
    }
    if (target.ref.kind === Kind.Pointer && source.ref.kind === Kind.Slice) {
      const element = type.registry.element(target);
      const array = element?.registry.underlying(element);
      const node = array?.dynamic ?? (array && array.registry.node(array));
      if (element && node?.kind === Kind.Array) {
        const length = node.length ?? 0;
        const slice = value.kind === "nil" ? undefined : (value.value as SliceValue);
        if ((slice?.length ?? 0) < length)
          fail("slice is too short for array pointer conversion", "convert", "panic");
        if (!slice) return nilValue(type);
        return {
          type,
          kind: "pointer",
          value: advanceAddress(slice.storage, {
            kind: "arrayView",
            start: slice.start,
            length,
            type: element,
          }),
        };
      }
    }
    return convert(value, type, (backing) => this.managedCell(backing));
  }

  private assignableType(source: RuntimeType, target: RuntimeType): boolean {
    if (source.registry.identical(source, target)) return true;
    if (isInterfaceType(target)) return implementsInterface(source, target);
    if (source.ref.kind === Kind.Named && target.ref.kind === Kind.Named) return false;
    const a = source.registry.underlying(source),
      b = target.registry.underlying(target);
    if (a.registry.identical(a, b)) return true;
    if (a.ref.kind !== Kind.Waitable || b.ref.kind !== Kind.Waitable) return false;
    const direction = a.dynamic?.direction ?? a.registry.node(a)?.direction;
    return direction === 1 && a.registry.identical(this.elementType(a), this.elementType(b));
  }

  private methodOwner(type: RuntimeType, program?: Program): RuntimeType {
    type = program?.materializedType(type) ?? type;
    const underlying = type.registry.underlying(type);
    if (underlying.ref.kind === Kind.Pointer) {
      const element = underlying.registry.element(underlying);
      if (element && !isInterfaceType(element))
        return program?.materializedType(element) ?? element;
    }
    return type;
  }

  private typeDispatch(frame: Frame, plan: PreparedTypeDispatch): void {
    const value = localValue(this.frameLocal(frame, plan.subject));
    const dynamic = value.kind === "interface" ? (value.value as Value) : value;
    for (const candidate of plan.cases) {
      if (
        (value.kind === "nil" && !candidate.type) ||
        (value.kind !== "nil" && candidate.type && this.assertType(dynamic, candidate.type))
      ) {
        if (candidate.binding !== undefined) {
          this.setLocal(
            frame,
            candidate.binding,
            candidate.original ? cloneValue(value) : cloneValue(dynamic),
          );
        }
        frame.pc = candidate.target;
        return;
      }
    }
    if (plan.defaultBinding !== undefined)
      this.setLocal(frame, plan.defaultBinding, cloneValue(value));
    frame.pc = plan.defaultTarget;
  }

  private getPath(declaredType: RuntimeType, source: Value, fields: readonly number[]): Value {
    let value = source;
    let type = declaredType;
    for (const index of fields) {
      type = type.registry.underlying(type);
      while (type.ref.kind === Kind.Pointer) {
        if (value.kind !== "pointer") fail("nil pointer dereference", "get_path", "panic");
        value = dereference(value.value as Address);
        type = this.elementType(type);
        type = type.registry.underlying(type);
      }
      const node = type.registry.node(type);
      const field = node?.fields[index];
      if (!field) invalid(`field path is invalid at index ${index}`, "get_path");
      value = fieldValue(value, field.name);
      type = type.registry.runtime(field.type);
    }
    return cloneValue(value);
  }

  private loadExport(frame: Frame, module: PreparedModule, exported: PreparedExport): Value {
    if (exported.kind === "const")
      return cloneValue(
        module.constants[requiredIndex(module.constantIndexes, exported.id, "constant")]!,
      );
    if (exported.kind === "global")
      return cloneValue(
        module.globals[requiredIndex(module.globalIndexes, exported.id, "global")]!.read(),
      );
    if (exported.kind === "function")
      return {
        type:
          exported.type ??
          frame.fn.module.registry.runtime({
            kind: Kind.Function,
            primitive: 0,
            named: emptyKey(),
            node: "",
          }),
        kind: "function",
        value: {
          module: module.path,
          function: exported.id,
          captures: [],
          revision: frame.revision.generation,
        } satisfies FunctionValue,
      };
    invalid("unsupported export kind", "load_export");
  }

  private initializeModule(task: Task, caller: Frame, modulePath: string): void {
    if (caller.revision.initialized.has(modulePath) || caller.revision.initializing.has(modulePath))
      return;
    const module = caller.revision.program.module(modulePath);
    if (!module) invalid("unknown module", modulePath);
    const fn = module.functions.get("fn.init");
    if (!fn) {
      caller.revision.initialized.add(modulePath);
      return;
    }
    caller.revision.initializing.add(modulePath);
    const frame = this.createFrame(fn, caller.revision, [], [], [], false);
    frame.initializing = modulePath;
    this.pushFrame(task, frame);
  }

  private spawn(task: Task, frame: Frame, instruction: PreparedInstruction, inputs: Value[]): void {
    const maxTasks = this.options.limits?.maxTasks ?? 256;
    if (this.tasks.size >= maxTasks)
      throw new VMError("task limit exceeded", "task_limit", "scheduler");
    let fnValue: FunctionValue;
    let args = inputs;
    if (!instruction.callTarget) {
      const value = inputs[0];
      if (!value || value.kind !== "function") fail("spawn of nil function", "spawn", "panic");
      fnValue = value.value as FunctionValue;
      args = inputs.slice(1);
    } else {
      const target = instruction.callTarget;
      fnValue = {
        module: target.module.path,
        function: target.id,
        captures: [],
        revision: frame.revision.generation,
      };
    }
    const revision = this.functionRevision(fnValue);
    const fn = revision.program.function(fnValue.module, fnValue.function);
    this.createTask(task.scope, fn, args, fnValue.captures, revision);
  }

  private trySend(channelValue: Value, value: Value): boolean {
    const channel = this.channel(channelValue);
    if (channel.closed) fail("send on closed channel", "send", "panic");
    const receiverIndex = channel.receivers.findIndex(
      (id) => this.tasks.get(id)?.state === "blocked",
    );
    if (receiverIndex >= 0) {
      const receiver = this.tasks.get(channel.receivers[receiverIndex]!)!;
      const blocked = receiver.blocked;
      if (blocked?.kind === "receive") {
        const frame = receiver.frames[receiver.frames.length - 1]!;
        const values = blocked.reflected
          ? [
              this.reflectValue(
                frame,
                this.outputType(frame, blocked.outputs[0]!),
                this.ownedView(value),
              ),
              boolValue(frame.fn.module.registry, true),
              stringValue(frame.fn.module.registry, new Uint8Array()),
              boolValue(frame.fn.module.registry, true),
            ]
          : [cloneValue(value)];
        if (blocked.receiveOK && !blocked.reflected)
          values.push(boolValue(frame.fn.module.registry, true));
        this.outputs(frame, blocked.outputs, values);
        channel.receivers.splice(receiverIndex, 1);
        this.unblock(receiver);
      }
      this.wakeSelects();
      return true;
    }
    if (channel.queue.length < channel.capacity) {
      const queued = cloneValue(value);
      channel.queue.push(queued);

      this.wakeSelects();
      return true;
    }
    return false;
  }

  private send(task: Task, channelValue: Value, value: Value): void {
    if (this.trySend(channelValue, value)) return;
    const channel = this.channel(channelValue);
    const queued = this.managedCell(value);
    channel.senders.push({ task: task.id, value: queued });

    this.block(task, { kind: "send", channel, value: queued });
    this.wakeSelects();
  }

  private receive(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    channelValue: Value,
    receiveOK: boolean,
  ): void {
    const channel = this.channel(channelValue);
    const received = this.tryReceive(channelValue);
    if (received) {
      const values = [received[0]];
      if (receiveOK) values.push(boolValue(frame.fn.module.registry, received[1]));
      this.outputs(frame, instruction.operands.outputs, values);
      return;
    }
    if (channel.closed) {
      const values = [zero(this.channelElement(channelValue.type))];
      if (receiveOK) values.push(boolValue(frame.fn.module.registry, false));
      this.outputs(frame, instruction.operands.outputs, values);
      return;
    }
    channel.receivers.push(task.id);
    this.block(task, {
      kind: "receive",
      channel,
      outputs: instruction.operands.outputs,
      receiveOK,
    });
    this.wakeSelects();
  }

  private tryReceive(channelValue: Value): [Value, boolean] | undefined {
    const channel = this.channel(channelValue);
    if (channel.queue.length) {
      const sender = channel.senders[0];
      const value = channel.queue.shift(sender?.value.read())!;
      if (sender) {
        channel.senders.shift();
        const task = this.tasks.get(sender.task);
        if (task) {
          this.unblock(task);
        }
      }

      this.wakeSelects();
      return [value, true];
    }
    const sender = channel.senders.shift();
    if (sender) {
      this.allocationRoots.push(sender.value.managedHandle!);
      const task = this.tasks.get(sender.task);
      if (task) {
        this.unblock(task);
      }

      this.wakeSelects();
      return [sender.value.read(), true];
    }
    if (channel.closed) return [zero(this.channelElement(channelValue.type)), false];
    return undefined;
  }

  private canReceive(value: Value): boolean {
    if (value.kind === "nil") return false;
    const channel = this.channel(value);
    return channel.closed || channel.queue.length > 0 || channel.senders.length > 0;
  }

  private canSend(value: Value): boolean {
    if (value.kind === "nil") return false;
    const channel = this.channel(value);
    return (
      !channel.closed && (channel.queue.length < channel.capacity || channel.receivers.length > 0)
    );
  }

  private closeChannel(value: Value): void {
    const channel = this.channel(value);
    if (channel.closed) fail("close of closed channel", "close", "panic");
    channel.closed = true;
    for (const id of channel.receivers.splice(0)) {
      const task = this.tasks.get(id);
      const blocked = task?.blocked;
      if (task && blocked?.kind === "receive") {
        const frame = task.frames[task.frames.length - 1]!;
        const element = zero(this.channelElement(value.type));
        const values = blocked.reflected
          ? [
              this.reflectValue(
                frame,
                this.outputType(frame, blocked.outputs[0]!),
                this.ownedView(element),
              ),
              boolValue(frame.fn.module.registry, false),
              stringValue(frame.fn.module.registry, new Uint8Array()),
              boolValue(frame.fn.module.registry, true),
            ]
          : [element];
        if (blocked.receiveOK && !blocked.reflected)
          values.push(boolValue(frame.fn.module.registry, false));
        this.outputs(frame, blocked.outputs, values);
        this.unblock(task);
      }
    }
    for (const sender of channel.senders.splice(0)) {
      const senderTask = this.tasks.get(sender.task);
      if (senderTask)
        this.failTask(senderTask, new VMError("send on closed channel", "panic", "send"));
    }
  }

  private channel(value: Value): Channel {
    if (value.kind === "nil")
      fail("operation on nil channel would block forever", "channel", "deadlock");
    if (value.kind !== "channel") invalid("expected channel", "channel");
    return value.value as Channel;
  }

  private channelElement(type: RuntimeType): RuntimeType {
    return this.elementType(type);
  }

  private block(task: Task, blocked: NonNullable<Task["blocked"]>): void {
    task.state = "blocked";
    task.blocked = blocked;
  }

  private releaseBlocked(task: Task): void {
    const blocked = task.blocked;
    if (!blocked) return;
    if (blocked.kind === "reflectSelect") blocked.memory?.release();
    if (blocked.kind === "ffi") {
      const pending = this.pendingHost.get(blocked.id);
      if (pending && !pending.cancelSent) {
        pending.cancelSent = true;
        this.pendingFfiBytes -= pending.requestBytes + pending.reserved;
        pending.requestBytes = pending.reserved = 0;
        this.pendingActions.push({ kind: "cancel", id: blocked.id });
      }
    }
    delete task.blocked;
  }

  private unblock(task: Task): void {
    if (task.state !== "blocked") return;
    const frame = task.frames[task.frames.length - 1];
    if (frame) delete frame.rootPC;
    task.state = "runnable";
    delete task.blocked;
    this.runnable.push(task.id);
  }

  private select(task: Task, frame: Frame, instruction: PreparedInstruction): void {
    const cases = instruction.selectCases!;
    for (let index = 0; index < cases.length; index++) {
      const selected = cases[index]!;
      const channelIndex = selected.channel;
      const channelValue = localValue(this.frameLocal(frame, channelIndex));
      if (selected.send !== undefined) {
        if (!this.canSend(channelValue)) continue;
        const sendIndex = selected.send;
        this.send(task, channelValue, localValue(this.frameLocal(frame, sendIndex)));
      } else {
        if (!this.canReceive(channelValue)) continue;
        const received = this.tryReceive(channelValue)!;
        if (selected.value !== undefined) {
          const local = selected.value;
          this.setLocal(frame, local, received[0]);
        }
        if (selected.ok !== undefined) {
          const local = selected.ok;
          this.setLocal(frame, local, boolValue(frame.fn.module.registry, received[1]));
        }
      }
      this.setLocal(
        frame,
        instruction.selectIndex!,
        intValue(frame.fn.module.registry, BigInt(index)),
      );
      return;
    }
    if (this.pairSelect(task, frame, instruction, cases)) return;
    if (instruction.selectDefault) {
      this.setLocal(frame, instruction.selectIndex!, intValue(frame.fn.module.registry, -1n));
      return;
    }
    frame.pc--;
    this.block(task, { kind: "select" });
  }

  private wakeSelects(): void {
    for (const task of [...this.tasks.values()]) {
      if (task.blocked?.kind === "select") this.unblock(task);
      else if (task.blocked?.kind === "reflectSelect") {
        const blocked = task.blocked;
        const frame = task.frames[task.frames.length - 1]!;
        for (const item of blocked.cases) {
          if (item.channel) this.allocationRoots.push(item.channel.managedHandle!);
          if (item.send) this.allocationRoots.push(item.send.managedHandle!);
        }
        delete task.blocked;
        task.state = "runnable";
        if (this.completeReflectSelect(frame, blocked.outputs, blocked.cases)) {
          blocked.memory?.release();
          this.runnable.push(task.id);
        } else {
          task.state = "blocked";
          task.blocked = blocked;
        }
      }
    }
  }

  private completeReflectSelect(
    frame: Frame,
    outputs: readonly number[],
    cases: ReflectedSelectCase[],
  ): boolean {
    const selected = (index: number, value: Value | undefined, ok: boolean): boolean => {
      this.outputs(frame, outputs, [
        intValue(frame.fn.module.registry, BigInt(index)),
        value
          ? this.reflectValue(frame, this.outputType(frame, outputs[1]!), this.ownedView(value))
          : zero(this.outputType(frame, outputs[1]!)),
        boolValue(frame.fn.module.registry, ok),
        stringValue(frame.fn.module.registry, new Uint8Array()),
        boolValue(frame.fn.module.registry, true),
      ]);
      return true;
    };
    for (const item of cases) {
      if (!item.channel || item.default) continue;
      if (item.receive) {
        const received = this.tryReceive(item.channel.read());
        if (received) return selected(item.index, received[0], received[1]);
      } else if (item.send && this.trySend(item.channel.read(), item.send.read())) {
        return selected(item.index, undefined, false);
      }
    }
    const fallback = cases.find((item) => item.default);
    return fallback ? selected(fallback.index, undefined, false) : false;
  }

  private pairSelect(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    cases: readonly PreparedSelectCase[],
  ): boolean {
    for (let index = 0; index < cases.length; index++) {
      const selected = cases[index]!;
      const channelValue = localValue(this.frameLocal(frame, selected.channel));
      if (channelValue.kind !== "channel" || (channelValue.value as Channel).capacity !== 0)
        continue;
      for (const other of this.tasks.values()) {
        if (other.id === task.id || other.blocked?.kind !== "select") continue;
        const otherFrame = other.frames[other.frames.length - 1]!;
        const otherInstruction = otherFrame.fn.instructions[otherFrame.pc];
        if (!otherInstruction || otherInstruction.opcode !== Opcode.select) continue;
        const otherCases = otherInstruction.selectCases!;
        for (let otherIndex = 0; otherIndex < otherCases.length; otherIndex++) {
          const candidate = otherCases[otherIndex]!;
          if ((selected.send !== undefined) === (candidate.send !== undefined)) continue;
          const otherChannel = localValue(this.frameLocal(otherFrame, candidate.channel));
          if (otherChannel.kind !== "channel" || otherChannel.value !== channelValue.value)
            continue;
          const senderFrame = selected.send !== undefined ? frame : otherFrame;
          const sender = selected.send !== undefined ? selected : candidate;
          const receiverFrame = selected.send !== undefined ? otherFrame : frame;
          const receiver = selected.send !== undefined ? candidate : selected;
          const sent = localValue(this.frameLocal(senderFrame, sender.send!));
          if (receiver.value !== undefined)
            this.setLocal(receiverFrame, receiver.value, cloneValue(sent));
          if (receiver.ok !== undefined)
            this.setLocal(
              receiverFrame,
              receiver.ok,
              boolValue(receiverFrame.fn.module.registry, true),
            );
          this.setLocal(
            frame,
            instruction.selectIndex!,
            intValue(frame.fn.module.registry, BigInt(index)),
          );
          this.setLocal(
            otherFrame,
            otherInstruction.selectIndex!,
            intValue(otherFrame.fn.module.registry, BigInt(otherIndex)),
          );
          otherFrame.pc++;
          this.unblock(other);
          return true;
        }
      }
    }
    return false;
  }

  private callFFI(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    inputs: Value[],
  ): void {
    const binding = instruction.hostImport;
    const route = binding?.route ?? textDecoder.decode(expectBytes(inputs[0]!, instruction.name));
    const invocation: HostInvocation | undefined = binding
      ? {
          name: binding.name,
          contractHash: binding.contractHash,
          receiverHash: binding.receiverHash,
          ownership: binding.ownership,
          lease: inputs[0]!.value as bigint,
          epoch: inputs[1]!.value as bigint,
          object: inputs[2]!.value as bigint,
          timeoutNanos: inputs[3]!.value as bigint,
        }
      : undefined;
    const input = inputs[inputs.length - 1]!;
    const length =
      input.kind === "nil"
        ? 0
        : input.kind === "slice"
          ? (input.value as SliceValue).length
          : invalid("expected byte slice", "ffi");
    const requestBytes = textEncoder.encode(route).length + length;
    if (requestBytes > this.maxInputBytes - this.pendingFfiBytes)
      fail("FFI payload exceeds limit", "call_import", "ffi_limit");
    if (this.pendingHost.size + this.timers.size >= (this.options.limits?.maxPendingEvents ?? 1024))
      fail("pending FFI call limit exceeded", "call_import", "ffi_limit");
    const memory = this.reserveControl(BigInt(STORAGE_COST.control_record)).commit();
    this.pendingFfiBytes += requestBytes;
    let payload: Uint8Array;
    try {
      payload = this.bytesFromSlice(input);
    } catch (error) {
      this.pendingFfiBytes -= requestBytes;
      memory.release();
      throw error;
    }
    const id = this.nextHostCall++;
    this.ffiCalls++;
    this.ffiBytes += BigInt(payload.length);
    this.pendingHost.set(id, {
      requestBytes,
      reserved: 0,
      task: task.id,
      outputs: instruction.operands.outputs,
      resultType: this.outputType(frame, instruction.operands.outputs[0]!),
      memory,
    });
    this.pendingActions.push({
      kind: "call",
      id,
      route,
      ...(invocation ? { invocation } : {}),
      payload,
    });
    this.block(task, { kind: "ffi", id });
  }

  reserveReply(id: number, want: number): number {
    const pending = this.pendingHost.get(id);
    if (
      !pending ||
      pending.reply ||
      pending.cancelSent ||
      pending.reserved ||
      !Number.isSafeInteger(want) ||
      want <= 0
    )
      return 0;
    pending.reserved = Math.min(
      want,
      this.maxHostResultBytes,
      this.maxInputBytes - this.pendingFfiBytes,
    );
    this.pendingFfiBytes += pending.reserved;
    return pending.reserved;
  }
  complete(id: number, payload: Uint8Array, error?: string, unavailable = false): void {
    const pending = this.pendingHost.get(id);
    if (!pending) return;
    if (pending.reply) return;
    this.pendingFfiBytes -= pending.reserved;
    if (
      payload.byteLength >
      Math.min(this.maxHostResultBytes, this.maxInputBytes - this.pendingFfiBytes)
    )
      error = "FFI response byte limit exceeded";
    if (error !== undefined || pending.cancelSent) payload = new Uint8Array();
    pending.reserved = payload.byteLength;
    this.pendingFfiBytes += pending.reserved;
    pending.reply =
      error === undefined
        ? { payload: Uint8Array.from(payload) }
        : { payload: Uint8Array.from(payload), error, unavailable };
    this.processHostReply(id, pending);
  }

  private processHostReply(id: number, pending: PendingHostCall): void {
    const reply = pending.reply;
    if (!reply) return;
    const task = this.tasks.get(pending.task);
    if (!task || task.state !== "blocked") {
      this.pendingHost.delete(id);
      this.pendingFfiBytes -= pending.requestBytes + pending.reserved;
      pending.replyMemory?.release();
      delete pending.replyMemory;
      pending.memory.release();
      this.pendingActions.push({ kind: "decision", id, accepted: false });
      return;
    }
    let materializationError: VMError | undefined;
    try {
      if (!pending.replyMemory)
        pending.replyMemory = this.reserveControl(BigInt(reply.payload.byteLength)).commit();
      const frame = task.frames[task.frames.length - 1]!;
      const status = reply.error ? (reply.unavailable ? 1n : 2n) : 0n;
      const value = this.byteSlice(pending.resultType, reply.payload);
      this.outputs(frame, pending.outputs, [
        value,
        stringValue(frame.fn.module.registry, textEncoder.encode(reply.error ?? "")),
        intValue(frame.fn.module.registry, status),
      ]);
    } catch (error) {
      // Allocation helpers already collect and retry before returning a
      // terminal failure. A ready reply must reach a decision even when its
      // payload cannot fit; polling must not replay the host call or retry
      // the same permanent quota failure indefinitely.
      materializationError = toVMError(error);
    }
    this.pendingHost.delete(id);
    this.pendingFfiBytes -= pending.requestBytes + pending.reserved;
    pending.replyMemory?.release();
    delete pending.replyMemory;
    pending.memory.release();
    this.pendingActions.push({
      kind: "decision",
      id,
      accepted: materializationError === undefined && !reply.error,
    });
    if (materializationError) this.failTask(task, materializationError);
    else this.unblock(task);
    delete pending.reply;
  }

  decisionDone(_id: number): void {}
  hostClosed(): void {}

  actions(): VMAction[] {
    return this.pendingActions.splice(0);
  }

  private byteSlice(type: RuntimeType, bytes: Uint8Array): Value {
    const storage = this.managedCell({ type, kind: "bytes", value: Uint8Array.from(bytes) });
    return {
      type,
      kind: "slice",
      value: {
        storage: { root: storage, path: [] },
        start: 0,
        length: bytes.length,
        capacity: bytes.length,
      } satisfies SliceValue,
    };
  }

  private bytesFromSlice(value: Value): Uint8Array {
    if (value.kind === "nil") return new Uint8Array();
    if (value.kind === "string" || value.kind === "bytes")
      return Uint8Array.from(value.value as Uint8Array);
    if (value.kind !== "slice") invalid("expected byte slice", "bytes");
    const slice = value.value as SliceValue;
    const backing = dereference(slice.storage);
    if (backing.kind === "bytes")
      return (backing.value as Uint8Array).slice(slice.start, slice.start + slice.length);
    return Uint8Array.from(this.sliceValues(value).map((item) => Number(item.value as bigint)));
  }

  private hostImport(
    frame: Frame,
    instruction: PreparedInstruction,
    id: string,
    inputs: Value[],
  ): void {
    const output = (...values: Value[]) =>
      this.outputs(frame, instruction.operands.outputs, values);
    switch (id) {
      case "host.clock_wall_v1": {
        const now = this.clockOffset + BigInt(Math.floor(performance.now() * 1_000_000));
        const nanos = ((now % 1_000_000_000n) + 1_000_000_000n) % 1_000_000_000n;
        output(
          {
            type: this.outputType(frame, instruction.operands.outputs[0]!),
            kind: "int",
            value: (now - nanos) / 1_000_000_000n,
          },
          {
            type: this.outputType(frame, instruction.operands.outputs[1]!),
            kind: "int",
            value: nanos,
          },
        );
        return;
      }
      case "host.entropy_read_v1": {
        const destination =
          inputs[0]!.kind === "nil"
            ? { bytes: new Uint8Array(), length: 0, offset: 0, commit: undefined }
            : this.byteSliceView(inputs[0]!);
        if (!destination) invalid("random destination is not a byte slice", id);
        const bytes = destination.bytes.subarray(
          destination.offset,
          destination.offset + destination.length,
        );
        const scratch = new Uint8Array(Math.min(bytes.length, 65536));
        let count = 0;
        let failure: string | undefined;
        try {
          while (count < bytes.length) {
            const chunk = scratch.subarray(0, Math.min(scratch.length, bytes.length - count));
            crypto.getRandomValues(chunk);
            bytes.set(chunk, count);
            count += chunk.length;
          }
        } catch (error) {
          failure = String(error);
        }
        destination.commit?.();
        output(
          intValue(frame.fn.module.registry, BigInt(count)),
          stringValue(frame.fn.module.registry, textEncoder.encode(failure ?? "")),
          boolValue(frame.fn.module.registry, failure === undefined),
        );
        return;
      }
      default:
        invalid("unknown host import", id);
    }
  }

  private mutex(value: Value): TypedChannel {
    if (value.kind !== "pointer") invalid("mutex state requires an address", "mutex");
    const address = value.value as Address;
    let state = dereference(address);
    if (state.kind === "nil") {
      state = { type: state.type, kind: "channel", value: this.createChannel(state.type, 1) };
      assign(address, state);
    }
    return this.channel(state);
  }

  private executeReflection(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    inputs: Value[],
  ): void {
    const { code, name } = instruction.reflection!;
    const output = (...values: Value[]) =>
      this.outputs(frame, instruction.operands.outputs, values);
    const success = (...values: Value[]) =>
      output(
        ...values,
        stringValue(frame.fn.module.registry, new Uint8Array()),
        boolValue(frame.fn.module.registry, true),
      );
    switch (code) {
      case ReflectOp.collection_size: {
        const value = this.dynamicValue(inputs[0]!);
        const kind = value && value.type.registry.underlying(value.type).ref.kind;
        const capacity = inputs[1]!.value === true;
        if (!value || (kind !== Kind.Waitable && (capacity || kind !== Kind.Map)))
          fail("expected map length or channel size", instruction.name, "panic");
        this.outputOne(
          frame,
          instruction,
          intValue(frame.fn.module.registry, BigInt(this.measureLength(value, capacity))),
        );
        return;
      }
      case ReflectOp.map_lookup:
      case ReflectOp.map_entry_ids:
      case ReflectOp.map_read_entry: {
        const object = this.dynamicValue(inputs[0]!);
        if (!object || object.type.registry.underlying(object.type).ref.kind !== Kind.Map)
          fail("expected map", instruction.name, "panic");
        const map = object.kind === "map" ? (object.value as TypedMap) : undefined;
        const registry = frame.fn.module.registry;
        if (code === ReflectOp.map_entry_ids) {
          const type = this.outputType(frame, instruction.operands.outputs[0]!);
          const ids = map?.snapshot() ?? [];
          const element = this.elementType(type);
          const items: Value[] = [];
          for (let i = 0; i < ids.length; i += 2)
            items.push({
              type: element,
              kind: "uint",
              value: (BigInt(ids[i + 1]!) << 32n) | BigInt(ids[i]!),
            });
          this.outputOne(frame, instruction, this.sliceFromValues(type, items));
        } else if (code === ReflectOp.map_lookup) {
          const key = this.dynamicValue(inputs[1]!) ?? inputs[1]!;
          const underlying = object.type.registry.underlying(object.type);
          const keyType =
            underlying.dynamic?.key ??
            underlying.registry.runtime(underlying.registry.node(underlying)!.key!);
          const [item, found] = this.loadIndex(object, this.coerce(key, keyType));
          this.outputTwo(
            frame,
            instruction,
            this.coerce(item, inputs[0]!.type),
            boolValue(registry, found),
          );
        } else {
          const id = inputs[1]!.value as bigint;
          const entry = map?.entry(Number(id & 0xffffffffn), Number(id >> 32n));
          const box = (value: Value | undefined) =>
            value ? this.coerce(value, inputs[0]!.type) : nilValue(inputs[0]!.type);
          this.outputs(frame, instruction.operands.outputs, [
            box(entry?.key),
            box(entry?.value),
            boolValue(registry, !!entry),
          ]);
        }
        return;
      }
    }
    try {
      switch (code) {
        case ReflectOp.inspect_describe: {
          const value = this.dynamicValue(inputs[0]!);
          let type = value?.type;
          if (inputs[1]!.value) {
            type =
              type && type.registry.underlying(type).ref.kind === Kind.Pointer
                ? this.elementType(type)
                : undefined;
          }
          output(
            {
              type: this.outputType(frame, instruction.operands.outputs[0]!),
              kind: "uint",
              value: BigInt(type ? reflectKind(type) : 0),
            },
            boolValue(frame.fn.module.registry, !!type && typeComparable(type)),
            boolValue(frame.fn.module.registry, !value || value.kind === "nil"),
          );
          return;
        }
        case ReflectOp.inspect_element_implements: {
          const source = this.dynamicValue(inputs[0]!)?.type;
          const target = this.dynamicValue(inputs[1]!)?.type;
          const ok =
            source &&
            target &&
            source.registry.underlying(source).ref.kind === Kind.Pointer &&
            target.registry.underlying(target).ref.kind === Kind.Pointer &&
            implementsInterface(this.elementType(source), this.elementType(target));
          output(boolValue(frame.fn.module.registry, !!ok));
          return;
        }
        case ReflectOp.inspect_assign: {
          const target = this.dynamicValue(inputs[0]!);
          const source = this.dynamicValue(inputs[1]!);
          let assigned = false;
          if (target?.kind === "pointer") {
            const element = this.elementType(target.type);
            if (source ? this.assignableType(source.type, element) : isNilAssignable(element)) {
              assign(
                target.value as Address,
                source ? this.coerce(source, element) : zero(element),
              );
              assigned = true;
            }
          }
          output(boolValue(frame.fn.module.registry, assigned));
          return;
        }
        case ReflectOp.type_of: {
          const dynamic = this.dynamicValue(inputs[0]!);
          output(
            dynamic
              ? this.reflectType(
                  frame,
                  this.outputType(frame, instruction.operands.outputs[0]!),
                  dynamic.type,
                )
              : zero(this.outputType(frame, instruction.operands.outputs[0]!)),
          );
          return;
        }
        case ReflectOp.value_of: {
          const dynamic = this.dynamicValue(inputs[0]!);
          output(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              dynamic ? this.ownedView(dynamic) : this.invalidView(),
            ),
          );
          return;
        }
        case ReflectOp.same_reference: {
          const leftInput = inputs[0];
          const rightInput = inputs[1];
          if (!leftInput || !rightInput) fail("reflect: missing comparison input", name, "reflect");
          const left = this.reflectedView(leftInput);
          const right = this.reflectedView(rightInput);
          output(
            boolValue(frame.fn.module.registry, this.sameReference(left.current, right.current)),
          );
          return;
        }
        case ReflectOp.type_child: {
          const type = this.reflectedType(inputs[0]!);
          const parent = type.registry.underlying(type);
          const node = parent.registry.node(parent);
          const edge = asIndex(inputs[1]!);
          const index = asIndex(inputs[2]!);
          let child: RuntimeType | undefined;
          switch (edge) {
            case 0:
              child = parent.registry.element(parent);
              break;
            case 1:
              child =
                parent.dynamic?.key ?? (node?.key ? parent.registry.runtime(node.key) : undefined);
              break;
            case 4:
              child = runtimeFields(parent)[index]?.type;
              break;
            case 2:
              child = functionTypeSignature(parent)?.params[index];
              break;
            case 3:
              child = functionTypeSignature(parent)?.results[index];
              break;
          }
          if (!child) fail("reflect: invalid type child", name, "reflect");
          output(
            this.reflectType(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              child,
              this.reflectedOwner(inputs[0]!),
            ),
          );
          return;
        }
        case ReflectOp.assignable_to:
        case ReflectOp.convertible_to:
        case ReflectOp.implements: {
          const source = this.reflectedType(inputs[0]!);
          const target = this.reflectedType(inputs[1]!);
          const answer =
            code === ReflectOp.implements
              ? implementsInterface(source, target)
              : code === ReflectOp.assignable_to
                ? this.assignableType(source, target)
                : this.reflectConvertible(source, target);
          output(boolValue(frame.fn.module.registry, answer));
          return;
        }
        case ReflectOp.pointer_to:
        case ReflectOp.slice_of:
        case ReflectOp.array_of:
        case ReflectOp.map_of:
        case ReflectOp.chan_of:
        case ReflectOp.func_of:
        case ReflectOp.struct_of: {
          success(this.reflectConstructType(frame, instruction, inputs));
          return;
        }
        case ReflectOp.type_method: {
          success(
            this.reflectMethod(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.reflectedType(inputs[0]!),
              asIndex(inputs[1]!),
              this.reflectedOwner(inputs[0]!),
            ),
          );
          return;
        }
        case ReflectOp.zero:
        case ReflectOp.new:
        case ReflectOp.make_slice:
        case ReflectOp.make_map:
        case ReflectOp.make_chan: {
          const type = this.reflectedType(inputs[0]!);
          let value: Value;
          if (code === ReflectOp.new) {
            const root = this.managedCell(zero(type));
            value = {
              type: this.dynamicType(type.registry, { kind: Kind.Pointer, elem: type }),
              kind: "pointer",
              value: { root, path: [] } satisfies Address,
            };
          } else if (code === ReflectOp.make_slice) {
            if (asIndex(inputs[1]!) > asIndex(inputs[2]!))
              fail("reflect.MakeSlice: length exceeds capacity", name, "reflect");
            value = this.makeSlice(type, true, inputs.slice(1));
          } else if (code === ReflectOp.make_map) {
            const map = this.createMap(type);
            value = { type, kind: "map", value: map };
          } else if (code === ReflectOp.make_chan) {
            const channel = this.createChannel(type, asIndex(inputs[1]!));
            value = {
              type,
              kind: "channel",
              value: channel,
            };
          } else value = zero(type);
          const view: ReflectedView =
            code === ReflectOp.make_slice || code === ReflectOp.make_map
              ? {
                  target: { root: this.managedCell(value), path: [] },
                  current: value,
                  addressable: true,
                  settable: true,
                  interfaceable: true,
                  embeddedReadOnly: false,
                }
              : this.ownedView(value);
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              view,
            ),
          );
          return;
        }
        case ReflectOp.value_read_bool:
        case ReflectOp.value_read_int:
        case ReflectOp.value_read_int64:
        case ReflectOp.value_read_uint64:
        case ReflectOp.value_read_float64:
        case ReflectOp.value_read_complex128:
        case ReflectOp.value_read_string: {
          const current = this.reflectedView(inputs[0]!).current;
          if (!current) fail("reflect: read of invalid Value", name, "reflect");
          const property = asIndex(inputs[1]!);
          const expected = ["bool", "int", "uint", "float", "complex", "string"];
          let result: Value;
          if (property < 6 && current.kind === expected[property]) {
            const primitiveKind = [
              PrimitiveKind.PrimitiveBool,
              PrimitiveKind.PrimitiveInt64,
              PrimitiveKind.PrimitiveUint64,
              PrimitiveKind.PrimitiveFloat64,
              PrimitiveKind.PrimitiveComplex128,
              PrimitiveKind.PrimitiveString,
            ][property]!;
            result = { ...current, type: primitive(frame.fn.module.registry, primitiveKind) };
          } else if (property === 6 || property === 7) {
            result = intValue(
              frame.fn.module.registry,
              BigInt(this.measureLength(current, property === 7)),
            );
          } else if (property === 8)
            result = boolValue(frame.fn.module.registry, this.isZeroValue(current));
          else if (property === 9)
            result = boolValue(frame.fn.module.registry, current.kind === "nil");
          else if (property === 10)
            result = {
              type: primitive(frame.fn.module.registry, PrimitiveKind.PrimitiveUint64),
              kind: "uint",
              value: this.referenceID(current),
            };
          else fail("reflect: value does not support requested property", name, "reflect");
          const outputType = this.outputType(frame, instruction.operands.outputs[0]!);
          if (!outputType.registry.identical(outputType, result.type))
            fail("reflect: property result type mismatch", name, "reflect");
          success(result);
          return;
        }
        case ReflectOp.value_write: {
          const target = this.reflectedView(inputs[0]!);
          const source = this.dynamicValue(inputs[1]!);
          const property = asIndex(inputs[2]!);
          const expected = ["bool", "int", "uint", "float", "complex", "string"];
          if (!target.settable || !target.target || !target.current || !source)
            fail("reflect: value is not settable", name, "reflect");
          if (
            property >= expected.length ||
            target.current.kind !== expected[property] ||
            source.kind !== expected[property]
          )
            fail("reflect: scalar assignment kind mismatch", name, "reflect");
          assign(target.target, this.convertValue(source, target.current.type));
          success();
          return;
        }
        case ReflectOp.value_current: {
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.reflectedView(inputs[0]!),
            ),
          );
          return;
        }
        case ReflectOp.value_equal: {
          const left = this.reflectedView(inputs[0]!).current;
          const right = this.reflectedView(inputs[1]!).current;
          success(
            boolValue(
              frame.fn.module.registry,
              !left || !right ? left === right : guestEqual(left, right),
            ),
          );
          return;
        }
        case ReflectOp.value_elem:
        case ReflectOp.value_addr:
        case ReflectOp.value_index:
        case ReflectOp.value_field_by_index:
        case ReflectOp.value_slice:
        case ReflectOp.value_slice3: {
          const view = this.reflectViewOperation(instruction.reflection!, inputs);
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              view,
            ),
          );
          return;
        }
        case ReflectOp.value_clear: {
          const value = this.reflectedView(inputs[0]!).current;
          if (!value) fail("reflect: Clear of invalid Value", name, "reflect");
          this.clear(value);
          success();
          return;
        }
        case ReflectOp.value_byte_view:
        case ReflectOp.value_convert: {
          const view = this.reflectedView(inputs[0]!);
          if (!view.current) fail("reflect: Convert of invalid Value", name, "reflect");
          const type = this.reflectedType(inputs[1]!);
          if (code === ReflectOp.value_byte_view) {
            for (const t of [type, view.current.type]) {
              if (reflectKind(t) !== 23 || reflectKind(this.elementType(t)) !== 8)
                fail("reflect: invalid byte view", name, "reflect");
            }
          }
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.ownedView(
                code === ReflectOp.value_byte_view
                  ? { ...view.current, type }
                  : this.convertValue(view.current, type),
              ),
            ),
          );
          return;
        }
        case ReflectOp.value_set: {
          const target = this.reflectedView(inputs[0]!);
          const source = this.reflectedView(inputs[1]!).current;
          if (!target.settable || !target.target || !source)
            fail("reflect: value is not settable", name, "reflect");
          assign(target.target, this.coerce(source, dereference(target.target).type));
          success();
          return;
        }
        case ReflectOp.value_append:
        case ReflectOp.value_append_slice: {
          const target = this.reflectedView(inputs[0]!).current;
          if (!target) fail("reflect: append of invalid Value", name, "reflect");
          const element = this.elementType(target.type);
          if (code === ReflectOp.value_append_slice) {
            const source = this.reflectedView(inputs[1]!).current;
            if (
              !source ||
              source.type.registry.underlying(source.type).ref.kind !== Kind.Slice ||
              !element.registry.identical(element, this.elementType(source.type))
            )
              fail("reflect: AppendSlice requires matching slice element types", name, "reflect");
          }
          const values =
            code === ReflectOp.value_append
              ? this.sliceValues(inputs[1]!).map(
                  (item) =>
                    this.reflectedView(item).current ??
                    fail("reflect: invalid append value", name, "reflect"),
                )
              : this.sliceValues(
                  this.reflectedView(inputs[1]!).current ??
                    fail("reflect: invalid append slice", name, "reflect"),
                );
          for (let index = 0; index < values.length; index++) {
            const value = values[index]!;
            if (
              value.type.ref.kind === Kind.Named &&
              element.ref.kind === Kind.Named &&
              !element.registry.identical(element, value.type)
            )
              fail("reflect: append value is not assignable", name, "reflect");
            values[index] = this.coerce(value, element);
          }
          const appended = this.append(false, [target, ...values]);
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.ownedView(appended),
            ),
          );
          return;
        }
        case ReflectOp.value_copy: {
          const destination = this.reflectedView(inputs[0]!).current;
          const source = this.reflectedView(inputs[1]!).current;
          if (!destination || !source) fail("reflect: Copy of invalid Value", name, "reflect");
          const element = this.elementType(destination.type);
          const underlying = element.registry.underlying(element);
          const sourceType = source.type.registry.underlying(source.type);
          const validSource =
            sourceType.ref.kind === Kind.Primitive &&
            sourceType.ref.primitive === PrimitiveKind.PrimitiveString
              ? underlying.ref.kind === Kind.Primitive &&
                underlying.ref.primitive === PrimitiveKind.PrimitiveUint8
              : sourceType.ref.kind === Kind.Slice &&
                element.registry.identical(element, this.elementType(source.type));
          if (!validSource) fail("reflect: Copy requires matching element types", name, "reflect");
          success(intValue(frame.fn.module.registry, BigInt(this.copy(destination, source))));
          return;
        }
        case ReflectOp.value_set_len:
        case ReflectOp.value_set_cap:
        case ReflectOp.value_grow: {
          this.reflectResize(
            instruction.reflection!,
            this.reflectedView(inputs[0]!),
            asIndex(inputs[1]!),
          );
          success();
          return;
        }
        case ReflectOp.value_set_map_index: {
          const map = this.reflectedView(inputs[0]!).current;
          const key = this.reflectedView(inputs[1]!).current;
          const element = this.reflectedView(inputs[2]!);
          if (!map || !key || map.kind !== "map")
            fail("reflect: SetMapIndex of non-map Value", name, "reflect");
          if (!element.current) this.deleteMap(map, key);
          else this.storeIndex(map, key, element.current);
          success();
          return;
        }
        case ReflectOp.value_method: {
          const receiver = this.reflectedView(inputs[0]!).current;
          const methodValue = inputs[1]!;
          if (!receiver || methodValue.kind !== "struct")
            fail("reflect: invalid Method", name, "reflect");
          const callableValue = fieldValue(methodValue, "Func");
          const callableView = callableValue
            ? this.reflectedView(callableValue).current
            : undefined;
          const signature = fieldValue(methodValue, "Type");
          if (!callableView || callableView.kind !== "function" || !signature)
            fail("reflect: invalid Method", name, "reflect");
          const method = {
            function: callableView.value as FunctionValue,
            type: this.reflectedType(signature),
          };
          let boundType = method.type;
          if (method.type.dynamic) {
            const dynamic: DynamicType = { ...method.type.dynamic };
            if (method.type.dynamic.params) dynamic.params = method.type.dynamic.params.slice(1);
            else delete dynamic.params;
            boundType = this.dynamicType(method.type.registry, dynamic);
          }
          const callable: Value = {
            type: boundType,
            kind: "method",
            value: { ...method.function, receiver: cloneValue(receiver) } satisfies FunctionValue,
          };
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.ownedView(callable),
            ),
          );
          return;
        }
        case ReflectOp.make_func: {
          const type = this.reflectedType(inputs[0]!);
          const callback = valueFromInterface(inputs[1]!);
          if (callback.kind !== "function")
            fail("reflect.MakeFunc: callback is not callable", name, "reflect");
          const callable: Value = {
            type,
            kind: "dynamicFunction",
            value: { callback: callback.value as FunctionValue },
          };
          success(
            this.reflectValue(
              frame,
              this.outputType(frame, instruction.operands.outputs[0]!),
              this.ownedView(callable),
            ),
          );
          return;
        }
        case ReflectOp.value_try_recv:
        case ReflectOp.value_recv: {
          const channel = this.reflectedView(inputs[0]!).current;
          if (!channel) fail("reflect: receive on invalid Value", name, "reflect");
          const received = this.tryReceive(channel);
          if (received) {
            output(
              this.reflectValue(
                frame,
                this.outputType(frame, instruction.operands.outputs[0]!),
                this.ownedView(received[0]),
              ),
              boolValue(frame.fn.module.registry, received[1]),
              stringValue(frame.fn.module.registry, new Uint8Array()),
              boolValue(frame.fn.module.registry, true),
            );
          } else if (code === ReflectOp.value_try_recv) {
            output(
              zero(this.outputType(frame, instruction.operands.outputs[0]!)),
              boolValue(frame.fn.module.registry, false),
              stringValue(frame.fn.module.registry, new Uint8Array()),
              boolValue(frame.fn.module.registry, true),
            );
          } else {
            const raw = this.channel(channel);
            raw.receivers.push(task.id);
            this.block(task, {
              kind: "receive",
              channel: raw,
              outputs: instruction.operands.outputs,
              receiveOK: true,
              reflected: true,
            });
          }
          return;
        }
        case ReflectOp.value_try_send:
        case ReflectOp.value_send: {
          const channel = this.reflectedView(inputs[0]!).current;
          const value = this.reflectedView(inputs[1]!).current;
          if (!channel || !value) fail("reflect: send of invalid Value", name, "reflect");
          if (code === ReflectOp.value_try_send) {
            const sent = this.trySend(channel, value);
            success(boolValue(frame.fn.module.registry, sent));
          } else {
            success();
            this.send(task, channel, value);
          }
          return;
        }
        case ReflectOp.value_close: {
          const channel = this.reflectedView(inputs[0]!).current;
          if (!channel) fail("reflect: close of invalid Value", name, "reflect");
          this.closeChannel(channel);
          success();
          return;
        }
        case ReflectOp.select: {
          const cases = this.sliceValues(inputs[0]!).map((value, index): ReflectedSelectCase => {
            if (value.kind !== "struct") fail("reflect.Select: invalid case", name, "reflect");
            const direction = asIndex(fieldValue(value, "Dir"));
            if (direction === 3) return { index, receive: false, default: true };
            if (direction !== 1 && direction !== 2)
              fail("reflect.Select: invalid direction", name, "reflect");
            const channel = this.reflectedView(fieldValue(value, "Chan")).current;
            const selected: ReflectedSelectCase = {
              index,
              receive: direction === 2,
              default: false,
            };
            if (channel) selected.channel = this.managedCell(channel);
            if (direction === 1) {
              const send = this.reflectedView(fieldValue(value, "Send")).current;
              if (send) selected.send = this.managedCell(send);
            }
            return selected;
          });
          if (!this.completeReflectSelect(frame, instruction.operands.outputs, cases)) {
            const memory = this.reserveControl(BigInt(STORAGE_COST.control_record)).commit();
            this.block(task, {
              kind: "reflectSelect",
              cases,
              outputs: instruction.operands.outputs,
              memory,
            });
          }
          return;
        }
        case ReflectOp.value_call: {
          this.reflectCall(task, frame, instruction, inputs);
          return;
        }
        default:
          this.reflectFailure(frame, instruction, `unsupported reflection operation ${name}`);
      }
    } catch (error) {
      if (
        error instanceof VMError &&
        (error.code === "reflect" ||
          error.code === "type_error" ||
          error.code === "invalid_operation")
      ) {
        this.reflectFailure(frame, instruction, error.message);
        return;
      }
      throw error;
    }
  }

  private invalidView(): ReflectedView {
    return { addressable: false, settable: false, interfaceable: false, embeddedReadOnly: false };
  }

  private ownedView(value: Value): ReflectedView {
    return {
      current: cloneValue(value),
      addressable: false,
      settable: false,
      interfaceable: true,
      embeddedReadOnly: false,
    };
  }

  private dynamicValue(value: Value): Value | undefined {
    while (value.kind === "interface") value = value.value as Value;
    const kind = value.type.registry.underlying(value.type).ref.kind;
    return value.kind === "nil" && (kind === Kind.Any || kind === Kind.Interface)
      ? undefined
      : value;
  }

  private reflectedView(value: Value): ReflectedView {
    if (value.kind !== "struct") fail("reflect: invalid Value", "reflect", "reflect");
    const flags = Number(fieldValue(value, "flags").value);
    if ((flags & 1) === 0) return this.invalidView();
    const result: ReflectedView = {
      addressable: (flags & 2) !== 0,
      settable: (flags & 4) !== 0,
      interfaceable: (flags & 8) !== 0,
      embeddedReadOnly: (flags & 16) !== 0,
    };
    const reflectedType = fieldValue(value, "valueType");
    if (reflectedType) result.declaredType = this.reflectedType(reflectedType);
    const target = fieldValue(value, "target");
    const pointer = target ? valueFromInterface(target) : undefined;
    if (pointer?.kind === "pointer") {
      const address = pointer.value as Address;
      result.current = cloneValue(dereference(address));
      result.target = address;
    } else {
      const data = fieldValue(value, "data");
      if (data) result.current = cloneValue(valueFromInterface(data));
    }
    if (
      result.current &&
      result.declaredType &&
      !result.declaredType.registry.identical(result.declaredType, result.current.type)
    ) {
      const declared = result.declaredType.registry.underlying(result.declaredType).ref.kind;
      if (declared === Kind.Any || declared === Kind.Interface)
        result.current = {
          type: result.declaredType,
          kind: "interface",
          value: result.current,
        };
    }
    return result;
  }

  private reflectedOwner(value: Value): Revision | undefined {
    if (value.kind === "interface") value = value.value as Value;
    const boxed = fieldValue(value, "owner");
    const reader = valueFromInterface(boxed);
    return reader.kind === "function"
      ? this.functionRevision(reader.value as FunctionValue)
      : undefined;
  }

  private reflectedType(value: Value): RuntimeType {
    if (value.kind === "interface") value = value.value as Value;
    const key = value.kind === "struct" ? fieldValue(value, "key") : undefined;
    const name = key?.kind === "string" ? textDecoder.decode(key.value as Uint8Array) : "";
    const record = `${this.reflectedOwner(value)?.generation ?? 0}:${name}`;
    const type = this.reflectedTypes.get(record);
    if (!type) fail("reflect: invalid Type", "reflect", "reflect");
    if (key?.kind === "string") {
      const storage = this.stringStorage.get(key.value as Uint8Array);
      if (storage && this.guestMemory.managedHeap.has(storage.handle))
        this.retainReflectedType(storage.handle, record);
    }
    return type;
  }

  private retainReflectedType(handle: GuestHandle, key: string): void {
    this.pendingReflectedTypes.delete(key);
    const owner = `${handle.slot}:${handle.generation}`;
    let keys = this.reflectedTypeOwners.get(owner);
    if (!keys) {
      keys = new Set();
      this.reflectedTypeOwners.set(owner, keys);
    }
    keys.add(key);
  }

  private namedReflectType(frame: Frame, name: string): RuntimeType {
    const registry = this.revision.program.module("reflect")?.registry ?? frame.fn.module.registry;
    return registry.runtime({
      kind: Kind.Named,
      primitive: 0,
      named: { module_path: "reflect", decl_id: name },
      node: "",
    });
  }

  private dynamicType(
    registry: RuntimeType["registry"],
    dynamic: NonNullable<RuntimeType["dynamic"]>,
  ): RuntimeType {
    const candidate: RuntimeType = {
      module: registry.module,
      registry,
      ref: { kind: dynamic.kind, primitive: 0, named: emptyKey(), node: "" },
      dynamic,
    };
    const canonical = `${registry.module}\0${registry.key(candidate)}`;
    const existing = this.dynamicTypes.get(canonical);
    if (existing) return existing;
    const bytes = textEncoder.encode(canonical).byteLength;
    if (this.dynamicTypes.size >= (this.options.limits?.maxDynamicTypes ?? 1024))
      fail("dynamic type count exceeds limit", "type", "dynamic_type_limit");
    if (
      this.dynamicTypeBytes + bytes >
      Number(this.options.limits?.maxDynamicTypeBytes ?? 4 * 1024 * 1024)
    )
      fail("dynamic type bytes exceed limit", "type", "allocation_limit");
    const metadataBytes = BigInt(STORAGE_COST.control_record + bytes);
    const memory = this.reserveControl(metadataBytes).commit();
    let resident: { release(): void };
    try {
      resident = this.reserveResident(metadataBytes);
    } catch (error) {
      memory.release();
      throw error;
    }
    const owned = this.ownedType(candidate);
    this.dynamicTypes.set(canonical, owned);
    this.dynamicTypeLeases.set(canonical, { memory, resident, bytes });
    this.dynamicTypeBytes += bytes;
    return owned;
  }

  private reflectStruct(frame: Frame, name: string, fields: Record<string, Value>): Value {
    const value = zero(this.namedReflectType(frame, name));
    if (value.kind !== "struct")
      fail(`reflect: invalid ${name} schema`, "reflect", "invalid_operation");
    const values = value.value as Map<string, Value>;
    for (const [field, source] of Object.entries(fields)) {
      const destination = values.get(field);
      if (!destination) continue;
      values.set(field, this.coerce(source, destination.type));
    }
    return value;
  }

  private reflectType(
    frame: Frame,
    interfaceType: RuntimeType,
    type: RuntimeType,
    revision = frame.revision,
  ): Value {
    type = this.ownedType(type);
    const key = type.registry.key(type);
    const reader =
      (type.ref.kind !== Kind.Primitive || type.ref.primitive === PrimitiveKind.PrimitiveError) &&
      type.ref.kind !== Kind.Any &&
      revision.program.module("reflect")?.functions.has("fn.methodAt");
    const record = `${reader ? revision.generation : 0}:${key}`;
    this.pendingReflectedTypes.add(record);
    this.reflectedTypes.set(record, type);
    const keyBytes = textEncoder.encode(key);
    this.reflectedTypeBytes.set(keyBytes, record);
    const underlying = type.registry.underlying(type);
    const node = underlying.registry.node(underlying);
    const fields = underlying.dynamic?.fields ?? node?.fields ?? [];
    const dir = node?.fieldDirectory ?? fieldDirectory(fields);
    const registry = frame.fn.module.registry;
    const signature = functionTypeSignature(type);
    const display = this.typeDisplay(type, revision.program);
    const methods = this.reflectMethods(type);
    const direction = underlying.dynamic?.direction ?? node?.direction;
    const layout = reflectLayout(type);
    const concrete = this.reflectStruct(frame, "runtimeType", {
      ...(reader
        ? {
            owner: {
              type: primitive(registry, PrimitiveKind.PrimitiveFunction),
              kind: "function" as const,
              value: {
                module: "reflect",
                function: "fn.methodAt",
                revision: revision.generation,
                captures: [],
              } satisfies FunctionValue,
            },
          }
        : {}),
      fieldRecords: stringValue(
        registry,
        node?.fieldRecords ?? fieldRecords(fields, layout.offsets),
      ),
      fieldPackage: stringValue(
        registry,
        textEncoder.encode(
          fields.find((field) => field.packagePath)?.packagePath ??
            (type.ref.kind === Kind.Named ? type.ref.named.module_path : type.module),
        ),
      ),
      methodCount: intValue(registry, BigInt(methods.length)),
      methodNames: stringValue(
        registry,
        textEncoder.encode(methods.map((m) => m.name + "\0").join("")),
      ),
      pkgPath: stringValue(
        registry,
        textEncoder.encode(type.ref.kind === Kind.Named ? type.ref.named.module_path : ""),
      ),
      typeName: stringValue(
        registry,
        textEncoder.encode(
          type.ref.kind === Kind.Named
            ? type.registry.node(type)?.name || type.ref.named.decl_id
            : type.ref.kind === Kind.Primitive
              ? display
              : "",
        ),
      ),
      displayName: stringValue(registry, textEncoder.encode(display)),
      comparable: boolValue(registry, typeComparable(type)),
      variadic: boolValue(registry, signature?.variadic ?? false),
      chanDir: intValue(
        registry,
        direction === 1 ? 3n : direction === 2 ? 1n : direction === 3 ? 2n : 0n,
      ),
      inputCount: intValue(registry, BigInt(signature?.params.length ?? 0)),
      outputCount: intValue(registry, BigInt(signature?.results.length ?? 0)),
      kind: {
        type: primitive(registry, PrimitiveKind.PrimitiveUint),
        kind: "uint",
        value: BigInt(reflectKind(type)),
      },
      fieldDirectory: stringValue(registry, textEncoder.encode(dir)),
      fieldCount: intValue(registry, BigInt(fields.length)),
      length: intValue(registry, BigInt(underlying.dynamic?.length ?? node?.length ?? 0)),
      align: intValue(registry, layout.align),
      bits: intValue(registry, layout.bits),
      size: {
        type: primitive(registry, PrimitiveKind.PrimitiveUint64),
        kind: "uint",
        value: layout.size,
      },
      key: stringValue(frame.fn.module.registry, keyBytes),
    });
    return { type: interfaceType, kind: "interface", value: concrete };
  }

  private reflectValue(frame: Frame, type: RuntimeType, source: ReflectedView): Value {
    const view = source.target
      ? { ...source, current: cloneValue(dereference(source.target)) }
      : source;
    const result = zero(type);
    if (!view.current || result.kind !== "struct") return result;
    const current = view.current;
    const fields = result.value as Map<string, Value>;
    const put = (name: string, value: Value): void => {
      const destination = fields.get(name);
      if (destination) fields.set(name, this.coerce(value, destination.type));
    };
    const flags =
      1 |
      (Number(view.addressable) << 1) |
      (Number(view.settable) << 2) |
      (Number(view.interfaceable) << 3) |
      (Number(view.embeddedReadOnly) << 4);
    put("flags", {
      type: primitive(frame.fn.module.registry, PrimitiveKind.PrimitiveUint),
      kind: "uint",
      value: BigInt(flags),
    });
    const valueType = fields.get("valueType");
    if (valueType)
      fields.set(
        "valueType",
        this.reflectType(frame, valueType.type, view.declaredType ?? current.type),
      );
    put("data", current);
    if (view.target) {
      put("target", {
        type: this.dynamicType(current.type.registry, { kind: Kind.Pointer, elem: current.type }),
        kind: "pointer",
        value: view.target,
      });
    }
    return result;
  }

  private isZeroValue(value: Value): boolean {
    if (value.kind === "nil") return true;
    if (value.kind === "bool") return value.value === false;
    if (value.kind === "int" || value.kind === "uint") return value.value === 0n;
    if (value.kind === "float") return value.value === 0;
    if (value.kind === "complex") {
      const complex = value.value as { real: number; imag: number };
      return complex.real === 0 && complex.imag === 0;
    }
    if (value.kind === "string") return (value.value as Uint8Array).length === 0;
    if (value.kind === "array") {
      for (const item of packedItems(value) ?? (value.value as Value[])) {
        if (!this.isZeroValue(item)) return false;
      }
      return true;
    }
    if (value.kind === "struct") {
      for (const [name, item] of packedFields(value) ?? (value.value as Map<string, Value>)) {
        if (name !== "_" && !this.isZeroValue(item)) return false;
      }
      return true;
    }
    return false;
  }

  private typeDisplay(type: RuntimeType, program: Program): string {
    type = program.materializedType(type);
    if (type.ref.kind === Kind.Named) {
      const { module_path, decl_id } = type.ref.named;
      const pkg = program.module(module_path)?.packageName ?? module_path.split("/").at(-1);
      return `${pkg}.${type.registry.node(type)?.name || decl_id}`;
    }
    const underlying = type.registry.underlying(type);
    if (underlying.ref.kind === Kind.Primitive) {
      return (
        [
          "invalid",
          "bool",
          "string",
          "int",
          "int8",
          "int16",
          "int32",
          "int64",
          "uint",
          "uint8",
          "uint16",
          "uint32",
          "uint64",
          "uintptr",
          "float32",
          "float64",
          "complex64",
          "complex128",
          "error",
          "func()",
        ][underlying.ref.primitive] ?? "invalid"
      );
    }
    const element = type.registry.element(underlying);
    if (underlying.ref.kind === Kind.Pointer)
      return `*${element ? this.typeDisplay(element, program) : "invalid"}`;
    if (underlying.ref.kind === Kind.Slice)
      return `[]${element ? this.typeDisplay(element, program) : "invalid"}`;
    if (underlying.ref.kind === Kind.Array)
      return `[${underlying.dynamic?.length ?? underlying.registry.node(underlying)?.length ?? 0}]${element ? this.typeDisplay(element, program) : "invalid"}`;
    if (underlying.ref.kind === Kind.Map) return "map";
    if (underlying.ref.kind === Kind.Struct) {
      const fields =
        underlying.dynamic?.fields ??
        underlying.registry
          .node(underlying)
          ?.fields.map((f) => ({ ...f, type: underlying.registry.runtime(f.type) })) ??
        [];
      if (!fields.length) return "struct {}";
      return (
        "struct { " +
        fields
          .map(
            (f) =>
              (f.embedded ? "" : f.name + " ") +
              this.typeDisplay(f.type, program) +
              (f.tag.length ? " " + quoteBytes(f.tag) : ""),
          )
          .join("; ") +
        " }"
      );
    }
    if (underlying.ref.kind === Kind.Function) return "func";
    if (underlying.ref.kind === Kind.Interface || underlying.ref.kind === Kind.Any)
      return "interface {}";
    return "invalid";
  }

  private reflectConvertible(source: RuntimeType, target: RuntimeType): boolean {
    if (this.assignableType(source, target)) return true;
    if (isInterfaceType(target) || isInterfaceType(source)) return false;
    if (source.registry.conversionIdentical(source, target)) return true;
    const a = reflectKind(source),
      b = reflectKind(target);
    if (a >= 2 && a <= 14) return (b >= 2 && b <= 14) || (a <= 12 && b === 24);
    if (a === 15 || a === 16) return b === 15 || b === 16;
    if ((a === 24 && b === 23) || (a === 23 && b === 24)) {
      const elem = reflectKind(this.elementType(a === 23 ? source : target));
      return elem === 8 || elem === 5;
    }
    if (a === 22 && b === 22 && source.ref.kind !== Kind.Named && target.ref.kind !== Kind.Named)
      return source.registry.conversionIdentical(
        this.elementType(source),
        this.elementType(target),
      );
    if (a === 23 && (b === 17 || b === 22)) {
      const array = b === 22 ? this.elementType(target) : target;
      return (
        reflectKind(array) === 17 &&
        source.registry.identical(this.elementType(source), this.elementType(array))
      );
    }
    return false;
  }

  private reflectConstructType(
    frame: Frame,
    instruction: PreparedInstruction,
    inputs: Value[],
  ): Value {
    const { code, name } = instruction.reflection!;
    const registry = frame.fn.module.registry;
    let type: RuntimeType;
    if (code === ReflectOp.pointer_to || code === ReflectOp.slice_of) {
      type = this.dynamicType(registry, {
        kind: code === ReflectOp.pointer_to ? Kind.Pointer : Kind.Slice,
        elem: this.reflectedType(inputs[0]!),
      });
    } else if (code === ReflectOp.array_of) {
      type = this.dynamicType(registry, {
        kind: Kind.Array,
        length: asIndex(inputs[0]!),
        elem: this.reflectedType(inputs[1]!),
      });
    } else if (code === ReflectOp.map_of) {
      const key = this.reflectedType(inputs[0]!);
      if (!typeComparable(key)) fail("reflect.MapOf: invalid key type", name, "reflect");
      type = this.dynamicType(registry, {
        kind: Kind.Map,
        key,
        elem: this.reflectedType(inputs[1]!),
      });
    } else if (code === ReflectOp.chan_of) {
      const direction = asIndex(inputs[0]!);
      if (direction < 1 || direction > 3)
        fail("reflect.ChanOf: invalid direction", name, "reflect");
      type = this.dynamicType(registry, {
        kind: Kind.Waitable,
        direction: direction === 3 ? 1 : direction === 1 ? 2 : 3,
        elem: this.reflectedType(inputs[1]!),
      });
    } else if (code === ReflectOp.func_of) {
      type = this.dynamicType(registry, {
        kind: Kind.Function,
        params: this.sliceValues(inputs[0]!).map((value) => this.reflectedType(value)),
        results: this.sliceValues(inputs[1]!).map((value) => this.reflectedType(value)),
        variadic: Boolean(inputs[2]!.value),
      });
    } else {
      const fields = this.sliceValues(inputs[0]!).map((field) => {
        if (field.kind !== "struct") fail("reflect.StructOf: invalid field", name, "reflect");
        const rawName = expectBytes(fieldValue(field, "Name"), name);
        let fieldName: string;
        try {
          fieldName = strictDecoder.decode(rawName);
        } catch {
          fail("reflect.StructOf: invalid field name", name, "reflect");
        }
        return {
          name: fieldName,
          type: this.reflectedType(fieldValue(field, "Type")),
          tag: Uint8Array.from(expectBytes(fieldValue(field, "Tag"), name)),
          embedded: Boolean(fieldValue(field, "Anonymous").value),
        };
      });
      type = this.dynamicType(registry, { kind: Kind.Struct, fields });
    }
    return this.reflectType(frame, this.outputType(frame, instruction.operands.outputs[0]!), type);
  }

  private reflectMethods(type: RuntimeType, program?: Program): TypeNode["methods"] {
    const isInterface = isInterfaceType(type);
    return declaredMethods(this.methodOwner(type, program))
      .filter((method) => isInterface || /^\p{Lu}/u.test(method.name))
      .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  }

  private reflectMethod(
    frame: Frame,
    outputType: RuntimeType,
    type: RuntimeType,
    index: number,
    revision = frame.revision,
  ): Value {
    const method = this.reflectMethods(type, revision.program)[index];
    const isInterface = isInterfaceType(type);
    if (!method || (!isInterface && !method.function_id))
      fail("reflect: Method index out of range", "load_method_record", "reflect");
    const { registry } = this.methodOwner(type, revision.program);
    const params = [
      ...(isInterface ? [] : [registry.runtime(method.receiver)]),
      ...method.signature.params.map((parameter) => registry.runtime(parameter.type)),
    ];
    const results = method.signature.results.map((result) => registry.runtime(result));
    const callableType = this.dynamicType(registry, {
      kind: Kind.Function,
      params,
      results,
      variadic: method.signature.variadic,
    });
    const functionValue: FunctionValue = {
      module: method.module_path || registry.module,
      function: method.function_id,
      captures: [],
      revision: revision.generation,
    };
    const callable: Value = { type: callableType, kind: "function", value: functionValue };
    const value = this.reflectStruct(frame, "Method", {
      Name: stringValue(frame.fn.module.registry, textEncoder.encode(method.name)),
      PkgPath: stringValue(
        frame.fn.module.registry,
        textEncoder.encode(/^\p{Lu}/u.test(method.name) ? "" : type.module),
      ),
      Type: this.reflectType(frame, this.namedReflectType(frame, "Type"), callableType),
      Func: isInterface
        ? zero(this.namedReflectType(frame, "Value"))
        : this.reflectValue(frame, this.namedReflectType(frame, "Value"), this.ownedView(callable)),
      Index: intValue(frame.fn.module.registry, BigInt(index)),
    });
    value.type = outputType;
    return value;
  }

  private reflectViewOperation(
    { code, name }: NonNullable<PreparedInstruction["reflection"]>,
    inputs: Value[],
  ): ReflectedView {
    let view = this.reflectedView(inputs[0]!);
    if (!view.current) fail("reflect: operation on invalid Value", name, "reflect");
    if (code === ReflectOp.value_elem) {
      if (view.current.kind === "pointer") {
        const target = view.current.value as Address;
        return {
          current: cloneValue(dereference(target)),
          target,
          addressable: true,
          settable: true,
          interfaceable: true,
          embeddedReadOnly: false,
        };
      }
      if (view.current.kind === "interface")
        return this.ownedView(valueFromInterface(view.current));
      fail("reflect: Elem of unsupported Value", name, "reflect");
    }
    if (code === ReflectOp.value_addr) {
      if (!view.addressable || !view.target)
        fail("reflect: Addr of unaddressable Value", name, "reflect");
      return this.ownedView({
        type: this.dynamicType(view.current.type.registry, {
          kind: Kind.Pointer,
          elem: view.current.type,
        }),
        kind: "pointer",
        value: view.target,
      });
    }
    if (code === ReflectOp.value_index) {
      const index = asIndex(inputs[1]!);
      const current = indexValue(view.current, index);
      let target: Address | undefined;
      if (view.current.kind === "slice") {
        const slice = view.current.value as SliceValue;
        target = advanceAddress(slice.storage, { kind: "index", index: slice.start + index });
      } else if (view.target && view.current.kind === "array") {
        target = advanceAddress(view.target, { kind: "index", index });
      }
      const result: ReflectedView = {
        current: cloneValue(current),
        addressable: Boolean(target),
        settable:
          Boolean(target) && view.interfaceable && (view.current.kind === "slice" || view.settable),
        interfaceable: view.interfaceable,
        embeddedReadOnly: view.embeddedReadOnly,
      };
      if (target) result.target = target;
      return result;
    }
    if (code === ReflectOp.value_field_by_index) {
      let accessible = view.interfaceable || view.embeddedReadOnly;
      for (const item of this.sliceValues(inputs[1]!)) {
        const index = asIndex(item);
        const field = runtimeFields(view.current.type)[index];
        if (!field || view.current.kind !== "struct")
          fail("reflect: Field index out of range", name, "reflect");
        view.current = fieldValue(view.current, field.name);
        view.declaredType = field.type;
        if (view.target)
          view.target = advanceAddress(view.target, { kind: "field", name: field.name });
        const exported = /^\p{Lu}/u.test(field.name);
        view.interfaceable = accessible && exported;
        view.embeddedReadOnly = accessible && !exported && field.embedded;
        accessible &&= exported || field.embedded;
      }
      view.addressable = Boolean(view.target);
      view.settable = view.addressable && view.interfaceable;
      return view;
    }
    const low = asIndex(inputs[1]!);
    const high = asIndex(inputs[2]!);
    const max = code === ReflectOp.value_slice3 ? asIndex(inputs[3]!) : undefined;
    const current = view.current;
    if (current.kind !== "slice" && current.kind !== "array" && current.kind !== "string")
      fail("reflect: Slice of unsupported Value", name, "reflect");
    if (current.kind === "slice") {
      const source = current.value as SliceValue;
      const limit = max ?? source.capacity;
      if (low > high || high > limit || limit > source.capacity)
        fail("reflect: slice bounds out of range", name, "reflect");
      return this.ownedView({
        ...current,
        value: { ...source, start: source.start + low, length: high - low, capacity: limit - low },
      });
    }
    if (current.kind === "string") {
      const bytes = current.value as Uint8Array;
      if (max !== undefined || low > high || high > bytes.length)
        fail("reflect: slice bounds out of range", name, "reflect");
      return this.ownedView({ ...current, value: bytes.slice(low, high) });
    }
    const length = packedLength(current) ?? (current.value as Value[]).length;
    const limit = max ?? length;
    if (low > high || high > limit || limit > length)
      fail("reflect: slice bounds out of range", name, "reflect");
    const sliceType = this.dynamicType(current.type.registry, {
      kind: Kind.Slice,
      elem: this.elementType(current.type),
    });
    const storage = view.target ?? { root: this.managedCell(current), path: [] };
    return this.ownedView({
      type: sliceType,
      kind: "slice",
      value: {
        storage,
        start: low,
        length: high - low,
        capacity: limit - low,
      } satisfies SliceValue,
    });
  }

  private reflectResize(
    { code, name }: NonNullable<PreparedInstruction["reflection"]>,
    view: ReflectedView,
    amount: number,
  ): void {
    if (!view.settable || !view.target)
      fail("reflect: slice header is not settable", name, "reflect");
    const value = view.current;
    if (!value || value.type.registry.underlying(value.type).ref.kind !== Kind.Slice)
      fail("reflect: operation on non-slice Value", name, "reflect");
    const slice = value.kind === "slice" ? (value.value as SliceValue) : undefined;
    const length = slice?.length ?? 0;
    const capacity = slice?.capacity ?? 0;
    if (code === ReflectOp.value_grow) {
      if (amount <= capacity - length) return;
      const registry = value.type.registry;
      const grown = this.makeSlice(value.type, true, [
        intValue(registry, BigInt(length)),
        intValue(registry, BigInt(Math.max(length + amount, capacity * 2))),
      ]);
      if (length) this.copy(grown, value);
      assign(view.target, grown);
      return;
    }
    const setLength = code === ReflectOp.value_set_len;
    if (amount > capacity || (!setLength && amount < length))
      fail("reflect: slice bounds out of range", name, "reflect");
    if (slice)
      assign(view.target, {
        ...value,
        value: setLength ? { ...slice, length: amount } : { ...slice, capacity: amount },
      });
  }

  private sliceFromValues(type: RuntimeType, values: Value[], length = values.length): Value {
    const element = this.elementType(type);
    const underlying = element.registry.underlying(element);
    if (
      underlying.ref.kind === Kind.Primitive &&
      underlying.ref.primitive === PrimitiveKind.PrimitiveUint8
    ) {
      const bytes = new Uint8Array(values.length);
      for (let index = 0; index < values.length; index++)
        bytes[index] = Number(values[index]!.value as bigint);
      return {
        type,
        kind: "slice",
        value: {
          storage: {
            root: this.managedCell({ type, kind: "bytes", value: bytes }),
            path: [],
          },
          start: 0,
          length,
          capacity: values.length,
        } satisfies SliceValue,
      };
    }
    return {
      type,
      kind: "slice",
      value: {
        storage: {
          root: this.managedCell({ type, kind: "array", value: values.map(cloneValue) }),
          path: [],
        },
        start: 0,
        length,
        capacity: values.length,
      } satisfies SliceValue,
    };
  }

  private readonly referenceIDs = new WeakMap<object, bigint>();
  private nextReferenceID = 1n;

  private referenceID(value: Value): bigint {
    if (value.kind === "nil") return 0n;
    let key: string;
    switch (value.kind) {
      case "pointer":
        key = addressKey(value.value as Address);
        break;
      case "slice": {
        const slice = value.value as SliceValue;
        key = addressKey(advanceAddress(slice.storage, { kind: "index", index: slice.start }));
        break;
      }
      case "dynamicFunction":
      case "method":
      case "function": {
        const fn =
          value.kind === "dynamicFunction"
            ? (value.value as { callback: FunctionValue }).callback
            : (value.value as FunctionValue);
        key = fn.module + "\0" + fn.function;
        break;
      }
      case "channel":
      case "map": {
        const object = value.value as object;
        let id = this.referenceIDs.get(object);
        if (id === undefined) {
          id = this.nextReferenceID++;
          this.referenceIDs.set(object, id);
        }
        return id << 1n;
      }
      default:
        fail("reflect: unsupported reference kind", "value_read", "reflect");
    }
    let hash = 0xcbf29ce484222325n;
    for (let i = 0; i < key.length; i++)
      hash = BigInt.asUintN(64, (hash ^ BigInt(key.charCodeAt(i))) * 0x100000001b3n);
    return hash | 1n;
  }

  private sameReference(left?: Value, right?: Value): boolean {
    if (!left || !right || !left.type.registry.identical(left.type, right.type)) return false;
    if (left.kind === "nil" || right.kind === "nil") return left.kind === right.kind;
    if (left.kind === "map") return left.value === right.value;
    if (left.kind === "pointer" && right.kind === "pointer")
      return addressKey(left.value as Address) === addressKey(right.value as Address);
    if (left.kind === "slice" && right.kind === "slice") {
      const a = left.value as SliceValue;
      const b = right.value as SliceValue;
      return (
        addressKey(a.storage) === addressKey(b.storage) &&
        a.start === b.start &&
        a.length === b.length
      );
    }
    return false;
  }

  private reflectCall(
    task: Task,
    frame: Frame,
    instruction: PreparedInstruction,
    inputs: Value[],
  ): void {
    const callable = this.reflectedView(inputs[0]!).current;
    if (
      !callable ||
      (callable.kind !== "function" &&
        callable.kind !== "method" &&
        callable.kind !== "dynamicFunction")
    )
      fail("reflect: Call of non-function Value", "call_dynamic", "reflect");
    let arguments_ = this.sliceValues(inputs[1]!).map((value) => {
      const current = this.reflectedView(value).current;
      if (!current) fail("reflect: Call using invalid Value", "call_dynamic", "reflect");
      return current;
    });
    const signature = functionTypeSignature(callable.type);
    if (!signature) fail("reflect: callable signature is unavailable", "call_dynamic", "reflect");
    const sliceCall = Boolean(inputs[2]!.value);
    if (signature.variadic && !sliceCall) {
      const fixed = signature.params.length - 1;
      if (arguments_.length < fixed)
        fail("reflect: Call with too few arguments", "call_dynamic", "reflect");
      const variadicType = signature.params[fixed]!;
      arguments_ = [
        ...arguments_.slice(0, fixed),
        this.sliceFromValues(variadicType, arguments_.slice(fixed)),
      ];
    }
    if (callable.kind === "dynamicFunction") {
      this.callDynamicFunction(task, frame, instruction, callable, arguments_, true);
      return;
    }
    const functionValue = callable.value as FunctionValue;
    if (callable.kind === "method" && functionValue.receiver)
      arguments_ = [cloneValue(functionValue.receiver), ...arguments_];
    const revision = this.functionRevision(functionValue);
    const fn = revision.program.function(functionValue.module, functionValue.function);
    const child = this.createFrame(fn, revision, arguments_, functionValue.captures, [], false);
    child.completion = { kind: "reflectCall", outputs: instruction.operands.outputs };
    this.pushFrame(task, child);
  }

  /** Owner roots contain typed slots and stable cells; payload edges belong to the heap. */
  private *heapRoots(): IterableIterator<GuestHandle> {
    yield* this.allocationRoots;
    if (this.revision.constants) yield this.revision.constants;
    for (const task of this.tasks.values()) {
      for (const frame of task.frames) {
        if (frame.revision.constants) yield frame.revision.constants;
        for (const value of frame.inputScratch) yield* this.referencesInValue(value);
        const plan = frame.fn.references!;
        const pc =
          (frame.returning || frame.panic) && frame.rootPC === undefined
            ? plan.atPC.length - 1
            : Math.min(frame.rootPC ?? frame.pc, plan.atPC.length - 1);
        const map = plan.maps[plan.atPC[pc]!]!;
        const live = (index: number): boolean => Boolean(map[index >>> 5]! & (1 << (index & 31)));
        for (let index = 0; index < frame.locals.length; index++) {
          if (!live(index)) continue;
          const local = frame.locals[index];
          if (local) yield local.managedHandle!;
          else yield* frame.localBank.references(index);
        }
        const temporaryOffset = frame.locals.length;
        for (let index = 0; index < frame.fn.slotTypes.length; index++)
          if (live(temporaryOffset + index)) yield* frame.slotBank.references(index);
        const upvalueOffset = temporaryOffset + frame.fn.slotTypes.length;
        for (let index = 0; index < frame.upvalues.length; index++)
          if (live(upvalueOffset + index)) yield frame.upvalues[index]!.root.managedHandle!;
        for (const deferred of frame.defers ?? []) {
          if ("head" in deferred) {
            yield deferred.key;
            for (let call = deferred.head; call; call = call.next) yield call.cell.managedHandle!;
          } else yield deferred.cell.managedHandle!;
        }
        if (frame.returning) yield* frame.returning.allReferences();
        if (frame.panic) yield frame.panic.managedHandle!;
        for (const iterator of frame.mapIterators ?? [])
          if (iterator?.map) yield iterator.map.handle;
      }
      const blocked = task.blocked;
      if (blocked?.kind === "send") yield blocked.value.managedHandle!;
      if (blocked?.kind === "send" || blocked?.kind === "receive") yield blocked.channel.handle;
      if (blocked?.kind === "reflectSelect")
        for (const selected of blocked.cases) {
          if (selected.channel) yield selected.channel.managedHandle!;
          if (selected.send) yield selected.send.managedHandle!;
        }
    }
    for (const channel of this.timers.keys()) yield channel.handle;
  }

  private collectHeap(major: boolean): void {
    const started = performance.now();
    const heap = this.guestMemory.managedHeap;
    if (major) heap.collectMajor(this.heapRoots());
    else heap.collectMinor(this.heapRoots());
    if (major) {
      this.nextMajorBytes = heap.stats().occupiedBytes * 2n + 8n * 1024n * 1024n;
      this.referencedRevisions = new Set([this.generation]);
      for (const [owner, record] of this.functionsByHandle) {
        const separator = owner.indexOf(":");
        if (separator < 1) continue;
        const handle = {
          slot: Number(owner.slice(0, separator)),
          generation: Number(owner.slice(separator + 1)),
        };
        if (heap.has(handle)) this.referencedRevisions.add(record.revision);
      }
      for (const [generation, revision] of this.revisions) {
        if (revision.constants && heap.has(revision.constants))
          this.referencedRevisions.add(generation);
        else if (generation !== this.generation) this.revisions.delete(generation);
      }
      this.reclaimStorageMetadata();
    }
    this.gcNanos += BigInt(Math.max(0, Math.floor((performance.now() - started) * 1_000_000)));
  }

  /**
   * Drop storage type wrappers that no live managed payload or frame bank can
   * decode. The numeric id slot becomes reusable; no host object graph is
   * walked and no metadata is charged as a hidden guest allocation.
   */
  private reclaimStorageMetadata(): void {
    const liveIDs = new Set<number>();
    const liveTypes = new Set<RuntimeType>();
    const heap = this.guestMemory.managedHeap;
    heap.forEachPublishedRecord((handle, stride, dynamics, count) => {
      for (let element = 0; element < count; element++) {
        const base = element * stride;
        for (const offset of dynamics) liveIDs.add(heap.readU32(handle, base + offset));
      }
    });
    for (const id of this.storageConstructionPins.keys()) liveIDs.add(id);
    for (const id of this.storageDataPins.keys()) liveIDs.add(id);
    for (const task of this.tasks.values())
      for (const frame of task.frames) {
        frame.localBank.collectDynamicTypeIDs(liveIDs);
        frame.slotBank.collectDynamicTypeIDs(liveIDs);
        frame.returning?.collectDynamicTypeIDs(liveIDs);
        frame.localBank.collectRuntimeTypes(liveTypes);
        frame.slotBank.collectRuntimeTypes(liveTypes);
        frame.returning?.collectRuntimeTypes(liveTypes);
        for (const type of frame.fn.localTypes) liveTypes.add(type);
        for (const type of frame.fn.slotTypes) liveTypes.add(type);
        for (const type of frame.fn.upvalueTypes) liveTypes.add(type);
      }
    for (const cached of this.frameCache) {
      cached.localBank.collectDynamicTypeIDs(liveIDs);
      cached.slotBank.collectDynamicTypeIDs(liveIDs);
    }
    for (const map of this.mapsByHandle.values()) map.collectRuntimeTypes(liveTypes);
    for (const channel of this.channelsByHandle.values()) channel.collectRuntimeTypes(liveTypes);
    for (const record of this.functionsByHandle.values()) {
      liveTypes.add(record.dynamicType);
      for (const type of record.captures) liveTypes.add(type);
    }
    for (const storage of this.managedStorageLayouts.values()) liveTypes.add(storage.type);
    for (const index of liveIDs) {
      const type = this.storageTypes[index - 1];
      if (type) liveTypes.add(type);
    }
    for (const [owner, keys] of this.reflectedTypeOwners) {
      const separator = owner.indexOf(":");
      const slot = Number(owner.slice(0, separator));
      const generation = Number(owner.slice(separator + 1));
      if (separator < 1 || !Number.isSafeInteger(slot) || !Number.isSafeInteger(generation))
        continue;
      const handle = { slot, generation };
      if (!heap.has(handle)) continue;
      for (const key of keys) {
        const type = this.reflectedTypes.get(key);
        if (type) liveTypes.add(type);
      }
    }
    for (let index = 0; index < this.storageTypes.length; index++) {
      const id = index + 1;
      const type = this.storageTypes[index];
      if (!type || liveIDs.has(id)) continue;
      const key = this.storageTypeKeys[index];
      if (key !== undefined) this.storageTypeIDs.delete(key);
      this.storageTypes[index] = undefined;
      this.storageTypeKeys[index] = undefined;
      this.freeStorageTypeIDs.push(id);
    }

    const liveRegistries = new Set<TypeRegistry>();
    for (const revision of this.revisions.values())
      for (const module of revision.program.moduleValues()) liveRegistries.add(module.registry);
    for (const type of liveTypes) liveRegistries.add(type.registry);
    for (const [key, type] of this.reflectedTypes) {
      if (this.pendingReflectedTypes.has(key)) continue;
      if (type.dynamic && !liveTypes.has(type)) this.reflectedTypes.delete(key);
      else if (!liveRegistries.has(type.registry)) this.reflectedTypes.delete(key);
    }
    for (const [canonical, type] of this.dynamicTypes) {
      if (liveTypes.has(type)) continue;
      const lease = this.dynamicTypeLeases.get(canonical);
      lease?.memory.release();
      lease?.resident.release();
      if (lease) this.dynamicTypeBytes -= lease.bytes;
      this.dynamicTypeLeases.delete(canonical);
      this.dynamicTypes.delete(canonical);
    }
  }
  private reflectFailure(frame: Frame, instruction: PreparedInstruction, message: string): void {
    const values = instruction.operands.outputs.map((target, index) => {
      const type = this.outputType(frame, target);
      if (index === instruction.operands.outputs.length - 2)
        return stringValue(frame.fn.module.registry, textEncoder.encode(message));
      if (index === instruction.operands.outputs.length - 1)
        return boolValue(frame.fn.module.registry, false);
      return zero(type);
    });
    this.outputs(frame, instruction.operands.outputs, values);
  }

  private callInterface(task: Task, frame: Frame, instruction: PreparedInstruction): void {
    const wrapped = this.readOperand(frame, instruction.input0!);
    let receiver = wrapped.kind === "interface" ? (wrapped.value as Value) : wrapped;
    let entries = this.interfaceCalls.get(instruction);
    let target = entries?.get(receiver.type);
    if (!target || target.generation !== frame.revision.generation) {
      const program = frame.revision.program;
      const name = instruction.method!;
      const receiverType = receiver.type;
      const visited = new Set<string>();
      let iface = instruction.type!;
      for (;;) {
        const key = receiver.type.registry.key(receiver.type);
        if (visited.has(key)) fail("recursive embedded interface call", "call_interface", "panic");
        visited.add(key);
        const declaration = this.methodOwner(iface, program);
        const expected = declaredMethods(declaration).find((item) => item.name === name);
        const identity = expected
          ? methodIdentity(expected, declaration.registry)
          : /^\p{Lu}/u.test(name)
            ? name
            : `${frame.fn.module.path}\0${name}`;
        const selected = selectMethod(receiver.type, name, identity, (type) =>
          program.materializedType(type),
        );
        if (!selected) fail("dynamic type has no matching method", "call_interface", "panic");
        for (const field of selected.fields) {
          const value = fieldValue(receiver, field);
          if (
            receiver.kind === "pointer" &&
            !isInterfaceType(value.type) &&
            value.type.registry.underlying(value.type).ref.kind !== Kind.Pointer
          ) {
            receiver = {
              type: this.dynamicType(value.type.registry, { kind: Kind.Pointer, elem: value.type }),
              kind: "pointer",
              value: advanceAddress(receiver.value as Address, { kind: "field", name: field }),
            };
          } else receiver = value;
        }
        if (receiver.kind === "interface") {
          iface = receiver.type;
          receiver = receiver.value as Value;
          continue;
        }
        const { method, registry } = selected;
        if (!method.function_id) fail("nil interface method call", "call_interface", "panic");
        const module = method.module_path || registry.module;
        target = {
          fn: program.function(module, method.function_id),
          generation: frame.revision.generation,
        };
        if (selected.fields.length || receiver.type !== receiverType) break;
        if (!entries) {
          entries = new Map();
          this.interfaceCalls.set(instruction, entries);
        }
        if (entries.size < 4 || entries.has(receiverType)) entries.set(receiverType, target);
        break;
      }
    }
    const expectedReceiver = target.fn.module.registry.runtime(target.fn.signature.params[0]!.type);
    if (
      receiver.kind === "pointer" &&
      expectedReceiver.registry.underlying(expectedReceiver).ref.kind !== Kind.Pointer
    )
      receiver = dereference(receiver.value as Address);
    this.pushFrame(
      task,
      this.createFrame(
        target.fn,
        frame.revision,
        { frame, operands: instruction.operands.inputs, receiver },
        [],
        instruction.operands.outputs,
        false,
      ),
    );
  }

  private fireTimers(): void {
    if (!this.timers.size) return;
    const now = BigInt(Math.floor(performance.now() * 1_000_000));
    for (const [channel, timer] of this.timers) {
      if (timer.deadline > now) continue;
      this.trySend(timer.signal, boolValue(timer.signal.type.registry, true));
      if (timer.period === 0n) this.releaseTimer(channel, timer);
      else timer.deadline = now + timer.period - ((now - timer.deadline) % timer.period);
    }
  }

  private releaseTimer(channel: Channel, timer: TimerRecord): void {
    this.timers.delete(channel);
    timer.memory.release();
    const scope = this.scopes.get(timer.scope);
    if (scope) this.settleScope(scope);
  }

  private settleScope(scope: Scope): void {
    if (scope.tasks.size || scope.execution === undefined) return;
    const execution = this.executions.get(scope.execution)!;
    for (const timer of this.timers.values()) if (timer.scope === execution.scope) return;
    execution.settled = true;
    if (scope.error) execution.scopeError = scope.error;
  }

  private completeTask(task: Task, values: Value[]): void {
    task.state = "done";
    const scope = this.scopes.get(task.scope)!;
    scope.tasks.delete(task.id);
    this.tasks.delete(task.id);
    if (task.scope === 0) {
      this.ready = true;
      if (scope.tasks.size === 0) this.scopes.delete(0);
    }
    if (scope.execution !== undefined) {
      const execution = this.executions.get(scope.execution)!;
      if (scope.rootTask === task.id && execution.state === "Running") {
        execution.state = "Completed";
        execution.result = snapshot(values);
      }
      this.settleScope(scope);
    }
    task.memory?.release();
    delete task.memory;
  }

  private failTask(task: Task, error: VMError): void {
    task.state = error.code === "canceled" ? "canceled" : "failed";
    task.error = error;
    const initializationFrame = task.frames.find((frame) => frame.initializing);
    const initialization = initializationFrame?.initializing;
    if (initialization || task.scope === 0) {
      if (initialization) initializationFrame!.revision.initializing.delete(initialization);
      if (!(this.closing && error.code === "canceled")) this.initializationError = error;
      this.closing = true;
    }
    const scope = this.scopes.get(task.scope);
    scope?.tasks.delete(task.id);
    this.tasks.delete(task.id);
    this.releaseBlocked(task);
    for (const frame of task.frames) this.recycleFrame(frame);
    task.frames.length = 0;
    if (task.scope === 0 && scope?.tasks.size === 0) this.scopes.delete(0);
    if (scope?.execution !== undefined) {
      const execution = this.executions.get(scope.execution)!;
      if (scope.rootTask === task.id && execution.state === "Running") {
        execution.state = task.state === "canceled" ? "Canceled" : "Failed";
        execution.error = error;
      } else scope.error ??= error;
      this.settleScope(scope);
    }
    task.memory?.release();
    delete task.memory;
  }

  result(id: number): Snapshot {
    const execution = this.executions.get(id);
    if (!execution) throw new VMError("unknown execution", "missing_execution", "execution");
    if (execution.error) throw execution.error;
    if (!execution.result) throw new VMError("execution is not complete", "pending", "execution");
    return execution.result;
  }

  release(id: number): void {
    const execution = this.executions.get(id);
    if (!execution) return;
    this.executions.delete(id);
    this.scopes.delete(execution.scope);
  }

  cancel(id: number): void {
    const execution = this.executions.get(id);
    if (!execution || execution.settled) return;
    for (const [channel, timer] of this.timers)
      if (timer.scope === execution.scope) this.releaseTimer(channel, timer);
    for (const taskID of [...(this.scopes.get(execution.scope)?.tasks ?? [])]) {
      const task = this.tasks.get(taskID);
      if (task) this.failTask(task, new VMError("execution canceled", "canceled", "execution"));
    }
  }

  pause(): void {
    this.paused = true;
  }

  resume(): void {
    this.paused = false;
  }

  async patch(image: Uint8Array): Promise<void> {
    if (this.revision.program.codeMode !== 1)
      throw new VMError("patch requires reloadable code", "code_mode", "patch");
    if ([...this.revisions.values()].some((revision) => revision.initializing.size))
      throw new VMError("module initialization is active", "initialization_active", "patch");
    this.collectHeap(true);
    const retainedLimit = this.options.limits?.maxRetainedRevisions ?? 8;
    const retained = [...this.referencedRevisions].filter(
      (generation) => generation !== this.generation && this.revisions.has(generation),
    ).length;
    if (retained + 2 > retainedLimit)
      throw new VMError("retained revision limit exceeded", "resource_limit", "patch");
    const program = await Program.load(image, loadOptions(this.options));
    const current = this.revision.program;
    if (program.codeMode !== 1)
      throw new VMError("patch requires reloadable code for both revisions", "code_mode", "patch");
    if (program.hash === current.hash)
      throw new VMError("target is already current", "unchanged", "patch");
    if (program.root !== current.root)
      throw new VMError("root module changed", "root_changed", "patch");
    if (
      program.targetTags.length !== current.targetTags.length ||
      program.targetTags.some((tag, index) => tag !== current.targetTags[index])
    )
      throw new VMError("build target changed", "target_changed", "patch");
    const capabilities = new Set(this.options.capabilities ?? []);
    if (program.capabilities.some((capability) => !capabilities.has(capability)))
      throw new VMError("host capability is unavailable", "capability_unavailable", "patch");

    if (this.generation >= Number.MAX_SAFE_INTEGER)
      throw new VMError("revision generation exhausted", "revision_limit", "patch");
    const revision: Revision = {
      initialized: new Set(
        [...this.revision.initialized].filter((module) => program.module(module)),
      ),
      initializing: new Set(),
      generation: this.generation + 1,
      program,
      ...program.bindOperations(this.options.supportedExtensions, this.lookupInstruction),
    };
    // Preserve global cells whose identity and layout match. New code binds to
    // these cells while active frames keep their old revision.
    program.validateInstructionPatch(this.revision.program);
    program.validateGenericPatch(this.revision.program);
    for (const module of program.moduleValues()) {
      const old = this.revision.program.module(module.path);
      if (!old) continue;
      module.registry.validatePatch(old.registry);
      for (const [id, index] of module.globalIndexes) {
        const prior = old.globalIndexes.get(id);
        if (
          prior !== undefined &&
          old.globals[prior]!.read().type.registry.identical(
            old.globals[prior]!.read().type,
            module.globals[index]!.read().type,
          )
        )
          module.globals[index] = old.globals[prior]!;
      }
    }
    this.attachManagedGlobals(revision);
    this.generation = revision.generation;
    this.revision = revision;
    this.revisions.set(this.generation, revision);
    this.collectHeap(true);
    for (const generation of this.revisions.keys())
      if (!this.referencedRevisions.has(generation)) this.revisions.delete(generation);
    this.epoch++;
  }

  stack(): PublicFrame[] {
    const task = [...this.tasks.values()].find(
      (item) => item.state === "runnable" || item.state === "blocked",
    );
    if (!task) return [];
    return this.debugStack(task);
  }

  private debugStack(task: Task): PublicFrame[] {
    return [...task.frames].reverse().flatMap((frame, depth) => {
      const pc = depth === 0 ? frame.pc : Math.max(0, frame.pc - 1);
      const info = frame.revision.debugFunctions?.get(`${frame.fn.module.path}\0${frame.fn.id}`);
      const lastWirePC = Math.max(0, frame.fn.instructions.length - 1);
      const physical: PublicFrame = {
        reference: { epoch: this.epoch, task: BigInt(task.id), depth: BigInt(depth) },
        generation: BigInt(frame.revision.generation),
        scope: BigInt(task.scope),
        program_hash: frame.revision.program.hash,
        module: frame.fn.module.path,
        function: info?.name ?? frame.fn.id,
        pc: BigInt(Math.min(pc, lastWirePC)),
        locations: (info?.locations.get(pc) ?? []).map((location) => ({
          file: location.file,
          line: BigInt(location.line),
          column: BigInt(location.column),
        })),
      };
      const frames: PublicFrame[] = [];
      for (let site = info?.inline.get(pc) ?? 0; site; ) {
        const note = info!.sites[site - 1]!;
        frames.push({
          ...physical,
          module: note.module,
          function: note.function,
          reference: { ...physical.reference, inline: site },
        });
        physical.locations = [
          { file: note.call.file, line: BigInt(note.call.line), column: BigInt(note.call.column) },
        ];
        site = note.parent;
      }
      frames.push(physical);
      return frames;
    });
  }

  bindings(reference: FrameRef): Bindings {
    if (reference.epoch !== this.epoch)
      throw new VMError("stale frame reference", "stale", "debug");
    const task = this.tasks.get(Number(reference.task));
    const frame = task?.frames[task.frames.length - 1 - Number(reference.depth)];
    if (!frame) throw new VMError("frame is unavailable", "stale", "debug");
    const symbols = frame.revision.debugFunctions?.get(`${frame.fn.module.path}\0${frame.fn.id}`);
    const prefix = reference.inline
      ? symbols?.sites[reference.inline - 1]?.local_prefix
      : undefined;
    if (reference.inline && !prefix)
      throw new VMError("inline frame unavailable", "stale", "debug");
    const pc = reference.depth === 0n ? frame.pc : Math.max(0, frame.pc - 1);
    const names: string[] = [];
    const values: Value[] = [];
    for (const [id, index] of frame.fn.localIndexes) {
      const symbol = symbols?.locals.get(id);
      if ((prefix ? !id.startsWith(prefix) : id.startsWith(".inline.")) || symbol?.generated)
        continue;
      if (
        symbol?.scope &&
        !symbols?.scopes.get(symbol.scope)?.some((r) => r.start <= pc && pc < r.end)
      )
        continue;
      names.push(symbol?.name ?? id);
      values.push(
        symbol?.optimized
          ? stringValue(frame.fn.module.registry, textEncoder.encode("<optimized out>"))
          : cloneValue(localValue(frame.locals[index] ?? frame.localBank.read(index)!)),
      );
    }
    return { ...snapshot(values), names };
  }

  breakpoints(module: string, file: string, lines: (number | bigint)[]): bigint[] {
    const prefix = `${module}\0${file}\0`;
    for (const key of [...this.debugBreakpoints])
      if (key.startsWith(prefix)) this.debugBreakpoints.delete(key);
    const available = new Set<number>();
    for (const [key, fn] of this.revision.debugFunctions ?? []) {
      for (const locations of fn.locations.values())
        for (const location of locations)
          if ((location.module ?? key.split("\0")[0]) === module && location.file === file)
            available.add(location.line);
    }
    const actual: bigint[] = [];
    for (const requested of lines) {
      const line = Number(requested);
      if (!Number.isSafeInteger(line) || line <= 0 || !available.has(line)) continue;
      this.debugBreakpoints.add(`${prefix}${line}`);
      actual.push(BigInt(line));
    }
    return actual;
  }

  debugOpen(
    sources: Record<string, { module: string; path: string; text: string }>,
    entry: string,
  ): void {
    if (this.debugConfigured)
      throw new VMError("debug target is already running", "invalid_request", "debug");
    this.debugSources.clear();
    for (const [path, source] of Object.entries(sources)) this.debugSources.set(path, source);
    this.debugEntry = entry;
  }

  debugRequest(command: string, arguments_: Record<string, unknown>): Record<string, unknown> {
    if (command === "initialize")
      return {
        supportsConfigurationDoneRequest: true,
        supportsTerminateRequest: true,
        supportsDelayedStackTraceLoading: true,
      };
    if (command === "disconnect" || command === "terminate") {
      if (this.debugExecution !== undefined) this.cancel(this.debugExecution);
      this.debugConfigured = false;
      return {};
    }
    if (command === "source") {
      const source = arguments_.source as { path?: unknown } | undefined;
      const path = typeof source?.path === "string" ? source.path : "";
      const value = this.debugSources.get(path);
      if (!value) throw new VMError("unknown source", "invalid_request", "debug.source");
      return { content: value.text, mimeType: "text/x-go" };
    }
    if (command === "setBreakpoints") {
      const source = arguments_.source as { path?: unknown } | undefined;
      const path = typeof source?.path === "string" ? source.path : "";
      const value = this.debugSources.get(path);
      if (!value) throw new VMError("unknown source path", "invalid_request", "debug.breakpoints");
      const requested = Array.isArray(arguments_.breakpoints)
        ? arguments_.breakpoints.flatMap((item) => {
            const line =
              item && typeof item === "object" ? (item as { line?: unknown }).line : undefined;
            return typeof line === "number" || typeof line === "bigint" ? [line] : [];
          })
        : [];
      const actual = new Set(this.breakpoints(value.module, value.path, requested).map(Number));
      return {
        breakpoints: requested.map((line) => ({
          line: Number(line),
          verified: actual.has(Number(line)),
          source: { path },
        })),
      };
    }
    if (command === "configurationDone") {
      if (this.debugConfigured)
        throw new VMError("configuration already completed", "invalid_request", "debug");
      this.debugExecution = this.start(this.debugEntry, []);
      this.debugConfigured = true;
      this.debugTerminated = false;
      return {};
    }
    if (command === "threads") {
      return {
        threads: [...this.tasks.values()].map((task) => ({
          id: task.id,
          name: `task ${task.id} (${task.state})`,
        })),
      };
    }
    if (command === "stackTrace") {
      const taskID = Number(arguments_.threadId);
      const task = this.tasks.get(taskID);
      if (!task) throw new VMError("unknown thread", "invalid_request", "debug.thread");
      const all = this.debugStack(task);
      const start = Math.max(0, Number(arguments_.startFrame ?? 0));
      const levels = Math.min(1000, Math.max(1, Number(arguments_.levels ?? 100)));
      const frames = all.slice(start, start + levels).map((frame) => {
        const handle = this.nextDebugHandle++;
        this.debugFrames.set(handle, frame.reference);
        const location = frame.locations[0];
        const source = location
          ? ([...this.debugSources.entries()].find(
              ([, candidate]) =>
                candidate.module === frame.module && candidate.path === location.file,
            )?.[0] ?? location.file)
          : "";
        return {
          id: handle,
          name: frame.function,
          source: { path: source },
          line: Number(location?.line ?? 1),
          column: Number(location?.column ?? 1),
        };
      });
      return { stackFrames: frames, totalFrames: all.length };
    }
    if (command === "scopes") {
      const frame = this.debugFrames.get(Number(arguments_.frameId));
      if (!frame) throw new VMError("stale frame", "invalid_request", "debug.frame");
      const handle = this.nextDebugHandle++;
      this.debugVariables.set(handle, frame);
      return { scopes: [{ name: "Locals", variablesReference: handle, expensive: false }] };
    }
    if (command === "variables") {
      const reference = this.debugVariables.get(Number(arguments_.variablesReference));
      if (!reference)
        throw new VMError("stale variable reference", "invalid_request", "debug.variables");
      const values = this.bindings(reference);
      const start = Math.max(0, Number(arguments_.start ?? 0));
      const count = Math.min(1000, Math.max(1, Number(arguments_.count ?? 100)));
      return {
        variables: values.roots.slice(start, start + count).map((value, index) => ({
          name: values.names[start + index] ?? String(start + index),
          value: debugValueSummary(value),
          variablesReference: 0,
        })),
      };
    }
    if (command === "pause") {
      const task = this.tasks.get(Number(arguments_.threadId)) ?? this.tasks.values().next().value;
      if (task) this.stopForDebugging("pause", task);
      return {};
    }
    if (["continue", "next", "stepIn", "stepOut"].includes(command)) {
      const task = this.tasks.get(Number(arguments_.threadId)) ?? this.tasks.values().next().value;
      if (!task) throw new VMError("unknown thread", "invalid_request", "debug.thread");
      this.paused = false;
      this.epoch++;
      this.debugFrames.clear();
      this.debugVariables.clear();
      this.debugStepDepth =
        command === "next"
          ? this.debugStack(task).length
          : command === "stepOut"
            ? this.debugStack(task).length - 1
            : Infinity;
      this.debugStepTask = command === "continue" ? undefined : task.id;
      this.debugStepInstruction = arguments_.granularity === "instruction";
      return { allThreadsContinued: true };
    }
    throw new VMError("unsupported DAP request", "invalid_request", "debug.command");
  }
  debugEvents(): Record<string, unknown>[] {
    if (
      this.debugConfigured &&
      !this.debugTerminated &&
      this.debugExecution !== undefined &&
      this.executions.get(this.debugExecution)?.settled
    ) {
      this.debugTerminated = true;
      this.debugEventsQueue.push({ event: "terminated", body: {} });
    }
    return this.debugEventsQueue.splice(0);
  }
  debugOutput(category: string, text: string): void {
    this.debugEventsQueue.push({ event: "output", body: { category, output: text } });
  }

  stats(): Stats {
    if (this.closed) this.guestMemory.close();
    const memory = this.guestMemory.stats();
    const stats: Stats = {
      state: this.closed ? "Closed" : this.closing ? "Closing" : this.paused ? "Paused" : "Running",
      steps: this.stepsOverflow ?? BigInt(this.steps),
      ...memory,
      gcNanos: this.gcNanos,
      activeScopes: BigInt(this.scopes.size),
      tasks: BigInt(this.tasks.size),
      timers: BigInt(this.timers.size),
      ffiCalls: this.ffiCalls,
      ffiBytes: this.ffiBytes,
      generation: BigInt(this.generation),
    };
    if (this.options.profile)
      stats.profile = {
        dispatches: this.profileDispatches,
        opcodes: Object.fromEntries(this.opcodeProfile),
        functions: Object.fromEntries(
          Array.from(this.functionProfile, ([key, value]) => [key, { ...value }]),
        ),
      };
    return stats;
  }

  private finishClose(): void {
    if (this.closed) return;
    for (const timer of this.timers.values()) timer.memory.release();
    this.timers.clear();
    for (const lease of this.dynamicTypeLeases.values()) {
      lease.memory.release();
      lease.resident.release();
    }
    this.dynamicTypeLeases.clear();
    this.dynamicTypes.clear();
    this.dynamicTypeBytes = 0;
    this.reflectedTypes.clear();
    this.reflectedTypeOwners.clear();
    this.pendingReflectedTypes.clear();
    this.storageTypeIDs.clear();
    this.storageConstructionPins.clear();
    this.storageDataPins.clear();
    this.storageConstructionOwners.length = 0;
    this.storageConstructionDepth = 0;
    this.storageTypes.length = 0;
    this.storageTypeKeys.length = 0;
    this.freeStorageTypeIDs.length = 0;
    this.managedCells.clear();
    this.managedCellsByHandle.clear();
    this.managedStorageLayouts.clear();
    this.mapsByHandle.clear();
    this.channelsByHandle.clear();
    this.functionsByHandle.clear();
    this.allocationRoots.length = 0;
    this.closed = true;
    this.guestMemory.close();
    this.pendingActions.push({ kind: "close" });
  }

  close(): void {
    if (this.closing) return;
    this.closing = true;
    for (const storage of this.frameCache) storage.resident.release();
    this.frameCache.length = 0;
    this.frameCacheBytes = 0;
    // WeakMap entries retain their bucket arrays while the VM is retained by
    // a caller. Drop the whole index so cached frame payloads cannot survive
    // close through a PreparedFunction key held by the caller.
    this.frameCacheByFunction = new WeakMap();
    this.interfaceCalls = new WeakMap();
    this.stableGlobalHeaders = new WeakMap();
    for (const execution of this.executions.values()) this.cancel(execution.id);
    for (const taskID of [...(this.scopes.get(0)?.tasks ?? [])]) {
      const task = this.tasks.get(taskID);
      if (task) this.failTask(task, new VMError("VM closed", "canceled", "vm"));
    }
    for (const [id, pending] of this.pendingHost) {
      if (pending.cancelSent) continue;
      pending.cancelSent = true;
      this.pendingFfiBytes -= pending.requestBytes + pending.reserved;
      pending.requestBytes = pending.reserved = 0;
      this.pendingActions.push({ kind: "cancel", id });
    }
    if (!this.tasks.size && !this.pendingHost.size) this.finishClose();
  }
}

function loadOptions(options: VMOptions): LoadOptions {
  return {
    maxImageBytes: options.load?.maxImageBytes ?? DEFAULT_MAX_IMAGE_BYTES,
    maxArtifactBytes: options.load?.maxArtifactBytes ?? 64 * 1024 * 1024,
    ...(options.load?.supportedExtensions && {
      supportedExtensions: [...options.load.supportedExtensions],
    }),
    maxPackages: options.load?.maxPackages ?? 513,
    maxTypeNodes: options.load?.maxTypeNodes ?? 100_000,
  };
}

function requiredIndex(indexes: ReadonlyMap<string, number>, value: string, kind: string): number {
  const index = indexes.get(value);
  if (index === undefined) invalid(`unknown ${kind}`, value);
  return index;
}

function debugValueSummary(value: HostValue): string {
  const data = value.data;
  if (data === "Nil") return "nil";
  if ("Bool" in data) return String(data.Bool);
  if ("Integer" in data) return data.Integer.toString();
  if ("Unsigned" in data) return data.Unsigned.toString();
  if ("FloatBits" in data) return `float(${data.FloatBits})`;
  if ("ComplexBits" in data) return `complex(${data.ComplexBits.real}, ${data.ComplexBits.imag})`;
  if ("String" in data) return quoteBytes(data.String);
  if ("Array" in data) return `[${data.Array.length}]`;
  if ("Struct" in data) return `{${Object.keys(data.Struct).join(", ")}}`;
  if ("Map" in data) return `map(${data.Map})`;
  if ("MapEntries" in data) return `map[${data.MapEntries.length}]`;
  if ("Slice" in data) return `slice(${data.Slice.length}/${data.Slice.capacity})`;
  if ("Pointer" in data) return `pointer(${data.Pointer.object})`;
  if ("Channel" in data) return `channel(${data.Channel.queued.length}/${data.Channel.capacity})`;
  if ("Resource" in data) return `resource(${data.Resource})`;
  return "value";
}

function invalid(message: string, path: string): never {
  throw new VMError(message, "invalid_operation", path);
}

function emptyKey(): { module_path: string; decl_id: string } {
  return { module_path: "", decl_id: "" };
}

function valueFromInterface(value: Value): Value {
  return value.kind === "interface" ? (value.value as Value) : value;
}

function addressKey(address: Address): string {
  const location = storageAddress(address);
  if (location) return `${location.handle.slot}:${location.handle.generation}:${location.offset}`;
  return `${address.root.id}:${address.path
    .map((segment) => {
      if (segment.kind === "field") return `f:${segment.name}`;
      if (segment.kind === "index") return `i:${segment.index}`;
      if (segment.kind === "arrayView") return `a:${segment.start}:${segment.length}`;
      return `t:${segment.type.registry.key(segment.type)}`;
    })
    .join("/")}`;
}

function expectBytes(value: Value, path: string): Uint8Array {
  if (value.kind !== "string" && value.kind !== "bytes") invalid("expected bytes", path);
  return value.value as Uint8Array;
}

function formatPanic(value: Value): string {
  value = valueFromInterface(value);
  if (value.kind === "string") {
    const bytes = value.value as Uint8Array;
    try {
      return strictDecoder.decode(bytes);
    } catch {
      return quoteBytes(bytes);
    }
  }
  return String(value.value ?? "panic");
}

function toVMError(error: unknown): VMError {
  if (error instanceof VMError) return error;
  if (error instanceof Error) {
    const wrapped = new VMError(error.message, "internal", "runtime");
    wrapped.cause = error;
    return wrapped;
  }
  return new VMError(String(error), "internal", "runtime");
}

function floatBits(value: number, width: 32 | 64): bigint {
  const buffer = new ArrayBuffer(width / 8);
  const view = new DataView(buffer);
  if (width === 32) {
    view.setFloat32(0, value, true);
    return BigInt(view.getUint32(0, true));
  }
  view.setFloat64(0, value, true);
  return view.getBigUint64(0, true);
}

function bitsFloat(value: bigint, width: 32 | 64): number {
  const buffer = new ArrayBuffer(width / 8);
  const view = new DataView(buffer);
  if (width === 32) {
    view.setUint32(0, Number(BigInt.asUintN(32, value)), true);
    return view.getFloat32(0, true);
  }
  view.setBigUint64(0, BigInt.asUintN(64, value), true);
  return view.getFloat64(0, true);
}
