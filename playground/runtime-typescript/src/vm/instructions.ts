import { standardInstructions } from "./standard";
import { Kind, PrimitiveKind as P } from "./contract.generated";
import {
  instructionOwner,
  type InstructionPlan,
  type InstructionSpec,
} from "./instruction-contract";
import { fail, VMError } from "./json";
import {
  normalize,
  primitive,
  storageAddress,
  type Address,
  type RuntimeType,
  type SliceValue,
  type Value,
} from "./value";
import {
  packedAggregate,
  prepareStorageLayout,
  type StorageLayout,
  type StorageOwner,
} from "./aggregate-storage";

export type InstructionHandler = (frame: OpFrame) => void;
export type InstructionLookup = (spec: InstructionSpec) => InstructionHandler | undefined;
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
  static withStandard(extra?: InstructionSet): InstructionLookup {
    const bindings = extra && extra.#bindings;
    const defaults = standardSet.#bindings;
    for (const key of defaults.keys()) {
      if (bindings?.has(key)) fail("duplicate instruction binding", key);
    }
    return (spec) => {
      const binding = bindings?.get(spec.key) ?? defaults.get(spec.key);
      if (binding && binding.spec.fingerprint !== spec.fingerprint)
        fail("instruction fingerprint mismatch", spec.key);
      return binding?.execute;
    };
  }
}

const standardSet = new InstructionSet(standardInstructions);

/** VM values and page views are valid only until the handler returns. */
export interface Operand {
  readonly raw: Value;
  readonly data: Uint8Array;
  readonly len: number;
  readonly capacity: number;
  readonly stride: number;
  readonly elem: StorageLayout;
}

export interface OpFrame {
  input(index: number): Operand;
  result(index: number): Uint8Array;
  bits(index: number): bigint;
  setBits(index: number, bits: bigint): void;
  setComplex(index: number, real: number, imag: number): void;
  setValue(index: number, value: Value): void;
}

export function executeInstruction(
  plan: InstructionPlan,
  handler: InstructionHandler,
  inputs: Value[],
  owner: StorageOwner,
  pc: number,
  reserve: (size: bigint) => { release(): void },
  publish: (values: Value[]) => void,
): void {
  const key = plan.key + " at PC " + pc;
  const layouts = plan.outputs.map((t) => prepareStorageLayout(t));
  const lease = reserve(
    BigInt(layouts.reduce((n, l) => n + l.size, 64 * (inputs.length + layouts.length))),
  );
  const publishWrites: (() => void)[] = [];
  let live = false;
  try {
    const operands = inputs.map((raw): Operand => {
      const shape = raw.type.registry.underlying(raw.type);
      const slice = raw.kind === "slice" ? (raw.value as SliceValue) : undefined;
      const address =
        slice?.storage ?? (raw.kind === "pointer" ? (raw.value as Address) : undefined);
      const location = address && storageAddress(address);
      const packed = packedAggregate(raw);
      const string = raw.kind === "string" || raw.kind === "bytes";
      const layout = packed?.layout ?? prepareStorageLayout(raw.type);
      const indirect = shape.ref.kind === Kind.Pointer || shape.ref.kind === Kind.Slice;
      const elem = location
        ? slice
          ? location.layout.element!
          : location.layout
        : indirect
          ? prepareStorageLayout(raw.type.registry.element(raw.type)!)
          : string
            ? prepareStorageLayout(primitive(raw.type.registry, P.PrimitiveUint8))
            : (layout.element ?? layout);
      const stride = elem.size;
      const empty = raw.kind === "nil" && indirect;
      const len =
        slice?.length ??
        (string ? (raw.value as Uint8Array).length : empty ? 0 : (layout.length ?? 1));
      const capacity = slice?.capacity ?? len;
      let data: Uint8Array;
      if (location) {
        const offset = location.offset + (slice?.start ?? 0) * stride;
        data = owner.heap.borrow(location.handle, offset, len * stride);
        if (elem.references.length || elem.dynamics.length)
          publishWrites.push(() =>
            owner.heap.publishBorrow(location.handle, offset, capacity * stride),
          );
      } else if (packed) {
        data = packed.storage.handle
          ? owner.heap.borrow(packed.storage.handle, packed.offset, layout.size)
          : packed.storage.read(packed.offset, layout.size);
      } else if (string) data = raw.value as Uint8Array;
      else data = new Uint8Array();
      return { raw, data, len, capacity, stride, elem };
    });
    const results = new Array<Value | Uint8Array | undefined>(layouts.length).fill(undefined);
    const slots = layouts.map((l) => new Uint8Array(l.size));
    const scalar = new DataView(new ArrayBuffer(8));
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
    function output(i: number): RuntimeType {
      if (!live || !Number.isInteger(i) || !plan.outputs[i]) fail("invalid result index", key);
      return plan.outputs[i]!;
    }
    const frame: OpFrame = {
      input(i) {
        if (!live || !Number.isInteger(i) || !operands[i]) fail("invalid instruction borrow", key);
        return operands[i]!;
      },
      result(i) {
        output(i);
        const slot = slots[i]!;
        results[i] = slot;
        return slot;
      },
      bits(i) {
        const v = frame.input(i).raw;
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
      },
      setBits(i, bits) {
        results[i] = scalarValue(output(i), bits);
      },
      setComplex(i, real, imag) {
        const type = output(i);
        const p = type.registry.underlying(type).ref.primitive;
        if (p !== P.PrimitiveComplex64 && p !== P.PrimitiveComplex128)
          fail("expected complex", key);
        results[i] = normalize({ type, kind: "complex", value: { real, imag } });
      },
      setValue(i, value) {
        const t = output(i);
        if (!t.registry.identical(t, value.type)) fail("instruction result type mismatch", key);
        results[i] = value;
      },
    };
    live = true;
    try {
      let result: unknown;
      try {
        result = handler(frame);
      } finally {
        live = false;
        for (const commit of publishWrites) commit();
      }
      if (result instanceof Promise) void result.catch(() => {});
      if (result !== undefined) fail("asynchronous instruction", key);
      publish(
        results.map((slot, i) => {
          if (slot === undefined) fail("incomplete instruction", key);
          return slot instanceof Uint8Array
            ? owner.decode(plan.outputs[i]!, layouts[i]!, slot)
            : slot;
        }),
      );
    } catch (e) {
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
