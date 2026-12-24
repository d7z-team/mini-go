import {
  CONTRACT,
  IMAGE_HASH_DOMAIN,
  HOST_IMPORTS,
  PRIMITIVE_OPERANDS,
  REFLECT_OPERATIONS,
  Opcode,
  COMPUTE_EXTENSIONS,
  BOUND_IMPORT_SIGNATURE,
  Kind,
  PrimitiveKind,
  OPCODE_ARITIES,
  OPCODE_DESCRIPTOR_TABLES,
  OPCODE_NAMES,
  OPCODE_EFFECTS,
  Effect,
  DESCRIPTOR_FIELDS,
  WIRE_FIELDS,
  STORAGE_PRIMITIVE_BYTES,
} from "./contract.generated";
import {
  JsonNumber,
  VMError,
  array,
  boolean,
  decodeJson,
  fail,
  integer,
  object,
  schemaObject,
  sha256Hex,
  string,
  type JsonValue,
} from "./json";
import {
  TypeRegistry,
  cell,
  decodeConstant,
  declaredMethods,
  functionTypeSignature,
  implementsInterface,
  isInterfaceType,
  runtimeFields,
  parseSignature,
  parseTypeRef,
  primitive,
  resolveAlias,
  typeComparable,
  zero,
  type Cell,
  type FunctionSignature,
  type RuntimeType,
  type TypeRef,
  type Value,
} from "./value";
import { OperatorCode, operatorCode, unaryOperatorCode, type UnaryOperatorCode } from "./operators";
import { operationSet, supportedOperations, verifyAssembly } from "./assembly";
import { instructionPlans, linkInstructions, type InstructionPlan } from "./instruction-contract";
import type { InstructionSet, InstructionHandler } from "./instructions";
import { computeImplementations, type ComputeImplementation } from "./compute";
import type { FrameReferences } from "./reference-plan";
import { prepareFrameReferences } from "./reference-plan";
import { operandSection, wordSection } from "./sections";
import { decodePackageBinary } from "./package-binary";
import { prepareStorageLayout } from "./aggregate-storage";
import { isInlineLayout } from "./frame-storage";

export interface LoadOptions {
  supportedExtensions?: readonly string[];
  maxImageBytes: number;
  maxArtifactBytes: number;
  maxPackages: number;
  maxTypeNodes: number;
}

export interface PreparedOperands {
  inputs: readonly (readonly [number, number])[];
  outputs: readonly number[];
  release: readonly number[];
  releaseBefore: readonly number[];
}

export interface PreparedSelectCase {
  channel: number;
  send?: number;
  value?: number;
  ok?: number;
}

export type PreparedAddressPath =
  | { readonly kind: "field"; readonly field: string }
  | { readonly kind: "index"; readonly local: number }
  | { readonly kind: "indirect" };

export interface PreparedAddressPlan {
  readonly kind: "local" | "upvalue" | "global" | "export";
  readonly index: number;
  readonly module?: PreparedModule;
  readonly path: readonly PreparedAddressPath[];
  readonly targetType: RuntimeType;
}

export interface PreparedTypeCase {
  readonly type?: RuntimeType;
  readonly binding?: number;
  readonly target: number;
  readonly original: boolean;
}

export interface PreparedTypeDispatch {
  readonly subject: number;
  readonly defaultBinding?: number;
  readonly defaultTarget: number;
  readonly cases: readonly PreparedTypeCase[];
}

export interface PreparedExport {
  readonly kind: string;
  readonly id: string;
  readonly type?: RuntimeType;
  readonly untyped: boolean;
}

export interface PreparedInstruction {
  opcode: number;
  /** Compiler-selected primitive lanes: input in low byte, output in high byte. */
  mode: number;
  /** Source-level fuel represented by this dispatch. */
  logicalCost: number;
  name: string;
  queryID?: number;
  queryOps?: bigint;
  extension?: InstructionPlan;
  reflection?: { code: number; name: string; boxed: boolean; effects: number };
  /** Index in the wire instruction array, retained for source/debug mapping. */
  descriptor: Record<string, unknown> | undefined;
  operands: PreparedOperands;
  arity: readonly [number, number];
  inputScratch: boolean;
  /** Effects not already accounted for at a value storage boundary. */
  changesReachability: boolean;
  /** Loader-proven private scalar operation with no allocation or fault exit. */
  privateScalar?: boolean;
  scalarReleases?: boolean;
  compareBranch?: PreparedInstruction;
  compute?: ComputeImplementation | undefined;
  stringAccess?: number;
  elementAccess?: { primitive: number; width: number };
  indirectAccess?: { primitive: number; width: number };
  sliceAddress?: { local: number; index: number; stride: number };
  valueSwitch?: PreparedValueSwitch;
  complexAccess?: { left: number; right: number; result: number };
  effects?: number;
  target?: number;
  local?: number;
  upvalue?: number;
  global?: number;
  stableGlobal?: boolean;
  type?: RuntimeType;
  /** First two operands and first two outputs are read without inputScratch. */
  input0?: readonly [number, number];
  input1?: readonly [number, number];
  output0?: number;
  output1?: number;
  operatorCode?: OperatorCode | UnaryOperatorCode;
  /** Source primitive for the allocation-free scalar lane path. */
  scalarPrimitive?: number;
  /** Scalar positions use kind 3 for a physical offset in the shared bank. */
  scalarInput0?: readonly [number, number];
  scalarInput1?: readonly [number, number];
  scalarOutput?: number;
  rebind?: boolean;
  negate?: boolean;
  expand?: boolean;
  hasCapacity?: boolean;
  elementCount?: number;
  entryCount?: number;
  minMax?: "min" | "max";
  modulePath?: string;
  functionID?: string;
  exportName?: string;
  structFields?: readonly string[];
  selectDefault?: boolean;
  /** Prepared target owned by the caller's immutable Program/revision. */
  callTarget?: PreparedFunction;
  argumentCopies?: readonly boolean[];
  method?: string;
  importName?: string;
  hostImport?: Readonly<{
    route: string;
    name: string;
    contractHash: string;
    receiverHash: string;
    ownership: string;
  }>;
  field?: string;
  fieldPath?: readonly number[];
  /** Prepared frame-local index for map iterator state. */
  iteratorLocal?: number;
  address?: PreparedAddressPlan;
  captures?: readonly PreparedAddressPlan[];
  typeDispatch?: PreparedTypeDispatch;
  exportModule?: PreparedModule;
  exported?: PreparedExport;
  selectIndex?: number;
  selectCases?: readonly PreparedSelectCase[];
}

export interface PreparedBlock {
  readonly first: number;
  readonly count: number;
  readonly fallthrough?: number;
  readonly logicalCost: number;
}

export interface PreparedFunction {
  readonly requiredOps: bigint;
  readonly id: string;
  readonly module: PreparedModule;
  readonly signature: FunctionSignature;
  readonly localTypes: RuntimeType[];
  readonly localIndexes: ReadonlyMap<string, number>;
  readonly cellLocals: ReadonlySet<number>;
  readonly resultLocals: number[];
  readonly upvalueTypes: RuntimeType[];
  readonly upvalueIndexes: ReadonlyMap<string, number>;
  readonly slotTypes: RuntimeType[];
  readonly maxInputArity: number;
  readonly instructions: PreparedInstruction[];
  readonly blocks: readonly PreparedBlock[];
  readonly blockAtPC: readonly number[];
  references?: FrameReferences;
}

export const enum ScalarField {
  Kernel,
  Primitive,
  Operator,
  Left,
  Right,
  Output,
  OutputSlot,
  Cost,
  Target,
  Negate,
  BranchCost,
  Width,
}

export const enum ScalarKernel {
  Boundary,
  Instruction,
  Zero,
  CopyInteger,
  UnaryInteger,
  BinaryInteger,
  CompareInteger,
  CopyFloat,
  UnaryFloat,
  BinaryFloat,
  CompareFloat,
  CopyBool,
  UnaryBool,
  BinaryBool,
  Branch,
  Jump,
  Query,
}

/** Bind validated scalar instructions to dense bank offsets once per layout. */
export function prepareScalarOperations(fn: PreparedFunction, offsets: Uint32Array): Int32Array {
  const operations = new Int32Array(fn.instructions.length * ScalarField.Width);
  const integer = (kind: number | undefined): boolean =>
    kind !== undefined &&
    kind >= PrimitiveKind.PrimitiveInt &&
    kind <= PrimitiveKind.PrimitiveUintptr;
  for (let pc = 0; pc < fn.instructions.length; pc++) {
    const instruction = fn.instructions[pc]!;
    if (!instruction.privateScalar) continue;
    const at = pc * ScalarField.Width;
    operations[at + ScalarField.Cost] = instruction.logicalCost;
    if (!instruction.scalarReleases) {
      operations[at + ScalarField.Kernel] = ScalarKernel.Instruction;
      continue;
    }
    let primitive = instruction.scalarPrimitive!;
    let kernel = ScalarKernel.Boundary;
    const copyKernel = integer(primitive)
      ? ScalarKernel.CopyInteger
      : primitive === PrimitiveKind.PrimitiveBool
        ? ScalarKernel.CopyBool
        : ScalarKernel.CopyFloat;
    switch (instruction.opcode) {
      case Opcode.has_ops:
        kernel = ScalarKernel.Query;
        break;
      case Opcode.zero:
        kernel = ScalarKernel.Zero;
        break;
      case Opcode.load_local:
      case Opcode.store_local:
        kernel = copyKernel;
        break;
      case Opcode.convert: {
        const target = primitiveKind(instruction.type!)!;
        if (integer(primitive) !== integer(target)) {
          operations[at + ScalarField.Kernel] = ScalarKernel.Instruction;
          continue;
        }
        primitive = target;
        kernel = copyKernel;
        break;
      }
      case Opcode.unary:
        kernel = integer(primitive)
          ? ScalarKernel.UnaryInteger
          : primitive === PrimitiveKind.PrimitiveBool
            ? ScalarKernel.UnaryBool
            : ScalarKernel.UnaryFloat;
        break;
      case Opcode.binary: {
        const compare =
          instruction.operatorCode! >= OperatorCode.Equal &&
          instruction.operatorCode! <= OperatorCode.GreaterEqual;
        kernel = integer(primitive)
          ? compare
            ? ScalarKernel.CompareInteger
            : ScalarKernel.BinaryInteger
          : primitive === PrimitiveKind.PrimitiveBool
            ? ScalarKernel.BinaryBool
            : compare
              ? ScalarKernel.CompareFloat
              : ScalarKernel.BinaryFloat;
        break;
      }
      case Opcode.jump:
        kernel = ScalarKernel.Jump;
        break;
      case Opcode.jump_if:
        kernel = ScalarKernel.Branch;
        break;
    }
    if (kernel === ScalarKernel.Boundary) continue;
    const input = (operand: readonly [number, number] | undefined): number => {
      if (!operand) return 0;
      if (operand[0] === 1) return ~operand[1];
      return offsets[operand[0] === 2 ? operand[1] : fn.localTypes.length + operand[1]]!;
    };
    operations[at + ScalarField.Kernel] = kernel;
    operations[at + ScalarField.Primitive] = primitive;
    operations[at + ScalarField.Operator] = instruction.operatorCode ?? 0;
    operations[at + ScalarField.Left] =
      instruction.opcode === Opcode.has_ops
        ? instruction.queryID!
        : instruction.opcode === Opcode.load_local
          ? offsets[instruction.local!]!
          : input(instruction.input0);
    operations[at + ScalarField.Right] = input(instruction.input1);
    const output =
      instruction.opcode === Opcode.store_local
        ? instruction.local!
        : (instruction.output0! & LOCAL_OUTPUT) !== 0
          ? instruction.output0! & ~LOCAL_OUTPUT
          : fn.localTypes.length + instruction.output0!;
    operations[at + ScalarField.Output] = offsets[output] ?? 0;
    operations[at + ScalarField.OutputSlot] = output;
    operations[at + ScalarField.Cost] = instruction.logicalCost;
    operations[at + ScalarField.Target] = instruction.target ?? 0;
    operations[at + ScalarField.Negate] = Number(Boolean(instruction.negate));
    const branch = instruction.compareBranch;
    if (branch?.scalarReleases) {
      operations[at + ScalarField.BranchCost] = branch.logicalCost;
      operations[at + ScalarField.Target] = branch.target!;
      operations[at + ScalarField.Negate] = Number(Boolean(branch.negate));
    }
  }
  return operations;
}

export interface PreparedModule {
  readonly path: string;
  readonly packageName: string;
  readonly registry: TypeRegistry;
  readonly constants: Value[];
  /** Pair-u32 cache for integer constants; two words per constant. */
  readonly constantIntegerBits: Uint32Array;
  readonly constantUntyped: boolean[];
  readonly constantIndexes: ReadonlyMap<string, number>;
  readonly globals: Cell[];
  readonly globalIndexes: ReadonlyMap<string, number>;
  readonly functions: ReadonlyMap<string, PreparedFunction>;
  readonly exports: ReadonlyMap<string, PreparedExport>;
  readonly requirements: ReadonlySet<string>;
  readonly artifactHash: string;
}

function frameMayReferenceHeap(type: RuntimeType): boolean {
  const underlying = type.registry.underlying(type);
  const kind =
    underlying.dynamic?.kind ?? underlying.registry.node(underlying)?.kind ?? underlying.ref.kind;
  // Even an array of scalars can occupy a managed record. FrameStorage
  // decides which aggregates are inline and traces their precise layout.
  if (kind !== Kind.Primitive) return true;
  return (
    underlying.ref.primitive === PrimitiveKind.PrimitiveString ||
    underlying.ref.primitive === PrimitiveKind.PrimitiveError ||
    underlying.ref.primitive === PrimitiveKind.PrimitiveFunction
  );
}

export interface ProgramEntry {
  name: string;
  module: string;
  function: string;
}

class ReadonlyMapSnapshot<K, V> implements ReadonlyMap<K, V> {
  readonly #values: Map<K, V>;

  constructor(source: ReadonlyMap<K, V>) {
    this.#values = new Map(source);
  }

  get size(): number {
    return this.#values.size;
  }
  get(key: K): V | undefined {
    return this.#values.get(key);
  }
  has(key: K): boolean {
    return this.#values.has(key);
  }
  entries(): MapIterator<[K, V]> {
    return this.#values.entries();
  }
  keys(): MapIterator<K> {
    return this.#values.keys();
  }
  values(): MapIterator<V> {
    return this.#values.values();
  }
  forEach(callback: (value: V, key: K, map: ReadonlyMap<K, V>) => void, thisArg?: unknown): void {
    for (const [key, value] of this.#values) callback.call(thisArg, value, key, this);
  }
  [Symbol.iterator](): MapIterator<[K, V]> {
    return this.#values[Symbol.iterator]();
  }
}

class ReadonlySetSnapshot<T> implements ReadonlySet<T> {
  readonly #values: Set<T>;

  constructor(source: ReadonlySet<T>) {
    this.#values = new Set(source);
  }

  get size(): number {
    return this.#values.size;
  }
  has(value: T): boolean {
    return this.#values.has(value);
  }
  entries(): SetIterator<[T, T]> {
    return this.#values.entries();
  }
  keys(): SetIterator<T> {
    return this.#values.keys();
  }
  values(): SetIterator<T> {
    return this.#values.values();
  }
  forEach(callback: (value: T, key: T, set: ReadonlySet<T>) => void, thisArg?: unknown): void {
    for (const value of this.#values) callback.call(thisArg, value, value, this);
  }
  [Symbol.iterator](): SetIterator<T> {
    return this.#values[Symbol.iterator]();
  }
}

export class Program {
  readonly #entries: Map<string, ProgramEntry>;
  readonly #modules: Map<string, PreparedModule>;
  readonly #instances = new Map<string, RuntimeType>();

  private constructor(
    readonly hash: string,
    readonly root: string,
    readonly compilerID: string,
    readonly codeMode: number,
    readonly targetTags: readonly string[],
    readonly capabilities: readonly string[],
    readonly operationSets: readonly bigint[],
    readonly readsClock: boolean,
    private readonly allowedOperations: bigint,
    private readonly instructions: InstructionPlan[],
    entries: Map<string, ProgramEntry>,
    modules: Map<string, PreparedModule>,
  ) {
    this.#entries = new Map(entries);
    this.#modules = new Map(modules);
    const instances: RuntimeType[] = [];
    for (const [path, module] of modules) {
      for (const node of module.registry.typeNodes()) {
        if (!node.instanceModule) continue;
        const type = module.registry.runtime({
          kind: Kind.Named,
          primitive: 0,
          named: node.identity,
          node: node.id,
        });
        if (node.kind !== Kind.Named || node.alias)
          fail("invalid generic type definition", node.id);
        instances.push(type);
        if (node.instanceModule !== path) continue;
        const key = module.registry.key(type);
        const previous = this.#instances.get(key);
        const owner = node.identity.module_path;
        if (!previous || path === owner || (previous.module !== owner && path < previous.module))
          this.#instances.set(key, type);
      }
    }
    for (const type of instances) {
      const selected = this.#instances.get(type.registry.key(type));
      if (
        !selected ||
        (selected !== type &&
          !type.registry.sameInstance(
            type.registry.node(type)!,
            selected.registry,
            selected.registry.node(selected)!,
          ))
      )
        fail("inconsistent generic type definition", type.ref.node);
    }
  }

  materializedType(type: RuntimeType): RuntimeType {
    if (type.ref.kind !== Kind.Named || this.#instances.size === 0) return type;
    return this.#instances.get(type.registry.key(type)) ?? type;
  }

  validateGenericPatch(previous: Program): void {
    for (const [key, type] of previous.#instances) {
      const next = this.#instances.get(key);
      if (
        !next ||
        !type.registry.sameInstance(
          type.registry.node(type)!,
          next.registry,
          next.registry.node(next)!,
        )
      )
        fail("generic type definition changed shape", type.ref.node, "type_shape_changed");
    }
  }

  static async load(bytes: Uint8Array, limits: LoadOptions): Promise<Program> {
    const image = schemaObject(
      await decodeJson(bytes, limits.maxImageBytes),
      "image",
      WIRE_FIELDS.ExecutionImage,
    );
    if (string(image.format, "image.format") !== CONTRACT.execution_format)
      fail("unsupported execution image format", "image.format");
    if (integer(image.version, "image.version") !== CONTRACT.execution_version)
      fail("unsupported execution image version", "image.version");
    if (string(image.contract_id, "image.contract_id") !== CONTRACT.execution_contract)
      fail("unsupported execution image contract", "image.contract_id");
    const compilerID = string(image.compiler_id, "image.compiler_id");
    if (compilerID !== CONTRACT.compiler_id)
      fail("compiler identity mismatch", "image.compiler_id");
    const root = string(image.root, "image.root");
    const codeMode = integer(image.code_mode, "image.code_mode");
    if (codeMode !== 0 && codeMode !== 1) fail("unsupported code mode", "image.code_mode");
    const target = schemaObject(image.target!, "image.target", WIRE_FIELDS.Target);
    const targetTags = array(target.tags, "image.target.tags").map((tag, index) =>
      string(tag, `image.target.tags[${index}]`),
    );
    if (
      !targetTags.includes("minigo") ||
      targetTags.some((tag) => !/^[A-Za-z0-9_.]+$/.test(tag)) ||
      targetTags.some((tag, index) => index > 0 && targetTags[index - 1]! >= tag)
    )
      fail(
        "target tags must be sorted unique canonical names containing minigo",
        "image.target.tags",
      );
    const capabilities = array(image.capabilities, "image.capabilities").map((capability, index) =>
      string(capability, `image.capabilities[${index}]`),
    );
    if (
      capabilities.some((name) => !name.trim()) ||
      capabilities.some((name, index) => index > 0 && capabilities[index - 1]! >= name)
    )
      fail("capabilities must be sorted unique non-empty names", "image.capabilities");
    const packages = object(image.packages!, "image.packages");
    const packageNames = Object.keys(packages);
    if (packageNames.length === 0) fail("execution image contains no packages", "image.packages");
    if (packageNames.length > limits.maxPackages)
      fail("package count exceeds limit", "image.packages", "load_limit");

    const modules = new Map<string, PreparedModule>();
    const artifacts = new Map<string, { artifact: Record<string, JsonValue>; hash: string }>();
    let artifactBytes = 0;
    for (const modulePath of packageNames) {
      const archivePath = `image.packages.${modulePath}`;
      const archive = schemaObject(packages[modulePath]!, archivePath, WIRE_FIELDS.PackageArchive);
      const packageText = string(archive.artifact, `${archivePath}.artifact`);
      const artifactHash = string(archive.artifact_hash, `${archivePath}.artifact_hash`);
      const encodedArtifact = new TextEncoder().encode(JSON.stringify(packageText));
      artifactBytes += encodedArtifact.byteLength;
      if (artifactBytes > limits.maxArtifactBytes)
        fail("artifact bytes exceed limit", archivePath, "load_limit");
      if ((await sha256Hex(encodedArtifact)) !== artifactHash)
        fail("artifact hash mismatch", `${archivePath}.artifact_hash`);
      const artifact = schemaObject(
        decodePackageBinary(packageText),
        `${archivePath}.artifact`,
        WIRE_FIELDS.Artifact,
      );
      if (string(artifact.format, `${archivePath}.artifact.format`) !== CONTRACT.spec.format)
        fail("unsupported artifact format", `${archivePath}.artifact.format`);
      if (integer(artifact.version, `${archivePath}.artifact.version`) !== CONTRACT.spec.version)
        fail("unsupported artifact version", `${archivePath}.artifact.version`);
      if (
        string(artifact.opcode_set, `${archivePath}.artifact.opcode_set`) !==
        CONTRACT.spec.opcode_set
      )
        fail("unsupported opcode set", `${archivePath}.artifact.opcode_set`);
      const module = schemaObject(
        artifact.module!,
        `${archivePath}.artifact.module`,
        WIRE_FIELDS.Module,
      );
      if (string(module.path, `${archivePath}.artifact.module.path`) !== modulePath)
        fail("package key does not match module path", `${archivePath}.artifact.module.path`);
      const packageName = string(module.package, `${archivePath}.artifact.module.package`);
      if (!modulePath.trim() || !packageName.trim())
        fail("module path and package name must be non-empty", `${archivePath}.artifact.module`);
      const table = artifact.type_table;
      const tableObject =
        table === undefined
          ? undefined
          : schemaObject(table, `${archivePath}.artifact.type_table`, WIRE_FIELDS.TypeTable);
      if (
        tableObject &&
        array(tableObject.nodes, `${archivePath}.artifact.type_table.nodes`).length >
          limits.maxTypeNodes
      )
        fail(
          "type node count exceeds limit",
          `${archivePath}.artifact.type_table.nodes`,
          "load_limit",
        );
      artifacts.set(modulePath, {
        artifact,
        hash: artifactHash,
      });
      const registry = new TypeRegistry(modulePath, table);
      modules.set(modulePath, {
        path: modulePath,
        packageName,
        registry,
        constants: [],
        constantIntegerBits: new Uint32Array(
          array(artifact.constants, `${archivePath}.artifact.constants`).length * 2,
        ),
        constantUntyped: [],
        constantIndexes: new Map(),
        globals: [],
        globalIndexes: new Map(),
        functions: new Map(),
        exports: new Map(),
        requirements: new Set(),
        artifactHash,
      });
    }

    const tables = new Map<string, InstructionPlan[]>();
    for (const [modulePath, source] of artifacts)
      tables.set(
        modulePath,
        await instructionPlans(modules.get(modulePath)!.registry, source.artifact.instructions),
      );
    const instructions = linkInstructions(tables);
    const operationBudget = { sets: 0, members: 0 };
    for (const [modulePath, source] of artifacts)
      prepareModule(
        modules.get(modulePath)!,
        source.artifact,
        operationBudget,
        tables.get(modulePath)!,
      );
    if (!modules.has(root)) fail("root module does not exist", "image.root", "link_error");
    validateRequirements(modules, artifacts);
    validatePreparedProgram(modules);
    for (const module of modules.values())
      for (const fn of module.functions.values())
        fn.references = prepareFrameReferences(
          fn,
          fn.localTypes.map(frameMayReferenceHeap),
          fn.slotTypes.map(frameMayReferenceHeap),
        );
    const queryIDs = new Map<bigint, number>();
    let readsClock = false;
    for (const module of modules.values()) {
      for (const fn of module.functions.values()) {
        for (const inst of fn.instructions) {
          if (inst.importName === "host.clock_wall_v1" && !inst.hostImport) readsClock = true;
          if (inst.opcode !== Opcode.has_ops) continue;
          const id = queryIDs.get(inst.queryOps!) ?? queryIDs.size;
          queryIDs.set(inst.queryOps!, id);
          inst.queryID = id;
        }
      }
    }
    verifyAssembly(modules);

    const entries = new Map<string, ProgramEntry>();
    for (const [index, item] of array(image.entries, "image.entries").entries()) {
      const path = `image.entries[${index}]`;
      const entry = schemaObject(item, path, WIRE_FIELDS.Entry);
      const prepared: ProgramEntry = {
        name: string(entry.name, `${path}.name`),
        module: string(entry.module_path, `${path}.module_path`),
        function: string(entry.function_id, `${path}.function_id`),
      };
      if (entries.has(prepared.name)) fail("duplicate entry name", `${path}.name`);
      if (!prepared.name) fail("entry name is empty", `${path}.name`);
      if (prepared.module !== root)
        fail("entry must belong to the root module", `${path}.module_path`, "link_error");
      if (!modules.get(prepared.module)?.functions.has(prepared.function))
        fail("entry function does not exist", path);
      if (modules.get(prepared.module)!.functions.get(prepared.function)!.requiredOps)
        fail("guarded entry function", path);
      entries.set(prepared.name, Object.freeze(prepared));
    }
    if (!entries.size) fail("execution image contains no entries", "image.entries");
    if (codeMode === 0) bindStableGlobals(modules, entries);
    sealPreparedProgram(modules);
    const imageHash = string(image.hash, "image.hash");
    const calculatedHash = await executionImageHash(image);
    if (calculatedHash !== imageHash) fail("execution image hash mismatch", "image.hash");
    return new Program(
      imageHash,
      root,
      compilerID,
      codeMode,
      targetTags,
      capabilities,
      Object.freeze([...queryIDs.keys()]),
      readsClock,
      instructions.reduce(
        (mask, p) =>
          !limits.supportedExtensions || limits.supportedExtensions.includes(p.key)
            ? mask | p.bit
            : mask,
        supportedOperations(limits.supportedExtensions),
      ),
      instructions,
      entries,
      modules,
    );
  }

  bindOperations(names?: readonly string[], bindings?: InstructionSet) {
    let mask = this.allowedOperations & supportedOperations(names);
    const handlers: (InstructionHandler | undefined)[] = this.instructions.map((p) => {
      const handler = bindings?.lookup(p);
      if (!handler || !(this.allowedOperations & p.bit) || (names && !names.includes(p.key)))
        return undefined;
      mask |= p.bit;
      return handler;
    });
    return {
      handlers: Object.freeze(handlers),
      queries: Object.freeze(this.operationSets.map((set) => (set & mask) === set)),
    };
  }

  validateInstructionPatch(previous: Program): void {
    const contracts = new Map(previous.instructions.map((p) => [p.key, p.fingerprint]));
    for (const p of this.instructions) {
      const old = contracts.get(p.key);
      if (old && old !== p.fingerprint)
        fail("instruction contract changed", p.key, "instruction_mismatch");
    }
  }

  function(module: string, id: string): PreparedFunction {
    const fn = this.#modules.get(module)?.functions.get(id);
    if (!fn) throw new VMError(`unknown function ${module}.${id}`, "link_error", "function");
    return fn;
  }

  entry(name: string): ProgramEntry | undefined {
    return this.#entries.get(name);
  }

  module(path: string): PreparedModule | undefined {
    return this.#modules.get(path);
  }

  moduleValues(): IterableIterator<PreparedModule> {
    return this.#modules.values();
  }
}

/** Prove header stability from validated writes and address escapes. */
function bindStableGlobals(
  modules: Map<string, PreparedModule>,
  entries: Map<string, ProgramEntry>,
): void {
  const stable = new Map<PreparedModule, Set<number>>();
  const calledInit = new Set<PreparedModule>();
  for (const module of modules.values()) {
    stable.set(module, new Set(module.globals.map((_, index) => index)));
    for (const value of module.exports.values())
      if (value.kind === "function" && value.id === "fn.init") calledInit.add(module);
  }
  for (const entry of entries.values())
    if (entry.function === "fn.init") calledInit.add(modules.get(entry.module)!);
  const escape = (module: PreparedModule, address: PreparedAddressPlan): void => {
    if (address.kind !== "global" && address.kind !== "export") return;
    const owner = address.kind === "export" ? address.module! : module;
    const root = owner.globals[address.index]!.read().type;
    if (address.path[0]?.kind === "index" && root.registry.underlying(root).ref.kind === Kind.Slice)
      return;
    stable.get(owner)!.delete(address.index);
  };
  for (const module of modules.values())
    for (const fn of module.functions.values())
      for (const instruction of fn.instructions) {
        if (instruction.address) escape(module, instruction.address);
        if (instruction.captures)
          for (const address of instruction.captures) escape(module, address);
        if (instruction.functionID === "fn.init")
          calledInit.add(
            instruction.callTarget?.module ?? modules.get(instruction.modulePath ?? module.path)!,
          );
      }
  for (const module of modules.values())
    for (const fn of module.functions.values()) {
      if (fn.id === "fn.init" && !calledInit.has(module)) continue;
      for (const instruction of fn.instructions)
        if (instruction.opcode === Opcode.store_global)
          stable.get(module)!.delete(instruction.global!);
    }
  for (const module of modules.values())
    for (const fn of module.functions.values())
      for (const instruction of fn.instructions) {
        if (
          instruction.opcode === Opcode.load_global &&
          stable.get(module)!.has(instruction.global!)
        )
          instruction.stableGlobal = true;
      }
}

function prepareModule(
  module: PreparedModule,
  artifact: Record<string, JsonValue>,
  budget: { sets: number; members: number },
  plans: InstructionPlan[],
): void {
  const keys = new Map(plans.map((p) => [p.key, p.bit]));
  for (const [index, item] of array(artifact.constants, `${module.path}.constants`).entries()) {
    const path = `${module.path}.constants[${index}]`;
    const constant = schemaObject(item, path, WIRE_FIELDS.Constant);
    const id = string(constant.id, `${path}.id`);
    if (module.constantIndexes.has(id)) fail("duplicate constant", `${path}.id`);
    if (!constant.type || constant.value === undefined) fail("invalid constant", path);
    const type = module.registry.runtime(parseTypeRef(constant.type, `${path}.type`));
    (module.constantIndexes as Map<string, number>).set(id, module.constants.length);
    const decoded = decodeConstant(type, constant.value);
    module.constants.push(decoded);
    if (decoded.kind === "int" || decoded.kind === "uint") {
      const bits = BigInt.asUintN(64, decoded.value as bigint);
      module.constantIntegerBits[index * 2] = Number(bits & 0xffff_ffffn);
      module.constantIntegerBits[index * 2 + 1] = Number(bits >> 32n);
    }
    module.constantUntyped.push(boolean(constant.untyped, `${path}.untyped`));
  }
  for (const [index, item] of array(artifact.globals, `${module.path}.globals`).entries()) {
    const path = `${module.path}.globals[${index}]`;
    const global = schemaObject(item, path, WIRE_FIELDS.Global);
    const id = string(global.id, `${path}.id`);
    if (module.globalIndexes.has(id)) fail("duplicate global", `${path}.id`);
    if (!global.type) fail("global is missing type", `${path}.type`);
    const type = module.registry.runtime(parseTypeRef(global.type, `${path}.type`));
    (module.globalIndexes as Map<string, number>).set(id, module.globals.length);
    module.globals.push(cell(zero(type)));
  }
  for (const [index, item] of array(artifact.exports, `${module.path}.exports`).entries()) {
    const path = `${module.path}.exports[${index}]`;
    const exported = schemaObject(item, path, WIRE_FIELDS.Export);
    const name = string(exported.name, `${path}.name`);
    if (module.exports.has(name)) fail("duplicate export", `${path}.name`);
    const declaration: { kind: string; id: string; type?: RuntimeType; untyped: boolean } = {
      kind: string(exported.kind, `${path}.kind`),
      id: string(exported.id, `${path}.id`),
      untyped: boolean(exported.untyped, `${path}.untyped`),
    };
    if (exported.type)
      declaration.type = module.registry.runtime(parseTypeRef(exported.type, `${path}.type`));
    (
      module.exports as Map<
        string,
        { kind: string; id: string; type?: RuntimeType; untyped: boolean }
      >
    ).set(name, declaration);
  }

  const functions = array(artifact.functions, `${module.path}.functions`);
  for (const [index, item] of functions.entries()) {
    const path = `${module.path}.functions[${index}]`;
    const raw = schemaObject(item, path, WIRE_FIELDS.Function);
    const id = string(raw.id, `${path}.id`);
    if (module.functions.has(id)) fail("duplicate function", `${path}.id`);
    if (!raw.signature || !raw.code) fail("function is incomplete", path);
    const code = schemaObject(raw.code, `${path}.code`, WIRE_FIELDS.MicroCode);
    const localTypes: RuntimeType[] = [];
    const localIndexes = new Map<string, number>();
    for (const [localIndex, localValue] of array(raw.locals, `${path}.locals`).entries()) {
      const localPath = `${path}.locals[${localIndex}]`;
      const local = schemaObject(localValue, localPath, WIRE_FIELDS.Local);
      const localID = string(local.id, `${localPath}.id`);
      if (localIndexes.has(localID)) fail("duplicate local", `${localPath}.id`);
      if (!local.type) fail("local is missing type", `${localPath}.type`);
      localIndexes.set(localID, localTypes.length);
      localTypes.push(module.registry.runtime(parseTypeRef(local.type, `${localPath}.type`)));
    }
    const upvalueTypes: RuntimeType[] = [];
    const upvalueIndexes = new Map<string, number>();
    for (const [upvalueIndex, upvalueValue] of array(raw.upvalues, `${path}.upvalues`).entries()) {
      const upvaluePath = `${path}.upvalues[${upvalueIndex}]`;
      const upvalue = schemaObject(upvalueValue, upvaluePath, WIRE_FIELDS.Upvalue);
      const upvalueID = string(upvalue.id, `${upvaluePath}.id`);
      if (upvalueIndexes.has(upvalueID)) fail("duplicate upvalue", `${upvaluePath}.id`);
      if (!upvalue.type) fail("upvalue is missing type", `${upvaluePath}.type`);
      upvalueIndexes.set(upvalueID, upvalueTypes.length);
      upvalueTypes.push(module.registry.runtime(parseTypeRef(upvalue.type, `${upvaluePath}.type`)));
    }
    const slotTypes = array(code.types, `${path}.code.types`).map((type, typeIndex) =>
      module.registry.runtime(parseTypeRef(type, `${path}.code.types[${typeIndex}]`)),
    );
    const operandRecords = operandSection(code.operands, `${path}.code.operands`);
    const instructionWords = wordSection(code.instructions, `${path}.code.instructions`);
    const blockWords = wordSection(code.blocks, `${path}.code.blocks`);
    const descriptors = schemaObject(
      code.descriptors!,
      `${path}.code.descriptors`,
      WIRE_FIELDS.DescriptorTables,
    );
    const sets = array(descriptors.opset, path);
    budget.sets += sets.length;
    budget.members += array(raw.required_ops, path).length;
    for (const item of sets) {
      const ops = descriptorList(descriptorRecord(item, path), "ops", path);
      budget.members += ops.length;
      operationSet(ops, path, keys);
    }
    for (const d of array(descriptors.extension, path)) {
      const index = integer(schemaObject(d, path, WIRE_FIELDS.ExtensionPayload).index, path, true);
      if (!plans[index]) fail("invalid instruction index", path);
    }
    if (
      budget.sets > CONTRACT.spec.max_operation_sets ||
      budget.members > CONTRACT.spec.max_operation_members
    )
      fail("operation set limit exceeded", path, "load_limit");
    const instructions: PreparedInstruction[] = [];
    let maxInputArity = 0;
    for (let pc = 0; pc < instructionWords.length / 4; pc++) {
      const instructionPath = `${path}.code.instructions[${pc}]`;
      const opcodeAndMode = instructionWords[pc * 4]!;
      const opcode = opcodeAndMode & 0xffff;
      const mode = opcodeAndMode >>> 16;
      const descriptorIndex = instructionWords[pc * 4 + 1]!;
      const operandIndex = instructionWords[pc * 4 + 2]!;
      const logicalCost = instructionWords[pc * 4 + 3]!;
      if (logicalCost === 0) fail("instruction cost must be positive", `${instructionPath}[3]`);
      let name: string | undefined = OPCODE_NAMES[opcode];
      if (!name || opcode === 0) fail("unknown opcode", `${instructionPath}[0]`);
      const tableName = OPCODE_DESCRIPTOR_TABLES[opcode]!;
      let descriptor: Record<string, unknown> | undefined;
      if (tableName) {
        const table = array(descriptors[tableName], `${path}.code.descriptors.${tableName}`);
        if (descriptorIndex >= table.length)
          fail("descriptor index out of range", `${instructionPath}[1]`);
        descriptor = plainObject(
          table[descriptorIndex]!,
          `${path}.code.descriptors.${tableName}[${descriptorIndex}]`,
          DESCRIPTOR_FIELDS[tableName as keyof typeof DESCRIPTOR_FIELDS],
        );
      } else if (descriptorIndex !== 0) {
        fail("descriptor-free opcode requires descriptor zero", `${instructionPath}[1]`);
      }
      const reflection =
        opcode === Opcode.reflect
          ? REFLECT_OPERATIONS.get(descriptorInteger(descriptor!, "op", instructionPath))
          : undefined;
      if (opcode === Opcode.reflect && !reflection)
        fail("unknown reflection operation", instructionPath);
      if (reflection) name = reflection.name;
      if (operandIndex >= operandRecords.length)
        fail("operand index out of range", `${instructionPath}[2]`);
      const prepared = {
        opcode,
        mode,
        logicalCost,
        name,
        ...(reflection && { reflection }),
        descriptor,
        operands: operandRecords[operandIndex]!,
      };
      const extension =
        opcode === Opcode.extension
          ? plans[descriptorInteger(descriptor!, "index", instructionPath, true)]
          : undefined;
      if (
        opcode === Opcode.extension &&
        (!extension || mode !== 0 || logicalCost !== extension.cost)
      )
        fail("invalid instruction encoding", instructionPath);
      const arity: [number, number] = extension
        ? [extension.inputs.length, extension.outputs.length]
        : instructionArity(prepared, instructionPath);
      instructions.push({
        ...prepared,
        ...(extension && { extension }),
        ...(opcode === Opcode.has_ops && {
          queryOps: operationSet(descriptorList(descriptor!, "ops", path), path, keys),
        }),
        arity,
        changesReachability:
          extension !== undefined ||
          reflection !== undefined ||
          COMPUTE_EXTENSIONS.has(opcode) ||
          [
            "timer_arm",
            "timer_disarm",
            "mutex_lock",
            "mutex_try_lock",
            "mutex_unlock",
            "make_closure",
            "make_sequence",
            "make_map",
            "make_slice",
            "make_waitable",
            "delete",
            "clear",
            "waitable_close",
            "init_module",
            "spawn",
            "call_import",
            "select",
          ].includes(name),
        inputScratch:
          extension !== undefined ||
          reflection !== undefined ||
          COMPUTE_EXTENSIONS.has(opcode) ||
          arity[0] > 2 ||
          [
            Opcode.return,
            Opcode.call_value,
            Opcode.call_direct,
            Opcode.tail_call_direct,
            Opcode.call_interface,
            Opcode.make_sequence,
            Opcode.make_map,
            Opcode.make_struct,
            Opcode.make_slice,
            Opcode.slice,
            Opcode.append,
            Opcode.spawn,
            Opcode.call_import,
            Opcode.min_max,
          ].some((op) => op === opcode),
      });
      maxInputArity = Math.max(maxInputArity, prepared.operands.inputs.length);
    }
    const blocks: PreparedBlock[] = [];
    const blockAtPC = new Array<number>(instructions.length);
    let expectedFirst = 0;
    for (let blockIndex = 0; blockIndex < blockWords.length / 4; blockIndex++) {
      const blockPath = `${path}.code.blocks[${blockIndex}]`;
      const first = blockWords[blockIndex * 4]!;
      const count = blockWords[blockIndex * 4 + 1]!;
      const fallthrough = blockWords[blockIndex * 4 + 2]!;
      const logicalCost = blockWords[blockIndex * 4 + 3]!;
      if (first !== expectedFirst || count === 0 || first + count > instructions.length)
        fail("basic blocks must be contiguous non-empty executable ranges", blockPath);
      let calculatedCost = 0;
      for (let pc = first; pc < first + count; pc++) {
        calculatedCost += instructions[pc]!.logicalCost;
        blockAtPC[pc] = blockIndex;
      }
      if (logicalCost !== calculatedCost) fail("basic block cost mismatch", `${blockPath}.cost`);
      const prepared: PreparedBlock = {
        first,
        count,
        logicalCost,
        ...(fallthrough === MAX_U32 ? {} : { fallthrough }),
      };
      if (prepared.fallthrough !== undefined && prepared.fallthrough >= blockWords.length / 4)
        fail("basic block fallthrough is out of range", `${blockPath}.fallthrough`);
      blocks.push(Object.freeze(prepared));
      expectedFirst += count;
    }
    if (instructions.length !== 0 && (blocks.length === 0 || expectedFirst !== instructions.length))
      fail("basic blocks do not cover executable instructions", `${path}.code.blocks`);
    const seenResults = new Set<string>();
    const resultLocals = array(raw.result_locals, `${path}.result_locals`).map(
      (result, resultIndex) => {
        const resultID = string(result, `${path}.result_locals[${resultIndex}]`);
        if (seenResults.has(resultID))
          fail("duplicate result local", `${path}.result_locals[${resultIndex}]`);
        seenResults.add(resultID);
        const local = localIndexes.get(resultID);
        if (local === undefined)
          fail("unknown result local", `${path}.result_locals[${resultIndex}]`);
        return local;
      },
    );
    const signature = parseSignature(raw.signature, `${path}.signature`);
    if (localTypes.length < signature.params.length)
      fail("function has fewer locals than parameters", `${path}.locals`);
    if (resultLocals.length && resultLocals.length !== signature.results.length)
      fail("result locals do not match function results", `${path}.result_locals`);
    const cellLocals = new Set<number>();
    // Named results remain addressable through defer/recover and therefore
    // need stable cells even without an explicit address/capture instruction.
    for (const result of resultLocals) cellLocals.add(result);
    for (const instruction of instructions) {
      const descriptor = instruction.descriptor ?? {};
      if (instruction.name === "address_of") {
        if (descriptor.kind === "local") {
          const index = localIndexes.get(String(descriptor.local));
          if (index !== undefined) {
            const first = descriptorList(descriptor, "path", path)[0] as
              | Record<string, unknown>
              | undefined;
            if (first?.kind !== "index" || underlyingKind(localTypes[index]!) !== Kind.Slice)
              cellLocals.add(index);
          }
        }
      } else if (instruction.name === "make_closure") {
        for (const capture of descriptorList(descriptor, "captures", path)) {
          const address = descriptorRecord(capture, path);
          if (address.kind !== "local") continue;
          const index = localIndexes.get(String(address.local));
          if (index !== undefined) cellLocals.add(index);
        }
      }
    }
    const fn: PreparedFunction = {
      requiredOps: operationSet(array(raw.required_ops, path + ".required_ops"), path, keys),
      id,
      module,
      signature,
      localTypes,
      localIndexes,
      cellLocals,
      resultLocals,
      upvalueTypes,
      upvalueIndexes,
      slotTypes,
      maxInputArity,
      instructions,
      blocks,
      blockAtPC,
    };
    (module.functions as Map<string, PreparedFunction>).set(id, fn);
  }
}

function sealPreparedProgram(modules: Map<string, PreparedModule>): void {
  for (const module of modules.values()) {
    for (const fn of module.functions.values()) {
      Object.defineProperties(fn, {
        localIndexes: { value: new ReadonlyMapSnapshot(fn.localIndexes) },
        upvalueIndexes: { value: new ReadonlyMapSnapshot(fn.upvalueIndexes) },
      });
      Object.freeze(fn.localTypes);
      Object.freeze(fn.resultLocals);
      Object.freeze(fn.upvalueTypes);
      Object.freeze(fn.slotTypes);
      Object.freeze(fn.blocks);
      Object.freeze(fn.blockAtPC);
      for (const instruction of fn.instructions) {
        Object.freeze(instruction.operands.inputs);
        Object.freeze(instruction.operands.outputs);
        Object.freeze(instruction.operands.release);
        Object.freeze(instruction.operands.releaseBefore);
        Object.freeze(instruction.operands);
        // The verifier has compiled every static field into typed metadata.
        // Drop the wire object so execution cannot retain a second decoding
        // path or observe mutable descriptor state.
        instruction.descriptor = undefined;
        Object.freeze(instruction);
      }
      Object.freeze(fn.instructions);
      Object.freeze(fn);
    }
    Object.defineProperties(module, {
      constantIndexes: { value: new ReadonlyMapSnapshot(module.constantIndexes) },
      globalIndexes: { value: new ReadonlyMapSnapshot(module.globalIndexes) },
      functions: { value: new ReadonlyMapSnapshot(module.functions) },
      exports: { value: new ReadonlyMapSnapshot(module.exports) },
      requirements: { value: new ReadonlySetSnapshot(module.requirements) },
    });
    for (const exported of module.exports.values()) Object.freeze(exported);
    Object.freeze(module.constants);
    Object.freeze(module.constantUntyped);
    Object.freeze(module);
  }
}

type ArtifactSource = { artifact: Record<string, JsonValue>; hash: string };

async function executionImageHash(image: Record<string, JsonValue>): Promise<string> {
  const encoder = new TextEncoder();
  const parts: Uint8Array[] = [encoder.encode(IMAGE_HASH_DOMAIN)];
  const count = (value: number): void => {
    const bytes = new Uint8Array(8);
    new DataView(bytes.buffer).setBigUint64(0, BigInt(value), true);
    parts.push(bytes);
  };
  const text = (value: string): void => {
    const bytes = encoder.encode(value);
    count(bytes.length);
    parts.push(bytes);
  };
  text(string(image.format, "image.format"));
  count(integer(image.version, "image.version"));
  text(string(image.compiler_id, "image.compiler_id"));
  text(string(image.contract_id, "image.contract_id"));
  count(integer(image.code_mode, "image.code_mode"));
  const tags = array(object(image.target!, "image.target").tags, "image.target.tags");
  count(tags.length);
  for (const tag of tags) text(string(tag, "image.target.tags"));
  text(string(image.root, "image.root"));
  const entries = array(image.entries, "image.entries");
  count(entries.length);
  for (const value of entries) {
    const entry = object(value, "image.entries");
    for (const field of ["name", "module_path", "function_id"])
      text(string(entry[field], `image.entries.${field}`));
  }
  const capabilities = array(image.capabilities, "image.capabilities");
  count(capabilities.length);
  for (const capability of capabilities) text(string(capability, "image.capabilities"));
  const packages = object(image.packages!, "image.packages");
  const paths = Object.keys(packages).map((text) => ({ text, bytes: encoder.encode(text) }));
  paths.sort((left, right) => {
    for (let i = 0; i < Math.min(left.bytes.length, right.bytes.length); i++) {
      const difference = left.bytes[i]! - right.bytes[i]!;
      if (difference) return difference;
    }
    return left.bytes.length - right.bytes.length;
  });
  count(paths.length);
  for (const path of paths) {
    count(path.bytes.length);
    parts.push(path.bytes);
    text(
      string(object(packages[path.text]!, path.text).artifact_hash, `${path.text}.artifact_hash`),
    );
  }
  const data = new Uint8Array(parts.reduce((size, part) => size + part.length, 0));
  let offset = 0;
  for (const part of parts) {
    data.set(part, offset);
    offset += part.length;
  }
  return sha256Hex(data);
}

function validateRequirements(
  modules: Map<string, PreparedModule>,
  artifacts: Map<string, ArtifactSource>,
): void {
  for (const [modulePath, source] of artifacts) {
    const owner = modules.get(modulePath)!;
    const requirements = array(source.artifact.requirements, `${modulePath}.requirements`);
    for (const [index, item] of requirements.entries()) {
      const path = `${modulePath}.requirements[${index}]`;
      const requirement = schemaObject(item, path, WIRE_FIELDS.Requirement);
      if (string(requirement.kind, `${path}.kind`) !== "source")
        fail("unknown requirement kind", `${path}.kind`, "link_error");
      const dependencyPath = string(requirement.module_path, `${path}.module_path`);
      if (!dependencyPath.trim() || owner.requirements.has(dependencyPath))
        fail("empty or duplicate module requirement", `${path}.module_path`, "link_error");
      const dependency = modules.get(dependencyPath);
      const dependencySource = artifacts.get(dependencyPath);
      if (!dependency || !dependencySource)
        fail("required module is missing", `${path}.module_path`, "missing_dependency");
      const names = new Set<string>();
      for (const [exportIndex, value] of array(requirement.exports, `${path}.exports`).entries()) {
        const name = string(value, `${path}.exports[${exportIndex}]`);
        if (!name.trim() || name !== name.trim() || names.has(name))
          fail("invalid or duplicate required export", `${path}.exports[${exportIndex}]`);
        names.add(name);
        if (!dependency.exports.has(name) && !dependency.registry.hasNamed(dependencyPath, name))
          fail("required export is missing", `${path}.exports[${exportIndex}]`, "missing_export");
      }
      (owner.requirements as Set<string>).add(dependencyPath);
    }
  }

  const state = new Map<string, number>();
  const visit = (modulePath: string): void => {
    const current = state.get(modulePath) ?? 0;
    if (current === 2) return;
    if (current === 1) fail("module dependency cycle", modulePath, "dependency_cycle");
    state.set(modulePath, 1);
    for (const dependency of modules.get(modulePath)!.requirements) visit(dependency);
    state.set(modulePath, 2);
  };
  for (const modulePath of modules.keys()) visit(modulePath);
}

const LOCAL_OUTPUT = 0x80000000;
const MAX_U32 = 0xffffffff;
const DIRECT_LOCAL_OUTPUTS = new Set([
  "zero",
  "unary",
  "binary",
  "load_index",
  "len",
  "cap",
  "convert",
  "get_path",
  "call_direct",
  "map_iter_next",
  "string_decode_rune",

  "min_max",
]);

function isIntegerScalar(type: RuntimeType): boolean {
  const primitive = type.registry.underlying(type).ref;
  return (
    primitive.kind === Kind.Primitive &&
    ((primitive.primitive >= PrimitiveKind.PrimitiveInt &&
      primitive.primitive <= PrimitiveKind.PrimitiveInt64) ||
      (primitive.primitive >= PrimitiveKind.PrimitiveUint &&
        primitive.primitive <= PrimitiveKind.PrimitiveUintptr))
  );
}

function underlyingKind(type: RuntimeType): number {
  return type.registry.underlying(type).ref.kind;
}

function primitiveKind(type: RuntimeType): number | undefined {
  const ref = type.registry.underlying(type).ref;
  return ref.kind === Kind.Primitive ? ref.primitive : undefined;
}

function elementType(type: RuntimeType): RuntimeType | undefined {
  return type.registry.element(type);
}

function isScalarPrimitive(kind: number | undefined): kind is number {
  return (
    kind === PrimitiveKind.PrimitiveBool ||
    (kind !== undefined &&
      kind >= PrimitiveKind.PrimitiveInt &&
      kind <= PrimitiveKind.PrimitiveFloat64)
  );
}

export function isNilAssignable(type: RuntimeType): boolean {
  return (
    primitiveKind(type) === PrimitiveKind.PrimitiveError ||
    [
      Kind.Any,
      Kind.Interface,
      Kind.Pointer,
      Kind.Slice,
      Kind.Map,
      Kind.Function,
      Kind.Waitable,
    ].some((kind) => kind === underlyingKind(type))
  );
}

function validatePreparedProgram(modules: Map<string, PreparedModule>): void {
  for (const module of modules.values()) {
    for (const [name, exported] of module.exports) {
      const path = `${module.path}.exports.${name}`;
      if (!name.trim()) fail("export name is empty", path);
      if (
        (exported.kind === "const" && !module.constantIndexes.has(exported.id)) ||
        (exported.kind === "global" && !module.globalIndexes.has(exported.id)) ||
        (exported.kind === "function" && !module.functions.has(exported.id)) ||
        (exported.kind === "type" &&
          !module.registry.hasNamed(module.path, name) &&
          !exported.type) ||
        !["const", "global", "function", "type"].includes(exported.kind)
      )
        fail("export target is invalid", path, "link_error");
      if (exported.kind === "type" && exported.type)
        validateTypeDescriptor(module, exported.type.ref, `${path}.type`);
      if (exported.untyped && exported.kind !== "const")
        fail("only constant exports may be untyped", path);
    }
    for (const fn of module.functions.values()) validateFunction(fn, modules);
  }
}

function validateFunction(fn: PreparedFunction, modules: Map<string, PreparedModule>): void {
  for (const [pc, instruction] of fn.instructions.entries()) {
    const path = `${fn.module.path}.${fn.id}.instructions[${pc}]`;
    validateOperands(fn, instruction, path);
    validateDescriptor(fn, instruction, modules, path);
    validateInstructionTypes(fn, instruction, path);
    prepareInstructionMetadata(fn, instruction);
  }
  validateSlotInitialization(fn);
  for (let pc = 0; pc < fn.instructions.length; pc++) {
    const compare = fn.instructions[pc]!;
    if (!compare.privateScalar) continue;
    const branch = fn.instructions[pc + 1];
    if (
      (compare.opcode === Opcode.has_ops ||
        (compare.opcode === Opcode.binary &&
          compare.operatorCode! >= OperatorCode.Equal &&
          compare.operatorCode! <= OperatorCode.GreaterEqual &&
          compare.scalarPrimitive! >= PrimitiveKind.PrimitiveInt &&
          compare.scalarPrimitive! <= PrimitiveKind.PrimitiveUintptr)) &&
      branch?.privateScalar &&
      branch.opcode === Opcode.jump_if &&
      branch.input0![0] === 0 &&
      branch.input0![1] === compare.output0 &&
      branch.operands.releaseBefore.length === 0 &&
      branch.operands.release.includes(compare.output0!)
    )
      compare.compareBranch = branch;
  }
}

function prepareAddressPlan(descriptor: Record<string, unknown>): PreparedAddressPlan {
  const path = descriptorList(descriptor, "path", "address").map((raw) => {
    const segment = descriptorRecord(raw, "address path");
    const kind = segment.kind;
    if (kind === "field")
      return Object.freeze({ kind, field: segment.field as string }) satisfies PreparedAddressPath;
    if (kind === "index")
      return Object.freeze({ kind, local: segment.$index as number }) satisfies PreparedAddressPath;
    return Object.freeze({ kind: "indirect" }) satisfies PreparedAddressPath;
  });
  const plan = {
    kind: descriptor.kind as PreparedAddressPlan["kind"],
    index: descriptor.$index as number,
    path: Object.freeze(path),
    targetType: descriptor.$targetType as RuntimeType,
  };
  const module = descriptor.$module as PreparedModule | undefined;
  return Object.freeze(module ? { ...plan, module } : plan);
}

function prepareInstructionMetadata(fn: PreparedFunction, instruction: PreparedInstruction): void {
  instruction.compute = computeImplementations.get(instruction.opcode);
  instruction.effects =
    instruction.reflection?.effects ?? OPCODE_EFFECTS[instruction.opcode] ?? 255;
  const input0 = instruction.operands.inputs[0];
  const input1 = instruction.operands.inputs[1];
  const output0 = instruction.operands.outputs[0];
  const output1 = instruction.operands.outputs[1];
  if (input0 !== undefined) instruction.input0 = input0;
  if (input1 !== undefined) instruction.input1 = input1;
  if (output0 !== undefined) instruction.output0 = output0;
  if (output1 !== undefined) instruction.output1 = output1;
  const descriptor = instruction.descriptor ?? {};
  if (typeof descriptor.operator === "string" && instruction.name !== "min_max") {
    instruction.operatorCode =
      instruction.name === "unary"
        ? unaryOperatorCode(descriptor.operator)
        : operatorCode(descriptor.operator);
  }
  if (instruction.name === "min_max") instruction.minMax = descriptor.operator as "min" | "max";
  if (typeof descriptor.$target === "number") instruction.target = descriptor.$target;
  if (typeof descriptor.$local === "number") instruction.local = descriptor.$local;
  if (typeof descriptor.$upvalue === "number") instruction.upvalue = descriptor.$upvalue;
  if (typeof descriptor.$global === "number") instruction.global = descriptor.$global;
  if (descriptor.$type && typeof descriptor.$type === "object")
    instruction.type = descriptor.$type as RuntimeType;
  if (typeof descriptor.method === "string") instruction.method = descriptor.method;
  if (instruction.name === "call_import") {
    instruction.importName = String(descriptor.name);
    if (descriptor.route)
      instruction.hostImport = Object.freeze({
        route: String(descriptor.route),
        name: String(descriptor.name),
        contractHash: String(descriptor.contract_hash),
        receiverHash: String(descriptor.receiver_hash ?? ""),
        ownership: String(descriptor.ownership),
      });
  }
  if (typeof descriptor.field === "string") instruction.field = descriptor.field;
  if (typeof descriptor.module_path === "string")
    instruction.modulePath = descriptor.module_path || fn.module.path;
  if (typeof descriptor.function === "string") instruction.functionID = descriptor.function;
  if (typeof descriptor.export === "string") instruction.exportName = descriptor.export;
  if (descriptor.rebind === true) instruction.rebind = true;
  if (descriptor.negate === true) instruction.negate = true;
  if (descriptor.expand === true) instruction.expand = true;
  if (descriptor.has_capacity === true) instruction.hasCapacity = true;
  if (typeof descriptor.element_count === "number")
    instruction.elementCount = descriptor.element_count;
  if (typeof descriptor.entry_count === "number") instruction.entryCount = descriptor.entry_count;
  if (instruction.name === "make_struct")
    instruction.structFields = Object.freeze(
      descriptorList(descriptor, "fields", instruction.name).map(String),
    );
  if (
    (instruction.name === "map_iter_init" ||
      instruction.name === "map_iter_next" ||
      instruction.name === "map_iter_close") &&
    typeof descriptor.$local === "number"
  )
    instruction.iteratorLocal = descriptor.$local;
  if (instruction.name === "get_path") {
    const fields = descriptorList(descriptor, "fields", instruction.name);
    instruction.fieldPath = Object.freeze(fields.map((field) => Number(field)));
  }
  if (instruction.name === "make_closure") {
    instruction.captures = Object.freeze(
      descriptorList(descriptor, "captures", instruction.name).map((capture) =>
        prepareAddressPlan(descriptorRecord(capture, instruction.name)),
      ),
    );
  }
  if (instruction.name === "address_of") instruction.address = prepareAddressPlan(descriptor);
  if (instruction.name === "type_dispatch") {
    const defaultBinding = descriptor.$default_local as number | undefined;
    instruction.typeDispatch = Object.freeze({
      subject: descriptor.$subject as number,
      ...(defaultBinding === undefined ? {} : { defaultBinding }),
      defaultTarget: descriptor.$target as number,
      cases: Object.freeze(
        descriptorList(descriptor, "cases", instruction.name).map((raw) => {
          const candidate = descriptorRecord(raw, instruction.name);
          const type = candidate.$type as RuntimeType | undefined;
          const binding = candidate.$binding as number | undefined;
          return Object.freeze({
            ...(type === undefined ? {} : { type }),
            ...(binding === undefined ? {} : { binding }),
            target: candidate.$target as number,
            original: candidate.original === true,
          });
        }),
      ),
    });
  }
  if (instruction.name === "load_export") {
    instruction.exportModule = descriptor.$module as PreparedModule;
    instruction.exported = descriptor.$export as PreparedExport;
  }
  if (instruction.name === "select") {
    instruction.selectDefault = descriptor.default === true;
    instruction.selectIndex = descriptor.$index as number;
    instruction.selectCases = Object.freeze(
      descriptorList(descriptor, "cases", instruction.name).map((value) => {
        const selected = descriptorRecord(value, instruction.name);
        const result: PreparedSelectCase = { channel: selected.$channel as number };
        if (selected.$send !== undefined) result.send = selected.$send as number;
        if (selected.$value !== undefined) result.value = selected.$value as number;
        if (selected.$ok !== undefined) result.ok = selected.$ok as number;
        return result;
      }),
    );
  }
  const inputType = (index: number): RuntimeType | undefined => {
    const operand = instruction.operands.inputs[index];
    if (!operand) return undefined;
    if (operand[0] === 0) return fn.slotTypes[operand[1]];
    if (operand[0] === 1) return fn.module.constants[operand[1]]?.type;
    return fn.localTypes[operand[1]];
  };
  const scalar = inputType(0) ? primitiveKind(inputType(0)!) : undefined;
  if (
    (instruction.opcode === Opcode.call_direct || instruction.opcode === Opcode.tail_call_direct) &&
    instruction.callTarget
  ) {
    const callee = instruction.callTarget;
    const copies = callee.signature.params.map((_, index) => {
      const source = inputType(index);
      const target = callee.localTypes[index]!;
      const layout = prepareStorageLayout(target);
      return (
        source !== undefined &&
        instruction.operands.inputs[index]?.[0] !== 1 &&
        !callee.cellLocals.has(index) &&
        target.registry.identical(source, target) &&
        isInlineLayout(layout)
      );
    });
    if (copies.some(Boolean)) instruction.argumentCopies = Object.freeze(copies);
  }
  const directAccess = (
    type: RuntimeType | undefined,
  ): { primitive: number; width: number } | undefined => {
    const primitive = type ? primitiveKind(type) : undefined;
    return primitive !== undefined &&
      primitive >= PrimitiveKind.PrimitiveBool &&
      primitive <= PrimitiveKind.PrimitiveFloat64 &&
      primitive !== PrimitiveKind.PrimitiveString
      ? { primitive, width: STORAGE_PRIMITIVE_BYTES[primitive]! }
      : undefined;
  };
  if (instruction.opcode === Opcode.load_index && inputType(0)) {
    const type = inputType(0)!;
    if (underlyingKind(type) === Kind.Slice || underlyingKind(type) === Kind.Array) {
      const access = directAccess(elementType(type));
      if (access) instruction.elementAccess = access;
    }
  }
  if (instruction.opcode === Opcode.load_indirect || instruction.opcode === Opcode.store_indirect) {
    const pointer = inputType(0);
    const access = directAccess(pointer ? elementType(pointer) : undefined);
    if (access) instruction.indirectAccess = access;
  }
  const address = instruction.address;
  if (
    address?.kind === "local" &&
    address.path.length === 1 &&
    address.path[0]?.kind === "index" &&
    !fn.cellLocals.has(address.index) &&
    !fn.cellLocals.has(address.path[0].local) &&
    underlyingKind(fn.localTypes[address.index]!) === Kind.Slice
  ) {
    instruction.sliceAddress = {
      local: address.index,
      index: address.path[0].local,
      stride: prepareStorageLayout(address.targetType).size,
    };
  }
  const target = instruction.output0;
  const resultType =
    target === undefined
      ? undefined
      : target >= LOCAL_OUTPUT
        ? fn.localTypes[target - LOCAL_OUTPUT]
        : fn.slotTypes[target];
  const resultPrimitive = resultType ? primitiveKind(resultType) : undefined;
  if (
    ([Opcode.zero, Opcode.unary, Opcode.binary, Opcode.convert] as readonly number[]).includes(
      instruction.opcode,
    ) &&
    (scalar === PrimitiveKind.PrimitiveComplex64 ||
      scalar === PrimitiveKind.PrimitiveComplex128 ||
      resultPrimitive === PrimitiveKind.PrimitiveComplex64 ||
      resultPrimitive === PrimitiveKind.PrimitiveComplex128)
  )
    instruction.complexAccess = Object.freeze({
      left: scalar ?? 0,
      right: inputType(1) ? (primitiveKind(inputType(1)!) ?? 0) : 0,
      result: resultPrimitive ?? 0,
    });
  if (
    scalar === PrimitiveKind.PrimitiveString &&
    (instruction.opcode === Opcode.load_index || instruction.opcode === Opcode.string_decode_rune)
  )
    instruction.stringAccess = instruction.opcode;
  const directPrimitive = isScalarPrimitive(scalar);
  const scalarConversion =
    instruction.name === "convert" &&
    directPrimitive &&
    isScalarPrimitive(resultPrimitive) &&
    (scalar === PrimitiveKind.PrimitiveBool) ===
      (resultPrimitive === PrimitiveKind.PrimitiveBool) &&
    !(
      scalar! >= PrimitiveKind.PrimitiveFloat32 && resultPrimitive < PrimitiveKind.PrimitiveFloat32
    );
  if (
    directPrimitive &&
    instruction.operatorCode !== OperatorCode.Complex &&
    (scalarConversion ||
      ["unary", "binary", "jump_if"].includes(instruction.name) ||
      (instruction.name === "load_local" && !fn.cellLocals.has(instruction.local!)) ||
      (instruction.name === "store_local" &&
        !fn.cellLocals.has(instruction.local!) &&
        primitiveKind(fn.localTypes[instruction.local!]!) === scalar &&
        !instruction.rebind))
  )
    instruction.scalarPrimitive = scalar;
  else if (
    ["const", "zero", "has_ops"].includes(instruction.name) &&
    isScalarPrimitive(resultPrimitive)
  )
    instruction.scalarPrimitive = resultPrimitive;
  const riskyOperator =
    instruction.operatorCode === OperatorCode.Divide ||
    instruction.operatorCode === OperatorCode.Remainder ||
    instruction.operatorCode === OperatorCode.ShiftLeft ||
    instruction.operatorCode === OperatorCode.ShiftRight;
  instruction.privateScalar =
    instruction.logicalCost > 0 &&
    ((instruction.effects ?? 255) &
      (Effect.Call | Effect.Suspend | Effect.Host | Effect.Control)) ===
      0 &&
    (instruction.name === "jump" ||
      (instruction.scalarPrimitive !== undefined &&
        !riskyOperator &&
        [
          "zero",
          "unary",
          "binary",
          "convert",
          "load_local",
          "store_local",
          "jump_if",
          "has_ops",
        ].includes(instruction.name)));
  instruction.scalarReleases = [
    ...instruction.operands.releaseBefore,
    ...instruction.operands.release,
  ].every((slot) => isScalarPrimitive(primitiveKind(fn.slotTypes[slot]!)));
  if (instruction.scalarPrimitive !== undefined) {
    const position = (input: readonly [number, number]): readonly [number, number] => {
      if (input[0] === 1) return input;
      return Object.freeze([3, input[0] === 2 ? input[1] : fn.localTypes.length + input[1]]);
    };
    if (instruction.input0) instruction.scalarInput0 = position(instruction.input0);
    if (instruction.input1) instruction.scalarInput1 = position(instruction.input1);
    if (instruction.output0 !== undefined) {
      const output = instruction.output0;
      instruction.scalarOutput =
        0x40000000 |
        ((output & LOCAL_OUTPUT) !== 0 ? output & ~LOCAL_OUTPUT : fn.localTypes.length + output);
    }
    if (instruction.privateScalar)
      instruction.effects = (instruction.effects ?? 0) & ~Effect.Allocate;
  }
}

function validateOperands(
  fn: PreparedFunction,
  instruction: PreparedInstruction,
  path: string,
): void {
  const operands = instruction.operands;
  const arity = instruction.arity;
  if (operands.inputs.length !== arity[0] || operands.outputs.length !== arity[1])
    fail("operand arity mismatch", path, "invalid_operand");
  for (const [index, input] of operands.inputs.entries()) {
    const inputPath = `${path}.inputs[${index}]`;
    const [kind, slot] = input;
    validateU32(slot, `${inputPath}[1]`);
    if (kind === 0 && slot < fn.slotTypes.length) continue;
    if (kind === 1 && slot < fn.module.constants.length) {
      if (fn.module.constantUntyped[slot])
        fail("untyped constant is not an execution operand", inputPath, "invalid_operand");
      continue;
    }
    if (kind === 2 && slot < fn.localTypes.length) {
      if (fn.cellLocals.has(slot))
        fail("direct local input requires private local storage", inputPath, "invalid_operand");
      continue;
    }
    fail("input kind or index is out of range", inputPath, "invalid_operand");
  }
  validateDistinctSlots(operands.outputs, `${path}.outputs`);
  for (const output of operands.outputs) {
    validateU32(output, `${path}.outputs`);
    if (output >= LOCAL_OUTPUT) {
      if (
        !DIRECT_LOCAL_OUTPUTS.has(instruction.name) ||
        (operands.outputs.length !== 1 &&
          instruction.name !== "call_direct" &&
          instruction.name !== "map_iter_next" &&
          instruction.name !== "string_decode_rune") ||
        output - LOCAL_OUTPUT >= fn.localTypes.length
      )
        fail("invalid direct local output", `${path}.outputs`, "invalid_operand");
      if (fn.cellLocals.has(output - LOCAL_OUTPUT))
        fail(
          "direct local output requires private local storage",
          `${path}.outputs`,
          "invalid_operand",
        );
    } else if (output >= fn.slotTypes.length) {
      fail("output slot is out of range", `${path}.outputs`, "invalid_operand");
    }
    if (operands.inputs.some(([kind, slot]) => kind === 0 && slot === output))
      fail("output aliases an input slot", `${path}.outputs`, "invalid_operand");
  }
  for (const [name, slots] of [
    ["release", operands.release],
    ["release_before", operands.releaseBefore],
  ] as const) {
    validateDistinctSlots(slots, `${path}.${name}`);
    for (const slot of slots) {
      validateU32(slot, `${path}.${name}`);
      if (slot >= fn.slotTypes.length)
        fail("release slot is out of range", `${path}.${name}`, "invalid_operand");
    }
  }
}

function instructionArity(
  instruction: Pick<PreparedInstruction, "opcode" | "name" | "descriptor">,
  path: string,
): [number, number] {
  if (instruction.opcode === Opcode.reflect) {
    const [params, results] = PRIMITIVE_OPERANDS.get(instruction.name)!;
    return [params.length, results.length];
  }
  const fixed = OPCODE_ARITIES[instruction.opcode] as readonly [number, number] | null;
  if (fixed) return [fixed[0], fixed[1]];
  const descriptor = instruction.descriptor!;
  const count = (name: string, optional = false): number =>
    descriptorInteger(descriptor, name, path, optional);
  let inputs: number;
  let outputs: number;
  switch (instruction.name) {
    case "make_slice":
      inputs = descriptorBoolean(descriptor, "has_capacity", path) ? 2 : 1;
      outputs = 1;
      break;
    case "make_map":
      inputs = checkedCount(count("entry_count"), 2, path);
      if (descriptorBoolean(descriptor, "has_capacity", path)) inputs++;
      outputs = 1;
      break;
    case "append":
      inputs = checkedCount(count("count"), 1, path) + 1;
      outputs = 1;
      break;
    case "make_struct":
      inputs = descriptorList(descriptor, "fields", path).length;
      outputs = 1;
      break;
    case "make_sequence":
      inputs = count("element_count");
      outputs = 1;
      break;
    case "call_interface":
      inputs = count("arg_count") + 1;
      outputs = count("result_count", true);
      break;
    case "call_value":
      inputs = count("arg_count") + 1;
      outputs = count("result_count", true);
      break;
    case "call_direct":
      inputs = count("arg_count");
      outputs = count("result_count", true);
      break;
    case "tail_call_direct":
      inputs = count("arg_count");
      outputs = 0;
      break;
    case "spawn":
      inputs = count("arg_count") + 1;
      outputs = 0;
      break;
    case "return":
      inputs = count("result_count");
      outputs = 0;
      break;
    case "call_import": {
      if (descriptor.route !== undefined) {
        const hash = (v: unknown) => typeof v === "string" && /^[0-9a-f]{64}$/.test(v);
        if (
          !descriptorString(descriptor, "route", path) ||
          !descriptorString(descriptor, "name", path) ||
          !hash(descriptor.contract_hash) ||
          (descriptor.receiver_hash !== undefined && !hash(descriptor.receiver_hash)) ||
          !["data", "owned"].includes(String(descriptor.ownership)) ||
          descriptor.signature !== BOUND_IMPORT_SIGNATURE
        )
          fail("invalid host import declaration", path, "invalid_call");
        return [5, 3];
      }
      if (
        descriptor.contract_hash !== undefined ||
        descriptor.receiver_hash !== undefined ||
        descriptor.ownership !== undefined
      )
        fail("invalid host import attributes", path, "invalid_call");
      const host = HOST_IMPORTS.get(descriptorString(descriptor, "name", path));
      if (!host || host.signature !== descriptorString(descriptor, "signature", path))
        fail("unresolved host import", path, "invalid_call");
      return [host.args, host.results];
    }
    case "min_max":
      inputs = count("arg_count");
      outputs = 1;
      break;
    default:
      fail("opcode has no operand arity", path, "invalid_operand");
  }
  if (inputs < 0 || outputs < 0 || !Number.isSafeInteger(inputs) || !Number.isSafeInteger(outputs))
    fail("operand arity is invalid", path, "invalid_operand");
  return [inputs, outputs];
}

function validateDescriptor(
  fn: PreparedFunction,
  instruction: PreparedInstruction,
  modules: Map<string, PreparedModule>,
  path: string,
): void {
  const descriptor = instruction.descriptor ?? {};
  const local = (name: string, optional = false): number | undefined => {
    const id = descriptorString(descriptor, name, path, optional);
    if (optional && !id) return undefined;
    const index = fn.localIndexes.get(id);
    if (index === undefined) fail("unknown local", `${path}.${name}`, "link_error");
    return index;
  };
  const target = (value: unknown, targetPath: string): number => {
    if (
      !Number.isSafeInteger(value) ||
      (value as number) < 0 ||
      (value as number) > fn.instructions.length
    )
      fail("jump target is outside function", targetPath, "invalid_jump");
    return value as number;
  };
  const targetModule = (name = "module_path", allowCurrent = true): PreparedModule => {
    const modulePath = descriptorString(descriptor, name, path, allowCurrent);
    const resolvedPath = modulePath || fn.module.path;
    if (resolvedPath !== fn.module.path && !fn.module.requirements.has(resolvedPath))
      fail("module is not a declared dependency", `${path}.${name}`, "link_error");
    const target = modules.get(resolvedPath);
    if (!target) fail("module does not exist", `${path}.${name}`, "link_error");
    return target;
  };
  const operandType = (operand: readonly [number, number]): RuntimeType => {
    const [kind, index] = operand;
    if (kind === 0) return fn.slotTypes[index]!;
    if (kind === 1) return fn.module.constants[index]!.type;
    if (kind === 2) return fn.localTypes[index]!;
    fail("unknown operand kind", path, "invalid_operand");
  };
  const outputType = (output: number): RuntimeType =>
    output >= LOCAL_OUTPUT ? fn.localTypes[output - LOCAL_OUTPUT]! : fn.slotTypes[output]!;
  const validateAddress = (
    value: unknown,
    addressPath: string,
    allowExport: boolean,
  ): RuntimeType => {
    const address = descriptorRecord(value, addressPath);
    assertAllowedFields(address, WIRE_FIELDS.AddressPayload, addressPath);
    const kind = descriptorString(address, "kind", addressPath);
    let current: RuntimeType;
    if (kind === "local") {
      const index = localFrom(address, "local", fn.localIndexes, addressPath)!;
      address.$index = index;
      current = fn.localTypes[index]!;
    } else if (kind === "upvalue") {
      const index = localFrom(address, "upvalue", fn.upvalueIndexes, addressPath)!;
      address.$index = index;
      current = fn.upvalueTypes[index]!;
    } else if (kind === "global") {
      const index = localFrom(address, "global", fn.module.globalIndexes, addressPath)!;
      address.$index = index;
      current = fn.module.globals[index]!.read().type;
    } else if (kind === "export" && allowExport) {
      const modulePath = descriptorString(address, "module_path", addressPath);
      if (!fn.module.requirements.has(modulePath))
        fail("export address module is not a dependency", addressPath, "link_error");
      const target = modules.get(modulePath);
      const exported = target?.exports.get(descriptorString(address, "export", addressPath));
      if (exported?.kind !== "global")
        fail("export address does not resolve to a global", addressPath, "link_error");
      const index = target!.globalIndexes.get(exported.id);
      if (index === undefined) fail("export global does not exist", addressPath, "link_error");
      address.$module = target;
      address.$index = index;
      current = target!.globals[index]!.read().type;
    } else fail("invalid address kind", `${addressPath}.kind`, "invalid_operand");
    for (const [index, raw] of descriptorList(address, "path", addressPath).entries()) {
      const segmentPath = `${addressPath}.path[${index}]`;
      const segment = descriptorRecord(raw, segmentPath);
      assertAllowedFields(segment, WIRE_FIELDS.AddressPathSegment, segmentPath);
      const segmentKind = descriptorString(segment, "kind", segmentPath);
      if (segmentKind === "field") {
        const name = descriptorString(segment, "field", segmentPath);
        if (underlyingKind(current) === Kind.Pointer) {
          const pointee = elementType(current);
          if (!pointee) fail("address field pointer has no target", segmentPath, "invalid_operand");
          current = pointee;
        }
        const findField = (type: RuntimeType, active: Set<string>): RuntimeType | undefined => {
          const key = `${type.module}\0${type.registry.key(type)}`;
          if (active.has(key)) return undefined;
          active.add(key);
          const fields = runtimeFields(type);
          const direct = fields.find((candidate) => candidate.name === name);
          if (direct) return direct.type;
          for (const candidate of fields) {
            if (!candidate.embedded) continue;
            let embedded = candidate.type;
            if (underlyingKind(embedded) === Kind.Pointer)
              embedded = elementType(embedded) ?? embedded;
            const found = findField(embedded, active);
            if (found) return found;
          }
          return undefined;
        };
        const field = findField(current, new Set());
        if (!field) fail("address field does not exist", segmentPath, "invalid_operand");
        current = field;
      } else if (segmentKind === "index") {
        const localIndex = localFrom(segment, "local", fn.localIndexes, segmentPath)!;
        segment.$index = localIndex;
        if (!isIntegerScalar(fn.localTypes[localIndex]!))
          fail("address index local must be an integer", segmentPath, "invalid_operand");
        if (underlyingKind(current) === Kind.Pointer) {
          const pointee = elementType(current);
          if (!pointee || underlyingKind(pointee) !== Kind.Array)
            fail("address index pointer does not target an array", segmentPath, "invalid_operand");
          current = pointee;
        }
        const element = elementType(current);
        const currentKind = underlyingKind(current);
        if (!element || (currentKind !== Kind.Array && currentKind !== Kind.Slice))
          fail("address index targets a non-sequence", segmentPath, "invalid_operand");
        current = element;
      } else if (segmentKind === "indirect") {
        const element = elementType(current);
        if (!element || underlyingKind(current) !== Kind.Pointer)
          fail("address indirect segment targets a non-pointer", segmentPath, "invalid_operand");
        current = element;
      } else fail("invalid address path segment", `${segmentPath}.kind`, "invalid_operand");
    }
    current = resolveAlias(current);
    address.$targetType = current;
    return current;
  };

  switch (instruction.name) {
    case "load_local":
    case "store_local":
    case "map_iter_init":
    case "map_iter_next":
    case "map_iter_close":
      descriptor.$local = local("local");
      if (descriptor.rebind === true && instruction.name !== "store_local")
        fail("rebind is only valid for store_local", `${path}.rebind`, "invalid_operand");
      break;
    case "load_upvalue":
    case "store_upvalue":
      descriptor.$upvalue = localFrom(descriptor, "upvalue", fn.upvalueIndexes, path);
      break;
    case "load_global":
    case "store_global":
      descriptor.$global = localFrom(descriptor, "global", fn.module.globalIndexes, path);
      break;
    case "jump":
    case "jump_if":
      descriptor.$target = target(descriptor.target, `${path}.target`);
      break;
    case "min_max": {
      const type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      if (!type) fail("min/max type is unavailable", `${path}.type`, "invalid_operand");
      const underlying = fn.module.registry.underlying(type).ref;
      const ordered =
        underlying.kind === Kind.Primitive &&
        (underlying.primitive === PrimitiveKind.PrimitiveString ||
          (underlying.primitive >= PrimitiveKind.PrimitiveInt &&
            underlying.primitive <= PrimitiveKind.PrimitiveFloat64));
      if (!ordered) fail("min/max type is not ordered", `${path}.type`, "invalid_operand");
      const operator = descriptorString(descriptor, "operator", path);
      if (operator !== "min" && operator !== "max")
        fail("invalid min/max operator", `${path}.operator`, "invalid_operand");
      const argCount = descriptorInteger(descriptor, "arg_count", path);
      if (argCount < 1 || argCount !== instruction.operands.inputs.length)
        fail("min/max argument count is invalid", `${path}.arg_count`, "invalid_operand");
      for (const operand of instruction.operands.inputs)
        if (!fn.module.registry.identical(operandType(operand), type))
          fail("min/max operand type differs from descriptor", path, "invalid_operand");
      if (!fn.module.registry.identical(outputType(instruction.operands.outputs[0]!), type))
        fail("min/max output type differs from descriptor", path, "invalid_operand");
      descriptor.$type = type;
      break;
    }
    case "switch_value": {
      const type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`)!;
      if (!isIntegerScalar(type) && primitiveKind(type) !== PrimitiveKind.PrimitiveString)
        fail("switch requires an integer or string", path, "invalid_operand");
      const fallback = target(descriptor.default, `${path}.default`);
      const cases = new Map<bigint | string, number>();
      for (const [index, raw] of descriptorList(descriptor, "cases", path).entries()) {
        const casePath = `${path}.cases[${index}]`;
        const candidate = descriptorRecord(raw, casePath);
        assertAllowedFields(candidate, WIRE_FIELDS.ValueCase, casePath);
        const constantIndex = fn.module.constantIndexes.get(
          descriptorString(candidate, "constant", casePath),
        );
        if (constantIndex === undefined || fn.module.constantUntyped[constantIndex])
          fail("unknown or untyped switch constant", casePath, "invalid_operand");
        const constant = fn.module.constants[constantIndex]!;
        if (!type.registry.identical(type, constant.type))
          fail("switch constant type differs from subject", casePath, "invalid_operand");
        const key =
          constant.kind === "string"
            ? byteKey(constant.value as Uint8Array)
            : (constant.value as bigint);
        if (cases.has(key)) fail("duplicate switch case", casePath, "invalid_operand");
        cases.set(key, target(candidate.target, `${casePath}.target`));
      }
      instruction.valueSwitch = prepareValueSwitch(fallback, cases);
      descriptor.$type = type;
      break;
    }
    case "type_dispatch":
      descriptor.$subject = local("subject");
      descriptor.$default_local = local("default_local", true);
      descriptor.$target = target(descriptor.default, `${path}.default`);
      for (const [index, value] of descriptorList(descriptor, "cases", path).entries()) {
        const casePath = `${path}.cases[${index}]`;
        const candidate = descriptorRecord(value, casePath);
        assertAllowedFields(candidate, WIRE_FIELDS.TypeCase, casePath);
        candidate.$binding = localFrom(candidate, "binding", fn.localIndexes, casePath, true);
        candidate.$target = target(candidate.target, `${casePath}.target`);
        if (candidate.type !== undefined)
          candidate.$type = validateTypeDescriptor(
            fn.module,
            candidate.type,
            `${casePath}.type`,
            candidate.original === true,
          );
      }
      break;
    case "select":
      descriptor.$index = local("index");
      for (const [index, value] of descriptorList(descriptor, "cases", path).entries()) {
        const casePath = `${path}.cases[${index}]`;
        const selected = descriptorRecord(value, casePath);
        assertAllowedFields(selected, WIRE_FIELDS.SelectCase, casePath);
        selected.$channel = localFrom(selected, "channel", fn.localIndexes, casePath);
        const send = localFrom(selected, "send", fn.localIndexes, casePath, true);
        selected.$send = send;
        if (send === undefined) {
          selected.$value = localFrom(selected, "value", fn.localIndexes, casePath);
          selected.$ok = localFrom(selected, "ok", fn.localIndexes, casePath);
        } else if (selected.value !== undefined || selected.ok !== undefined) {
          fail("send select case cannot contain receive locals", casePath, "invalid_operand");
        }
      }
      break;
    case "return":
      if (descriptorInteger(descriptor, "result_count", path) !== fn.signature.results.length)
        fail("return result count does not match function signature", path, "invalid_return");
      break;
    case "call_direct":
    case "tail_call_direct": {
      const target = targetModule();
      const callee = target.functions.get(descriptorString(descriptor, "function", path));
      if (!callee) fail("call target does not exist", path, "link_error");
      instruction.callTarget = callee;
      const results = descriptorInteger(descriptor, "result_count", path, true);
      if (
        descriptorInteger(descriptor, "arg_count", path) !== callee.signature.params.length ||
        results !== callee.signature.results.length ||
        (instruction.name === "tail_call_direct" && results !== fn.signature.results.length)
      )
        fail("call contract does not match target signature", path, "invalid_call");
      if (instruction.name === "call_direct") {
        for (const [index, output] of instruction.operands.outputs.entries()) {
          if (output < LOCAL_OUTPUT) continue;
          const localIndex = output - LOCAL_OUTPUT;
          const resultType = target.registry.runtime(callee.signature.results[index]!);
          if (!target.registry.identical(fn.localTypes[localIndex]!, resultType))
            fail("direct local call output type does not match result", path, "invalid_call");
        }
      }
      break;
    }
    case "call_value":
      nonNegativeCounts(descriptor, path);
      break;
    case "spawn": {
      nonNegativeCounts(descriptor, path);
      if (descriptorInteger(descriptor, "result_count", path, true) !== 0)
        fail("spawn cannot produce results", path, "invalid_call");
      if (descriptor.function !== undefined) {
        const target = targetModule();
        const callee = target.functions.get(descriptorString(descriptor, "function", path));
        if (!callee) fail("spawn target does not exist", path, "link_error");
        instruction.callTarget = callee;
        if (descriptorInteger(descriptor, "arg_count", path) !== callee.signature.params.length)
          fail("spawn contract does not match target signature", path, "invalid_call");
      }
      break;
    }
    case "call_interface":
      nonNegativeCounts(descriptor, path);
      descriptorString(descriptor, "method", path);
      descriptor.$type = validateTypeDescriptor(
        fn.module,
        descriptor.interface_type,
        `${path}.interface_type`,
      );
      break;
    case "make_closure": {
      const target = targetModule();
      const callee = target.functions.get(descriptorString(descriptor, "function", path));
      if (!callee) fail("closure target does not exist", path, "link_error");
      instruction.callTarget = callee;
      const captures = descriptorList(descriptor, "captures", path);
      if (captures.length !== callee.upvalueTypes.length)
        fail("closure capture count does not match target", path, "invalid_call");
      captures.forEach((capture, index) => {
        const type = validateAddress(capture, `${path}.captures[${index}]`, false);
        if (!callee.upvalueTypes[index]!.registry.identical(type, callee.upvalueTypes[index]!))
          fail("closure capture type does not match target", path, "invalid_call");
      });
      break;
    }
    case "make_sequence":
      descriptor.$type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      nonNegative(descriptorInteger(descriptor, "element_count", path), path);
      break;
    case "make_map":
      descriptor.$type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      nonNegative(descriptorInteger(descriptor, "entry_count", path), path);
      break;
    case "make_struct": {
      descriptor.$type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      const fields = descriptorList(descriptor, "fields", path).map((field, index) => {
        if (typeof field !== "string" || !field.trim())
          fail("invalid struct field", `${path}.fields[${index}]`);
        return field;
      });
      if (new Set(fields).size !== fields.length) fail("duplicate struct field", `${path}.fields`);
      break;
    }
    case "make_slice":
    case "make_waitable":
    case "zero":
    case "type_assert":
    case "type_assert_ok":
    case "convert":
      descriptor.$type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      break;
    case "append": {
      const count = descriptorInteger(descriptor, "count", path);
      nonNegative(count, path);
      if (descriptorBoolean(descriptor, "expand", path) && count !== 1)
        fail("expanded append requires one value", path, "invalid_operand");
      break;
    }
    case "address_of":
      validateAddress(descriptor, path, true);
      break;
    case "init_module":
      targetModule("module_path", false);
      break;
    case "load_export": {
      const target = targetModule("module_path", false);
      const exported = target.exports.get(descriptorString(descriptor, "export", path));
      if (!exported) fail("export does not exist", path, "link_error");
      descriptor.$module = target;
      descriptor.$export = exported;
      break;
    }
    case "get_path": {
      descriptor.$type = validateTypeDescriptor(fn.module, descriptor.type, `${path}.type`);
      const fields = descriptorList(descriptor, "fields", path);
      if (!fields.length || fields.length > 16)
        fail("field path requires 1 to 16 fields", path, "invalid_operand");
      fields.forEach((field, index) => {
        if (!Number.isSafeInteger(field) || (field as number) < 0)
          fail("field index is invalid", `${path}.fields[${index}]`, "invalid_operand");
      });
      break;
    }
  }
}

function validateInstructionTypes(
  fn: PreparedFunction,
  instruction: PreparedInstruction,
  path: string,
): void {
  const descriptor = instruction.descriptor ?? {};
  const input = (index: number): RuntimeType => {
    const operand = instruction.operands.inputs[index];
    if (!operand) fail("instruction input is missing", path, "invalid_operand");
    if (operand[0] === 0) return fn.slotTypes[operand[1]]!;
    if (operand[0] === 1) return fn.module.constants[operand[1]]!.type;
    return fn.localTypes[operand[1]]!;
  };
  const output = (index: number): RuntimeType => {
    const target = instruction.operands.outputs[index];
    if (target === undefined) fail("instruction output is missing", path, "invalid_operand");
    return target >= LOCAL_OUTPUT ? fn.localTypes[target - LOCAL_OUTPUT]! : fn.slotTypes[target]!;
  };
  const abi =
    instruction.name === "call_import" && descriptor.route
      ? ([
          ["Uint64", "Uint64", "Uint64", "Int64", "Slice<Uint8>"],
          ["Slice<Uint8>", "String", "Int"],
        ] as const)
      : PRIMITIVE_OPERANDS.get(
          instruction.name === "call_import" ? String(descriptor.name) : instruction.name,
        );
  if (abi) {
    const matches = (type: RuntimeType, name: string, source: boolean): boolean => {
      if (source && name === "Any" && !instruction.reflection?.boxed) return true;
      const ref = type.ref;
      if (ref.kind === Kind.Named) {
        const key = ref.named.module_path + "." + ref.named.decl_id;
        return key === name || (source && name === "reflect.Type" && key === "reflect.runtimeType");
      }
      if (name.startsWith("Slice<")) {
        const elem = ref.kind === Kind.Slice ? type.registry.node(type)?.elem : undefined;
        return !!elem && matches(type.registry.runtime(elem), name.slice(6, -1), false);
      }
      if (name === "Array<8, Uint32>") {
        const node = ref.kind === Kind.Array ? type.registry.node(type) : undefined;
        return (
          node?.length === 8 &&
          node.elem?.kind === Kind.Primitive &&
          node.elem.primitive === PrimitiveKind.PrimitiveUint32
        );
      }
      if (name.startsWith("function(")) {
        const sig = ref.kind === Kind.Function ? type.registry.node(type)?.signature : undefined;
        return (
          !!sig &&
          !sig.variadic &&
          sig.params.length === 1 &&
          sig.results.length === 1 &&
          matches(type.registry.runtime(sig.params[0]!.type), "Slice<reflect.Value>", false) &&
          matches(type.registry.runtime(sig.results[0]!), "Slice<reflect.Value>", false)
        );
      }
      return (
        (ref.kind === Kind.Any && name === "Any") ||
        (ref.kind === Kind.Primitive &&
          ref.primitive === (PrimitiveKind as Record<string, number>)["Primitive" + name])
      );
    };
    if (
      !abi[0].every((t, i) => matches(input(i), t, true)) ||
      !abi[1].every((t, i) => matches(output(i), t, false))
    )
      fail("invalid " + instruction.name + " register types", path, "invalid_operand");
  }
  const identical = (left: RuntimeType, right: RuntimeType): boolean =>
    left.registry.identical(left, right);
  const assignable = (source: RuntimeType, target: RuntimeType, index: number): boolean => {
    if (identical(source, target)) return true;
    if (underlyingKind(source) === Kind.Void) return isNilAssignable(target);
    if (underlyingKind(target) === Kind.Any) return true;
    if (isInterfaceType(target)) return implementsInterface(source, target);
    const sourceUnderlying = source.registry.underlying(source);
    const targetUnderlying = target.registry.underlying(target);
    if (sourceUnderlying.registry.identical(sourceUnderlying, targetUnderlying)) return true;
    if (
      sourceUnderlying.ref.kind === Kind.Waitable &&
      targetUnderlying.ref.kind === Kind.Waitable
    ) {
      const sourceElement = elementType(sourceUnderlying);
      const targetElement = elementType(targetUnderlying);
      const sourceDirection = channelDirection(sourceUnderlying);
      const targetDirection = channelDirection(targetUnderlying);
      if (
        sourceElement &&
        targetElement &&
        identical(sourceElement, targetElement) &&
        (sourceDirection === targetDirection || sourceDirection === 1)
      )
        return true;
    }
    if (primitiveKind(source) !== undefined && primitiveKind(source) === primitiveKind(target))
      return true;
    const operand = instruction.operands.inputs[index];
    if (operand?.[0] !== 1 || !fn.module.constantUntyped[operand[1]]) return false;
    const sourcePrimitive = primitiveKind(source);
    const targetPrimitive = primitiveKind(target);
    if (sourcePrimitive === undefined || targetPrimitive === undefined) return false;
    if (sourcePrimitive === PrimitiveKind.PrimitiveBool)
      return targetPrimitive === PrimitiveKind.PrimitiveBool;
    if (sourcePrimitive === PrimitiveKind.PrimitiveString)
      return targetPrimitive === PrimitiveKind.PrimitiveString;
    return (
      sourcePrimitive >= PrimitiveKind.PrimitiveInt &&
      sourcePrimitive <= PrimitiveKind.PrimitiveComplex128 &&
      targetPrimitive >= PrimitiveKind.PrimitiveInt &&
      targetPrimitive <= PrimitiveKind.PrimitiveComplex128
    );
  };
  const expectInputs = (types: readonly RuntimeType[]): void => {
    if (types.length !== instruction.operands.inputs.length)
      fail("instruction input signature mismatch", path, "invalid_operand");
    types.forEach((type, index) => {
      if (!assignable(input(index), type, index))
        fail(`instruction input ${index} type mismatch`, path, "invalid_operand");
    });
  };
  const expectOutputs = (types: readonly RuntimeType[]): void => {
    if (types.length !== instruction.operands.outputs.length)
      fail("instruction output signature mismatch", path, "invalid_operand");
    types.forEach((type, index) => {
      const actual = output(index);
      const actualUnderlying = actual.registry.underlying(actual);
      const expectedUnderlying = type.registry.underlying(type);
      const actualPrimitive = primitiveKind(actual);
      const expectedPrimitive = primitiveKind(type);
      if (
        !identical(actual, type) &&
        !actualUnderlying.registry.identical(actualUnderlying, expectedUnderlying) &&
        (actualPrimitive === undefined || actualPrimitive !== expectedPrimitive)
      )
        fail(`instruction output ${index} type mismatch`, path, "invalid_operand");
    });
  };
  const boolType = primitive(fn.module.registry, PrimitiveKind.PrimitiveBool);
  const intType = primitive(fn.module.registry, PrimitiveKind.PrimitiveInt);
  const declaredType = descriptor.$type as RuntimeType | undefined;
  const integerInput = (index: number): void => {
    if (!isIntegerScalar(input(index)))
      fail(`instruction input ${index} must be an integer`, path, "invalid_operand");
  };
  const mapParts = (type: RuntimeType): [RuntimeType, RuntimeType] | undefined => {
    const underlying = type.registry.underlying(type);
    if (underlying.ref.kind !== Kind.Map) return undefined;
    const node = underlying.registry.node(underlying);
    const key =
      underlying.dynamic?.key ?? (node?.key ? underlying.registry.runtime(node.key) : undefined);
    const value =
      underlying.dynamic?.elem ?? (node?.elem ? underlying.registry.runtime(node.elem) : undefined);
    return key && value ? [key, value] : undefined;
  };
  const field = (type: RuntimeType, name: string): RuntimeType | undefined => {
    let current = type.registry.underlying(type);
    if (current.ref.kind === Kind.Pointer) {
      const element = elementType(current);
      if (!element) return undefined;
      current = element.registry.underlying(element);
    }
    return runtimeFields(current).find((candidate) => candidate.name === name)?.type;
  };
  const sequenceElement = (type: RuntimeType): RuntimeType | undefined => {
    let current = type.registry.underlying(type);
    if (current.ref.kind === Kind.Pointer) {
      const pointee = elementType(current);
      if (!pointee || underlyingKind(pointee) !== Kind.Array) return undefined;
      current = pointee.registry.underlying(pointee);
    }
    return elementType(current);
  };
  const channelDirection = (type: RuntimeType): number => {
    const underlying = type.registry.underlying(type);
    return underlying.dynamic?.direction ?? underlying.registry.node(underlying)?.direction ?? 0;
  };

  switch (instruction.name) {
    case "extension": {
      const plan = instruction.extension!;
      for (const [i, spec] of plan.inputs.entries()) {
        const [kind, index] = instruction.operands.inputs[i]!;
        if (
          !identical(input(i), spec.type) ||
          (spec.immediate && (kind !== 1 || fn.module.constantUntyped[index]))
        )
          fail("invalid instruction input", path);
      }
      for (const [i, t] of plan.outputs.entries())
        if (instruction.operands.outputs[i]! >= LOCAL_OUTPUT || !identical(output(i), t))
          fail("invalid instruction result", path);
      return;
    }
    case "has_ops":
      expectOutputs([boolType]);
      return;
    case "zero":
      expectOutputs([declaredType!]);
      return;
    case "load_local":
      expectOutputs([fn.localTypes[descriptor.$local as number]!]);
      return;
    case "store_local":
      expectInputs([fn.localTypes[descriptor.$local as number]!]);
      return;
    case "load_upvalue":
      expectOutputs([fn.upvalueTypes[descriptor.$upvalue as number]!]);
      return;
    case "store_upvalue":
      expectInputs([fn.upvalueTypes[descriptor.$upvalue as number]!]);
      return;
    case "load_global":
      expectOutputs([fn.module.globals[descriptor.$global as number]!.read().type]);
      return;
    case "store_global":
      expectInputs([fn.module.globals[descriptor.$global as number]!.read().type]);
      return;
    case "jump_if":
      expectInputs([boolType]);
      return;
    case "recover":
      if (!isInterfaceType(output(0)))
        fail("recover result must be an interface", path, "invalid_operand");
      return;
    case "defer_group":
    case "defer_push":
    case "defer_push_to": {
      if (instruction.name !== "defer_push") {
        const key = input(0);
        const element = elementType(key);
        if (
          underlyingKind(key) !== Kind.Pointer ||
          !element ||
          primitiveKind(element) !== PrimitiveKind.PrimitiveInt
        )
          fail("defer group requires a pointer to int", path, "invalid_operand");
      }
      if (instruction.name !== "defer_group") {
        const signature = functionTypeSignature(input(instruction.name === "defer_push" ? 0 : 1));
        if (!signature || signature.params.length || signature.results.length)
          fail("defer requires a parameterless function with no results", path, "invalid_operand");
      }
      return;
    }
    case "return":
      expectInputs(fn.signature.results.map((type) => fn.module.registry.runtime(type)));
      return;
    case "unary": {
      const source = input(0);
      const primitiveValue = primitiveKind(source);
      const operator = descriptorString(descriptor, "operator", path);
      let result = source;
      const numeric =
        primitiveValue !== undefined &&
        primitiveValue >= PrimitiveKind.PrimitiveInt &&
        primitiveValue <= PrimitiveKind.PrimitiveComplex128;
      const integer =
        primitiveValue !== undefined &&
        primitiveValue >= PrimitiveKind.PrimitiveInt &&
        primitiveValue <= PrimitiveKind.PrimitiveUintptr;
      const valid =
        ((operator === "+" || operator === "-") && numeric) ||
        (operator === "^" && integer) ||
        (operator === "!" && primitiveValue === PrimitiveKind.PrimitiveBool) ||
        ((operator === "real" || operator === "imag") &&
          (primitiveValue === PrimitiveKind.PrimitiveComplex64 ||
            primitiveValue === PrimitiveKind.PrimitiveComplex128));
      if (!valid) fail("operand type does not support operator", path, "invalid_operand");
      if (operator === "!") result = boolType;
      else if (operator === "real" || operator === "imag")
        result = primitive(
          fn.module.registry,
          primitiveValue === PrimitiveKind.PrimitiveComplex64
            ? PrimitiveKind.PrimitiveFloat32
            : PrimitiveKind.PrimitiveFloat64,
        );
      expectOutputs([result]);
      return;
    }
    case "binary": {
      const left = input(0);
      const right = input(1);
      const leftPrimitive = primitiveKind(left);
      const rightPrimitive = primitiveKind(right);
      const operator = descriptorString(descriptor, "operator", path);
      const matching = identical(left, right);
      const numeric =
        leftPrimitive !== undefined &&
        leftPrimitive >= PrimitiveKind.PrimitiveInt &&
        leftPrimitive <= PrimitiveKind.PrimitiveComplex128;
      const integer =
        leftPrimitive !== undefined &&
        leftPrimitive >= PrimitiveKind.PrimitiveInt &&
        leftPrimitive <= PrimitiveKind.PrimitiveUintptr;
      let result = left;
      let valid = false;
      if (operator === "==" || operator === "!=") {
        valid =
          (matching && isNilAssignable(left)) ||
          (underlyingKind(left) === Kind.Void && isNilAssignable(right)) ||
          (underlyingKind(right) === Kind.Void && isNilAssignable(left)) ||
          (typeComparable(left) &&
            typeComparable(right) &&
            (assignable(left, right, 0) || assignable(right, left, 1)));
        result = boolType;
      } else if (["<", "<=", ">", ">="].includes(operator)) {
        valid =
          matching &&
          (leftPrimitive === PrimitiveKind.PrimitiveString ||
            (leftPrimitive !== undefined &&
              leftPrimitive >= PrimitiveKind.PrimitiveInt &&
              leftPrimitive <= PrimitiveKind.PrimitiveFloat64));
        result = boolType;
      } else if (operator === "<<" || operator === ">>") {
        valid = integer && isIntegerScalar(right);
      } else if (operator === "&&" || operator === "||") {
        valid = matching && leftPrimitive === PrimitiveKind.PrimitiveBool;
      } else if (operator === "complex") {
        valid =
          matching &&
          (leftPrimitive === PrimitiveKind.PrimitiveFloat32 ||
            leftPrimitive === PrimitiveKind.PrimitiveFloat64);
        result = primitive(
          fn.module.registry,
          leftPrimitive === PrimitiveKind.PrimitiveFloat32
            ? PrimitiveKind.PrimitiveComplex64
            : PrimitiveKind.PrimitiveComplex128,
        );
      } else if (operator === "+") {
        valid = matching && (numeric || leftPrimitive === PrimitiveKind.PrimitiveString);
      } else if (["-", "*", "/"].includes(operator)) valid = matching && numeric;
      else if (["%", "&", "|", "^", "&^"].includes(operator)) valid = matching && integer;
      if (
        !valid ||
        (operator !== "<<" && operator !== ">>" && matching && leftPrimitive !== rightPrimitive)
      )
        fail("operand types do not support operator", path, "invalid_operand");
      expectOutputs([result]);
      return;
    }
    case "call_direct":
    case "tail_call_direct": {
      const callee = instruction.callTarget!;
      const params = callee.signature.params.map((item) =>
        callee.module.registry.runtime(item.type),
      );
      expectInputs(params);
      if (instruction.name === "call_direct")
        expectOutputs(callee.signature.results.map((item) => callee.module.registry.runtime(item)));
      return;
    }
    case "call_value":
    case "spawn": {
      if (instruction.name === "spawn" && instruction.callTarget) {
        const params = instruction.callTarget.signature.params.map((item) =>
          instruction.callTarget!.module.registry.runtime(item.type),
        );
        expectInputs(params);
        return;
      }
      const signature = functionTypeSignature(input(0));
      if (!signature) fail("callee is not a function", path, "invalid_call");
      expectInputs([input(0), ...signature.params]);
      expectOutputs(instruction.name === "spawn" ? [] : signature.results);
      return;
    }
    case "call_interface": {
      const interfaceType = declaredType!;
      if (!isInterfaceType(interfaceType))
        fail("interface call descriptor is not an interface", path, "invalid_call");
      if (!assignable(input(0), interfaceType, 0))
        fail("interface call receiver type mismatch", path, "invalid_call");
      const interfaceMethods = declaredMethods(interfaceType);
      const method = interfaceMethods.find((candidate) => candidate.name === instruction.method);
      // Compiler intrinsics may deliberately dispatch a method that is only
      // present on the dynamic receiver.  Validate the complete signature
      // whenever the declared interface owns the method; otherwise the
      // runtime method table remains the authority.
      if (!method) return;
      const params = method.signature.params.map((item) =>
        interfaceType.registry.runtime(item.type),
      );
      const results = method.signature.results.map((item) => interfaceType.registry.runtime(item));
      expectInputs([input(0), ...params]);
      expectOutputs(results);
      return;
    }
    case "make_closure": {
      const signature = functionTypeSignature(output(0));
      const target = instruction.callTarget!;
      if (
        !signature ||
        signature.params.length !== target.signature.params.length ||
        signature.results.length !== target.signature.results.length ||
        signature.variadic !== target.signature.variadic
      )
        fail("closure result type does not match target", path, "invalid_call");
      return;
    }
    case "len":
    case "cap": {
      let measured = input(0).registry.underlying(input(0));
      if (measured.ref.kind === Kind.Pointer)
        measured = elementType(measured)!.registry.underlying(elementType(measured)!);
      const lengthBearing =
        measured.ref.kind === Kind.Slice ||
        measured.ref.kind === Kind.Array ||
        measured.ref.kind === Kind.Map ||
        measured.ref.kind === Kind.Waitable ||
        (instruction.name === "len" &&
          measured.ref.kind === Kind.Primitive &&
          measured.ref.primitive === PrimitiveKind.PrimitiveString);
      if (!lengthBearing)
        fail("length operation requires a supported value", path, "invalid_operand");
      expectOutputs([intType]);
      return;
    }
    case "load_indirect": {
      const target = elementType(input(0));
      if (underlyingKind(input(0)) !== Kind.Pointer || !target)
        fail("indirect operand is not a pointer", path, "invalid_operand");
      expectOutputs([target]);
      return;
    }
    case "store_indirect": {
      const target = elementType(input(0));
      if (underlyingKind(input(0)) !== Kind.Pointer || !target)
        fail("indirect operand is not a pointer", path, "invalid_operand");
      expectInputs([input(0), target]);
      return;
    }
    case "load_field": {
      const target = field(input(0), descriptorString(descriptor, "field", path));
      if (!target) fail("field is not declared by operand type", path, "invalid_operand");
      expectOutputs([target]);
      return;
    }
    case "store_field": {
      const target = field(input(0), descriptorString(descriptor, "field", path));
      if (!target) fail("field is not declared by operand type", path, "invalid_operand");
      expectInputs([input(0), target]);
      return;
    }
    case "load_index":
    case "load_index_ok":
    case "store_index": {
      let collection = input(0).registry.underlying(input(0));
      if (collection.ref.kind === Kind.Pointer) {
        const pointee = elementType(collection);
        if (!pointee) fail("index operand has no element", path, "invalid_operand");
        collection = pointee.registry.underlying(pointee);
      }
      const map = mapParts(collection);
      let element: RuntimeType | undefined;
      let indexType = input(1);
      if (map) [indexType, element] = map;
      else if (
        collection.ref.kind === Kind.Primitive &&
        collection.ref.primitive === PrimitiveKind.PrimitiveString
      )
        element = primitive(fn.module.registry, PrimitiveKind.PrimitiveUint8);
      else element = elementType(collection);
      if (!element) fail("operand is not indexable", path, "invalid_operand");
      if (!map) integerInput(1);
      else if (!assignable(input(1), indexType, 1))
        fail("map key type mismatch", path, "invalid_operand");
      if (instruction.name === "store_index") {
        if (collection.ref.kind === Kind.Primitive)
          fail("string index is not writable", path, "invalid_operand");
        expectInputs([input(0), indexType, element]);
      } else {
        expectOutputs(instruction.name === "load_index_ok" ? [element, boolType] : [element]);
        if (instruction.name === "load_index_ok" && !map)
          fail("comma-ok index requires a map", path, "invalid_operand");
      }
      return;
    }
    case "reinterpret": {
      const result = new Map<number, number>([
        [PrimitiveKind.PrimitiveFloat32, PrimitiveKind.PrimitiveUint32],
        [PrimitiveKind.PrimitiveFloat64, PrimitiveKind.PrimitiveUint64],
        [PrimitiveKind.PrimitiveUint32, PrimitiveKind.PrimitiveFloat32],
        [PrimitiveKind.PrimitiveUint64, PrimitiveKind.PrimitiveFloat64],
      ]).get(input(0).ref.primitive);
      if (input(0).ref.kind !== Kind.Primitive || result === undefined)
        fail("invalid reinterpret source", path, "invalid_operand");
      expectOutputs([primitive(fn.module.registry, result)]);
      return;
    }
    case "timer_arm":
    case "timer_disarm":
    case "mutex_lock":
    case "mutex_try_lock":
    case "mutex_unlock": {
      let signal = input(0);
      if (instruction.name.startsWith("mutex_")) {
        if (underlyingKind(signal) !== Kind.Pointer)
          fail("expected mutex address", path, "invalid_operand");
        signal = elementType(signal)!;
      }
      if (
        underlyingKind(signal) !== Kind.Waitable ||
        channelDirection(signal) !== 1 ||
        elementType(signal)?.ref.primitive !== PrimitiveKind.PrimitiveBool
      )
        fail("expected bidirectional bool signal", path, "invalid_operand");
      if (
        instruction.name === "timer_arm" &&
        [1, 2].some((i) => input(i).ref.primitive !== PrimitiveKind.PrimitiveInt64)
      )
        fail("timer durations must be Int64", path, "invalid_operand");
      if (instruction.name === "timer_disarm" || instruction.name === "mutex_try_lock")
        expectOutputs([boolType]);
      return;
    }
    case "switch_value":
      expectInputs([declaredType!]);
      return;
    case "string_decode_rune":
      if (primitiveKind(input(0)) !== PrimitiveKind.PrimitiveString)
        fail("rune operation requires a string", path, "invalid_operand");
      integerInput(1);
      expectOutputs([primitive(fn.module.registry, PrimitiveKind.PrimitiveInt32), intType]);
      return;
    case "type_assert":
      expectOutputs([declaredType!]);
      return;
    case "type_assert_ok":
      expectOutputs([declaredType!, boolType]);
      return;
    case "convert":
      expectOutputs([declaredType!]);
      return;
    case "make_sequence": {
      const count = descriptorInteger(descriptor, "element_count", path);
      const element = elementType(declaredType!);
      if (!element) fail("sequence type has no element", path, "invalid_operand");
      expectInputs(Array.from({ length: count }, () => element));
      expectOutputs([declaredType!]);
      return;
    }
    case "make_struct": {
      const names = descriptorList(descriptor, "fields", path).map(String);
      const fields = runtimeFields(declaredType!);
      expectInputs(
        names.map((name) => {
          const candidate = fields.find((field) => field.name === name)?.type;
          if (!candidate) fail("struct field does not exist", path, "invalid_operand");
          return candidate;
        }),
      );
      expectOutputs([declaredType!]);
      return;
    }
    case "make_map": {
      const parts = mapParts(declaredType!);
      if (!parts) fail("map construction requires a map type", path, "invalid_operand");
      const count = descriptorInteger(descriptor, "entry_count", path);
      const expected: RuntimeType[] = [];
      for (let index = 0; index < count; index++) expected.push(parts[0], parts[1]);
      if (instruction.operands.inputs.length === expected.length + 1) {
        integerInput(expected.length);
        expected.push(input(expected.length));
      }
      expectInputs(expected);
      expectOutputs([declaredType!]);
      return;
    }
    case "make_slice":
      instruction.operands.inputs.forEach((_, index) => integerInput(index));
      expectOutputs([declaredType!]);
      return;
    case "make_waitable":
      integerInput(0);
      expectOutputs([declaredType!]);
      return;
    case "address_of": {
      const target = descriptor.$targetType as RuntimeType;
      const pointer = output(0);
      const element = elementType(pointer);
      if (underlyingKind(pointer) !== Kind.Pointer || !element || !identical(element, target))
        fail("address output does not point to its target type", path, "invalid_operand");
      return;
    }
    case "append": {
      const slice = input(0);
      const element = elementType(slice);
      if (underlyingKind(slice) !== Kind.Slice || !element)
        fail("append requires a slice", path, "invalid_operand");
      if (!identical(output(0), slice))
        fail("append output differs from source slice", path, "invalid_operand");
      if (descriptorBoolean(descriptor, "expand", path)) {
        const expanded = input(1);
        const expandedElement = sequenceElement(expanded);
        const byteString =
          primitiveKind(expanded) === PrimitiveKind.PrimitiveString &&
          primitiveKind(element) === PrimitiveKind.PrimitiveUint8;
        if ((!expandedElement || !assignable(expandedElement, element, 1)) && !byteString)
          fail("expanded append requires the same slice type", path, "invalid_operand");
      } else {
        for (let index = 1; index < instruction.operands.inputs.length; index++)
          if (!assignable(input(index), element, index))
            fail("append element type mismatch", path, "invalid_operand");
      }
      return;
    }
    case "delete": {
      const parts = mapParts(input(0));
      if (!parts) fail("delete requires a map", path, "invalid_operand");
      expectInputs([input(0), parts[0]]);
      return;
    }
    case "clear":
      if (underlyingKind(input(0)) !== Kind.Map && underlyingKind(input(0)) !== Kind.Slice)
        fail("clear requires a map or slice", path, "invalid_operand");
      return;
    case "copy": {
      const destination = sequenceElement(input(0));
      const source = sequenceElement(input(1));
      const byteString =
        destination &&
        primitiveKind(destination) === PrimitiveKind.PrimitiveUint8 &&
        primitiveKind(input(1)) === PrimitiveKind.PrimitiveString;
      if (!destination || ((!source || !assignable(source, destination, 1)) && !byteString))
        fail("copy requires sequences with the same element type", path, "invalid_operand");
      expectOutputs([intType]);
      return;
    }
    case "map_iter_init": {
      if (!mapParts(input(0))) fail("map iterator requires a map", path, "invalid_operand");
      return;
    }
    case "map_iter_next": {
      const parts = mapParts(fn.localTypes[descriptor.$local as number]!);
      if (!parts) fail("map iterator local must be a map", path, "invalid_operand");
      expectOutputs([parts[0], parts[1], boolType]);
      return;
    }
    case "map_iter_close":
      if (!mapParts(fn.localTypes[descriptor.$local as number]!))
        fail("map iterator local must be a map", path, "invalid_operand");
      return;
    case "slice": {
      const source = input(0);
      const target = output(0);
      if (
        primitiveKind(source) === PrimitiveKind.PrimitiveString &&
        primitiveKind(target) === PrimitiveKind.PrimitiveString
      ) {
        for (let index = 1; index < instruction.operands.inputs.length; index++)
          if (underlyingKind(input(index)) !== Kind.Void) integerInput(index);
        return;
      }
      const sourceElement = sequenceElement(source);
      const targetElement = elementType(target);
      if (
        !sourceElement ||
        !targetElement ||
        !identical(sourceElement, targetElement) ||
        underlyingKind(target) !== Kind.Slice
      )
        fail("slice result has incompatible element type", path, "invalid_operand");
      for (let index = 1; index < instruction.operands.inputs.length; index++)
        if (underlyingKind(input(index)) !== Kind.Void) integerInput(index);
      return;
    }
    case "waitable_send": {
      const element = elementType(input(0));
      if (underlyingKind(input(0)) !== Kind.Waitable || !element)
        fail("channel operation requires a channel", path, "invalid_operand");
      if (channelDirection(input(0)) === 2)
        fail("channel direction does not permit send", path, "invalid_operand");
      expectInputs([input(0), element]);
      return;
    }
    case "waitable_recv":
    case "waitable_recv_ok": {
      const element = elementType(input(0));
      if (underlyingKind(input(0)) !== Kind.Waitable || !element)
        fail("channel operation requires a channel", path, "invalid_operand");
      if (channelDirection(input(0)) === 3)
        fail("channel direction does not permit receive", path, "invalid_operand");
      expectOutputs(instruction.name === "waitable_recv" ? [element] : [element, boolType]);
      return;
    }
    case "waitable_close":
      if (underlyingKind(input(0)) !== Kind.Waitable)
        fail("channel operation requires a channel", path, "invalid_operand");
      if (channelDirection(input(0)) === 2)
        fail("channel direction does not permit close", path, "invalid_operand");
      return;
    case "get_path": {
      let current = declaredType!;
      if (!identical(input(0), current))
        fail("field path input differs from descriptor", path, "invalid_operand");
      for (const rawIndex of descriptorList(descriptor, "fields", path)) {
        if (underlyingKind(current) === Kind.Pointer) current = elementType(current)!;
        const next = runtimeFields(current)[Number(rawIndex)];
        if (!next || next.name === "_")
          fail("field path index is invalid", path, "invalid_operand");
        current = next.type;
      }
      expectOutputs([current]);
      return;
    }
    case "min_max":
      return;
    default:
      return;
  }
}

function validateSlotInitialization(fn: PreparedFunction): void {
  const count = fn.instructions.length;
  if (!count) return;
  const successors: number[][] = Array.from({ length: count }, () => []);
  const leaders = new Uint8Array(count);
  leaders[0] = 1;
  for (let pc = 0; pc < count; pc++) {
    const instruction = fn.instructions[pc]!;
    const addTarget = (target: number): void => {
      // The completion PC is a valid branch target.
      if (target < count) {
        successors[pc]!.push(target);
        leaders[target] = 1;
      } else if (target > count) fail("jump target is outside function", fn.id, "invalid_jump");
    };
    let fallthrough = true;
    if (instruction.name === "jump" || instruction.name === "jump_if") {
      addTarget(instruction.target!);
      fallthrough = instruction.name === "jump_if";
    } else if (instruction.valueSwitch) {
      addTarget(instruction.valueSwitch.fallback);
      for (const target of instruction.valueSwitch.targets) addTarget(target);
      fallthrough = false;
    } else if (instruction.name === "type_dispatch") {
      addTarget(instruction.typeDispatch!.defaultTarget);
      for (const candidate of instruction.typeDispatch!.cases) addTarget(candidate.target);
      fallthrough = false;
    } else if (["panic", "return", "tail_call_direct"].includes(instruction.name)) {
      fallthrough = false;
    }
    if (fallthrough && pc + 1 < count) successors[pc]!.push(pc + 1);
    if (successors[pc]!.length !== 1 || successors[pc]![0] !== pc + 1)
      if (pc + 1 < count) leaders[pc + 1] = 1;
  }

  const words = Math.ceil(fn.slotTypes.length / 32);
  const entries = leaders.reduce((total, leader) => total + leader, 0);
  if (words * (entries + 1) > 8 * 1024 * 1024)
    fail("slot initialization analysis exceeds limit", fn.id, "load_limit");
  const states: Array<Uint32Array | undefined> = new Array(count);
  states[0] = new Uint32Array(words);
  const state = new Uint32Array(words);
  const queue = [0];
  const queued = new Uint8Array(count);
  queued[0] = 1;
  while (queue.length) {
    let pc = queue.pop()!;
    queued[pc] = 0;
    state.set(states[pc]!);
    for (;;) {
      const operands = fn.instructions[pc]!.operands;
      for (const slot of operands.releaseBefore) state[slot >>> 5]! &= ~(1 << (slot & 31));
      for (const [kind, slot] of operands.inputs)
        if (kind === 0 && (state[slot >>> 5]! & (1 << (slot & 31))) === 0)
          fail(
            `temporary slot ${slot} may be uninitialized`,
            `${fn.id}.instructions[${pc}]`,
            "invalid_operand",
          );
      for (const output of operands.outputs)
        if (output < LOCAL_OUTPUT) state[output >>> 5]! |= 1 << (output & 31);
      for (const slot of operands.release) state[slot >>> 5]! &= ~(1 << (slot & 31));
      const next = successors[pc]!;
      if (next.length !== 1 || next[0] !== pc + 1 || leaders[pc + 1]) break;
      pc++;
    }
    for (const target of successors[pc]!) {
      const previous = states[target];
      let changed = previous === undefined;
      if (!previous) states[target] = state.slice();
      else {
        for (let word = 0; word < words; word++) {
          const shared = (previous[word]! & state[word]!) >>> 0;
          if (previous[word] !== shared) {
            previous[word] = shared;
            changed = true;
          }
        }
      }
      if (changed && !queued[target]) {
        queued[target] = 1;
        queue.push(target);
      }
    }
  }
}

function validateTypeDescriptor(
  module: PreparedModule,
  value: unknown,
  path: string,
  allowInvalid = false,
): RuntimeType | undefined {
  const type = descriptorRecord(value, path);
  assertAllowedFields(type, WIRE_FIELDS.TypeRef, path);
  const kind = descriptorInteger(type, "kind", path);
  if (kind === Kind.Invalid && allowInvalid) return undefined;
  if (kind < Kind.Void || kind > Kind.Interface)
    fail("runtime type kind is invalid", `${path}.kind`, "invalid_type");
  const primitive = descriptorInteger(type, "primitive", path, true);
  const namedValue = type.named === undefined ? {} : descriptorRecord(type.named, `${path}.named`);
  assertAllowedFields(namedValue, WIRE_FIELDS.TypeKey, `${path}.named`);
  const ref: TypeRef = {
    kind,
    primitive,
    named: {
      module_path: descriptorString(namedValue, "module_path", `${path}.named`, true),
      decl_id: descriptorString(namedValue, "decl_id", `${path}.named`, true),
    },
    node: descriptorString(type, "node", path, true),
  };
  const runtime = module.registry.runtime(ref);
  if ((ref.node || kind === Kind.Named) && !module.registry.node(runtime))
    fail("type reference does not exist", path, "invalid_type");
  return runtime;
}

function localFrom(
  value: Record<string, unknown>,
  name: string,
  indexes: ReadonlyMap<string, number>,
  path: string,
  optional = false,
): number | undefined {
  const id = descriptorString(value, name, path, optional);
  if (optional && !id) return undefined;
  const index = indexes.get(id);
  if (index === undefined) fail(`unknown ${name}`, `${path}.${name}`, "link_error");
  return index;
}

function descriptorRecord(value: unknown, path: string): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) fail("expected object", path);
  return value as Record<string, unknown>;
}

function assertAllowedFields(
  value: Record<string, unknown>,
  fields: readonly string[],
  path: string,
): void {
  const allowed = new Set(fields);
  for (const key of Object.keys(value))
    if (!key.startsWith("$") && !allowed.has(key)) fail(`unknown field ${key}`, `${path}.${key}`);
}

function descriptorString(
  value: Record<string, unknown>,
  name: string,
  path: string,
  optional = false,
): string {
  const field = value[name];
  if (field === undefined && optional) return "";
  if (typeof field !== "string" || (!optional && !field.trim()))
    fail("expected non-empty string", `${path}.${name}`);
  return field;
}

function descriptorInteger(
  value: Record<string, unknown>,
  name: string,
  path: string,
  optional = false,
): number {
  const field = value[name];
  if (field === undefined && optional) return 0;
  if (typeof field !== "number" || !Number.isSafeInteger(field))
    fail("expected integer", `${path}.${name}`);
  return field;
}

function descriptorBoolean(value: Record<string, unknown>, name: string, path: string): boolean {
  const field = value[name];
  if (field === undefined) return false;
  if (typeof field !== "boolean") fail("expected boolean", `${path}.${name}`);
  return field;
}

function descriptorList(value: Record<string, unknown>, name: string, path: string): unknown[] {
  const field = value[name];
  if (field === undefined) return [];
  if (!Array.isArray(field)) fail("expected array", `${path}.${name}`);
  return field;
}

function validateDistinctSlots(slots: readonly number[], path: string): void {
  if (new Set(slots).size !== slots.length) fail("duplicate slot", path, "invalid_operand");
}

function validateU32(value: number, path: string): void {
  if (!Number.isSafeInteger(value) || value < 0 || value > MAX_U32)
    fail("value is outside uint32 range", path, "invalid_operand");
}

function checkedCount(value: number, multiplier: number, path: string): number {
  nonNegative(value, path);
  const result = value * multiplier;
  if (!Number.isSafeInteger(result)) fail("operand count overflows", path, "invalid_operand");
  return result;
}

function nonNegative(value: number, path: string): void {
  if (value < 0) fail("count is negative", path, "invalid_operand");
}

function nonNegativeCounts(descriptor: Record<string, unknown>, path: string): void {
  nonNegative(descriptorInteger(descriptor, "arg_count", path), path);
  nonNegative(descriptorInteger(descriptor, "result_count", path, true), path);
}

function plainObject(
  value: JsonValue,
  path: string,
  fields: readonly string[],
): Record<string, unknown> {
  const raw = schemaObject(value, path, fields);
  return plain(raw, path) as Record<string, unknown>;
}

function plain(value: JsonValue, path: string): unknown {
  if (value instanceof JsonNumber) {
    const exact = value.integer(path);
    if (exact < BigInt(Number.MIN_SAFE_INTEGER) || exact > BigInt(Number.MAX_SAFE_INTEGER))
      return exact;
    return Number(exact);
  }
  if (Array.isArray(value)) return value.map((item, index) => plain(item, `${path}[${index}]`));
  if (value && typeof value === "object") {
    const result: Record<string, unknown> = {};
    for (const [key, item] of Object.entries(value)) result[key] = plain(item, `${path}.${key}`);
    return result;
  }
  return value;
}

export function byteKey(bytes: Uint8Array): string {
  let key = "";
  for (const byte of bytes) key += String.fromCharCode(byte);
  return key;
}

export interface PreparedValueSwitch {
  readonly fallback: number;
  readonly targets: readonly number[];
  target(key: bigint | string): number;
}

function prepareValueSwitch(
  fallback: number,
  cases: Map<bigint | string, number>,
): PreparedValueSwitch {
  const targets = Object.freeze([...cases.values()]);
  if (cases.size <= 4) {
    const entries = [...cases];
    return Object.freeze({
      fallback,
      targets,
      target: (key: bigint | string) => {
        for (const [value, target] of entries) if (value === key) return target;
        return fallback;
      },
    });
  }
  if (typeof cases.keys().next().value === "bigint") {
    const keys = [...cases.keys()] as bigint[];
    keys.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
    const base = keys[0]!,
      width = keys[keys.length - 1]! - base;
    if (width < 4096n && width < BigInt(cases.size * 2)) {
      const dense = new Uint32Array(Number(width) + 1).fill(fallback);
      for (const [key, target] of cases) dense[Number((key as bigint) - base)] = target;
      return Object.freeze({
        fallback,
        targets,
        target: (key: bigint | string) => {
          const offset = (key as bigint) - base;
          return offset >= 0n && offset < BigInt(dense.length) ? dense[Number(offset)]! : fallback;
        },
      });
    }
  }
  return Object.freeze({
    fallback,
    targets,
    target: (key: bigint | string) => cases.get(key) ?? fallback,
  });
}
