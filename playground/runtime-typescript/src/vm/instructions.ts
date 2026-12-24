import { Kind, PrimitiveKind as P } from "./contract.generated";
import {
  instructionOwner,
  type InstructionPlan,
  type InstructionSpec,
} from "./instruction-contract";
import { fail, VMError } from "./json";
import {
  advanceAddress,
  assign,
  cloneValue,
  dereference,
  fieldValue,
  guestEqual,
  indexValue,
  isInterfaceType,
  normalize,
  runtimeFields,
  storageAddress,
  zero,
  type Address,
  type RuntimeType,
  type SliceValue,
  type Value,
} from "./value";

export type InstructionHandler = (frame: OpFrame) => void;
export interface InstructionBinding {
  spec: InstructionSpec;
  execute: InstructionHandler;
}
export class InstructionSet {
  readonly #bindings = new Map<string, InstructionBinding>();
  constructor(bindings: Iterable<InstructionBinding>) {
    for (const { spec, execute } of bindings) {
      instructionOwner(spec.key);
      if (
        !/^[a-f0-9]{64}$/.test(spec.fingerprint) ||
        typeof execute !== "function" ||
        this.#bindings.has(spec.key)
      )
        fail("invalid or duplicate instruction binding", spec.key);
      this.#bindings.set(spec.key, { spec: { ...spec }, execute });
    }
  }
  lookup(spec: InstructionSpec): InstructionHandler | undefined {
    const binding = this.#bindings.get(spec.key);
    if (binding && binding.spec.fingerprint !== spec.fingerprint)
      fail("instruction fingerprint mismatch", spec.key);
    return binding?.execute;
  }
}

type Slot = readonly [input: number, index: number, path?: readonly number[]];
export interface OpFrame {
  len(input: number): number;
  isNil(input: number): boolean;
  nilAt(slot: Slot): boolean;
  same(a: Slot, b: Slot): boolean;
  sameDynamicType(a: Slot, b: Slot): boolean;
  bits(input: number): bigint;
  read(input: number, index: number, path?: readonly number[]): bigint;
  write(input: number, index: number, bits: bigint, path?: readonly number[]): void;
  complex(slot: Slot): readonly [number, number];
  writeComplex(slot: Slot, real: number, imag: number): void;
  copyFrom(dst: Slot, src: Slot): void;
  setBits(output: number, bits: bigint): void;
  setComplex(output: number, real: number, imag: number): void;
  copyResult(output: number, input: number): void;
  setFrom(output: number, src: Slot): void;
}

interface Region {
  input: number;
  root: string;
  lo: number;
  hi: number;
  write: boolean;
}

export function executeInstruction(
  plan: InstructionPlan,
  handler: InstructionHandler,
  inputs: Value[],
  pc: number,
  reserve: (size: bigint) => { release(): void },
  publish: (values: Value[]) => void,
): void {
  const key = plan.key + " at PC " + pc;
  const regions: Region[] = [],
    snapshots = new Map<number, Value[]>();
  let scratch = plan.outputs.length * 64;
  const lengths = inputs.map((v, input) => {
    const spec = plan.inputs[input]!;
    const slice = v.kind === "slice" ? (v.value as SliceValue) : undefined;
    const shape = v.type.registry.underlying(v.type);
    const length = slice
      ? slice.length
      : v.kind === "string" || v.kind === "bytes"
        ? (v.value as Uint8Array).length
        : v.kind === "array"
          ? shape.registry.node(shape)!.length
          : v.kind === "nil" && (shape.ref.kind === Kind.Pointer || shape.ref.kind === Kind.Slice)
            ? 0
            : 1;
    if (spec.limit && length > spec.limit)
      fail("instruction length exceeds limit", key, "instruction_constraint");
    const address = slice?.storage ?? (v.kind === "pointer" ? (v.value as Address) : undefined);
    if (address && length) {
      const location = storageAddress(address);
      const handle = location?.handle ?? address.root.managedHandle;
      const root = handle ? handle.slot + ":" + handle.generation : "cell:" + address.root.id;
      const stride = location ? (slice ? location.layout.element!.size : location.layout.size) : 1;
      const lo = (location?.offset ?? 0) + (slice?.start ?? 0) * stride,
        hi = lo + length * stride;
      const write = spec.write || spec.fields.some((f) => f.write);
      for (const other of regions) {
        if (root !== other.root || lo >= other.hi || hi <= other.lo || (!write && !other.write))
          continue;
        if (!plan.snapshot || (write && other.write))
          fail("overlapping instruction inputs", key, "instruction_constraint");
        const source = write ? other.input : input;
        snapshots.set(source, []);
        scratch += write ? other.hi - other.lo : hi - lo;
      }
      regions.push({ input, root, lo, hi, write });
    }
    return length;
  });
  for (const input of snapshots.keys()) scratch += lengths[input]! * 64;
  const lease = reserve(BigInt(scratch));
  let live = false;
  try {
    function original(input: number, i: number): Value {
      const v = inputs[input]!;
      if (v.kind === "pointer") return dereference(v.value as Address);
      if (v.kind === "slice" || v.kind === "array" || v.kind === "bytes" || v.kind === "string")
        return indexValue(v, i);
      return v;
    }
    for (const [input, items] of snapshots)
      for (let i = 0; i < lengths[input]!; i++) items.push(cloneValue(original(input, i)));
    const results = new Array<Value | undefined>(plan.outputs.length).fill(undefined);
    function length(input: number): number {
      if (!live || !Number.isInteger(input) || lengths[input] === undefined)
        fail("invalid instruction borrow", key);
      return lengths[input]!;
    }
    function access(
      [input, i, path = []]: Slot,
      write = false,
    ): { value: Value; address?: Address } {
      if (!Number.isInteger(i) || i < 0 || i >= length(input))
        fail("invalid instruction index", key);
      const spec = plan.inputs[input]!;
      if (
        spec.fields.length
          ? !spec.fields.some((f) => (!write || f.write) && f.path.every((p, j) => path[j] === p))
          : write && !spec.write
      )
        fail("unauthorized instruction access", key);
      const v = inputs[input]!;
      let address: Address | undefined;
      if (write) {
        if (v.kind === "pointer") address = v.value as Address;
        else {
          const slice = v.value as SliceValue;
          address = advanceAddress(slice.storage, { kind: "index", index: slice.start + i });
        }
      }
      let value = snapshots.get(input)?.[i] ?? original(input, i);
      for (const n of path) {
        const f = runtimeFields(value.type)[n];
        if (!f) fail("invalid instruction field", key);
        if (address) address = advanceAddress(address, { kind: "field", name: f.name });
        value = fieldValue(value, f.name);
      }
      return address ? { value, address } : { value };
    }
    const scalar = new DataView(new ArrayBuffer(8));
    function scalarBits(v: Value): bigint {
      switch (v.kind) {
        case "bool":
          return v.value ? 1n : 0n;
        case "int":
        case "uint":
          return BigInt.asUintN(64, v.value as bigint);
        case "float":
          if (v.type.registry.underlying(v.type).ref.primitive === P.PrimitiveFloat32) {
            scalar.setFloat32(0, v.value as number);
            return BigInt(scalar.getUint32(0));
          }
          scalar.setFloat64(0, v.value as number);
          return scalar.getBigUint64(0);
        default:
          fail("expected scalar", key);
      }
    }
    function scalarValue(type: RuntimeType, bits: bigint): Value {
      const p = type.registry.underlying(type).ref.primitive;
      if (p === P.PrimitiveBool && (bits === 0n || bits === 1n))
        return { type, kind: "bool", value: bits !== 0n };
      if (p >= P.PrimitiveInt && p <= P.PrimitiveUintptr)
        return normalize({ type, kind: p >= P.PrimitiveUint ? "uint" : "int", value: bits });
      if (p === P.PrimitiveFloat32 || p === P.PrimitiveFloat64) {
        scalar.setBigUint64(0, bits);
        return {
          type,
          kind: "float",
          value: p === P.PrimitiveFloat32 ? scalar.getFloat32(4) : scalar.getFloat64(0),
        };
      }
      fail("invalid scalar bits", key);
    }
    function complexValue(type: RuntimeType, real: number, imag: number): Value {
      if (zero(type).kind !== "complex") fail("expected complex", key);
      return normalize({ type, kind: "complex", value: { real, imag } });
    }
    function checked(type: RuntimeType, v: Value): Value {
      if (!type.registry.identical(type, v.type)) fail("instruction copy type mismatch", key);
      return v;
    }
    function output(i: number): RuntimeType {
      if (!live || !Number.isInteger(i) || !plan.outputs[i]) fail("invalid result index", key);
      return plan.outputs[i]!;
    }
    function dynamic(slot: Slot): RuntimeType | undefined {
      const { value: v } = access(slot);
      if (!isInterfaceType(v.type)) fail("expected interface", key);
      if (v.kind === "nil") return undefined;
      if (v.kind !== "interface") fail("expected interface", key);
      return (v.value as Value).type;
    }
    const frame: OpFrame = {
      len: length,
      isNil(i) {
        length(i);
        return inputs[i]!.kind === "nil";
      },
      nilAt(slot) {
        const { value } = access(slot);
        const kind = value.type.registry.underlying(value.type).ref.kind;
        if (
          kind !== Kind.Pointer &&
          kind !== Kind.Slice &&
          kind !== Kind.Map &&
          kind !== Kind.Waitable &&
          kind !== Kind.Function &&
          !isInterfaceType(value.type)
        )
          fail("expected nullable operand", key);
        return value.kind === "nil";
      },
      same(a, b) {
        const x = access(a).value,
          y = access(b).value;
        const k = x.type.registry.underlying(x.type).ref.kind;
        if (k !== Kind.Waitable && k !== Kind.Pointer) fail("expected comparable reference", key);
        return guestEqual(x, checked(x.type, y));
      },
      sameDynamicType(a, b) {
        const x = dynamic(a),
          y = dynamic(b);
        return x && y ? x.registry.identical(x, y) : x === y;
      },
      bits(input) {
        length(input);
        return scalarBits(inputs[input]!);
      },
      read(input, index, path = []) {
        return scalarBits(access([input, index, path]).value);
      },
      write(input, index, bits, path = []) {
        const dst = access([input, index, path], true);
        assign(dst.address!, scalarValue(dst.value.type, bits));
      },
      complex(slot) {
        const { value: v } = access(slot);
        if (v.kind !== "complex") fail("expected complex", key);
        const { real, imag } = v.value as { real: number; imag: number };
        return [real, imag];
      },
      writeComplex(slot, real, imag) {
        const dst = access(slot, true);
        assign(dst.address!, complexValue(dst.value.type, real, imag));
      },
      copyFrom(dst, src) {
        const target = access(dst, true);
        assign(target.address!, checked(target.value.type, access(src).value));
      },
      setBits(i, bits) {
        results[i] = scalarValue(output(i), bits);
      },
      setComplex(i, real, imag) {
        results[i] = complexValue(output(i), real, imag);
      },
      copyResult(i, input) {
        if (plan.inputs[input]!.fields.length) fail("restricted input", key);
        results[i] = checked(output(i), inputs[input]!);
      },
      setFrom(i, src) {
        results[i] = checked(output(i), access(src).value);
      },
    };
    live = true;
    try {
      const result: unknown = handler(frame);
      live = false;
      if (result instanceof Promise) void result.catch(() => {});
      if (result !== undefined || results.includes(undefined))
        fail("incomplete or asynchronous instruction", key);
      publish(results as Value[]);
    } catch (e) {
      live = false;
      let message: string;
      try {
        message = String(e);
      } catch {
        message = "native instruction failed";
      }
      throw new VMError(message, "instruction_failure", key);
    }
  } finally {
    lease.release();
  }
}
