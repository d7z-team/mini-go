import { Kind, PrimitiveKind } from "./contract.generated";
import {
  aggregateKind,
  packedAggregate,
  type PackedAggregate,
  type PackedStorage,
  prepareStorageLayout,
  storageReferences,
  type StorageLayout,
  type StorageOwner,
} from "./aggregate-storage";
import { readIntegerWords, type GuestHandle } from "./managed-heap";
import { fail } from "./json";
import type { AddressLocation, RuntimeType, Value } from "./value";

const KIND_NONE = 0;
const KIND_BOOL = 1;
const KIND_INT = 2;
const KIND_UINT = 3;
const KIND_FLOAT = 4;
const KIND_COMPLEX = 5;
const MAX_INLINE_BYTES = 128;
const MAX_INLINE_LOGICAL_BYTES = BigInt(MAX_INLINE_BYTES);

export type ScalarLaneValue = boolean | bigint | number;

export function isInlineLayout(layout: StorageLayout): boolean {
  // Descriptors (pointer, slice, map, interface, function, and resource
  // values) have their own fixed lane representation. The aggregate threshold
  // must never route one of them through copyAggregate.
  return (
    (layout.kind !== Kind.Array && layout.kind !== Kind.Struct && layout.kind !== Kind.Tuple) ||
    layout.logical <= MAX_INLINE_LOGICAL_BYTES
  );
}

class FramePayloadStorage implements PackedStorage {
  constructor(private readonly payload: Uint8Array) {}

  read(offset: number, length: number): Uint8Array {
    return this.payload.subarray(offset, offset + length);
  }

  write(offset: number, bytes: Uint8Array): void {
    this.payload.set(bytes, offset);
  }
}

function valueKind(value: Value): number {
  switch (value.kind) {
    case "bool":
      return KIND_BOOL;
    case "int":
      return KIND_INT;
    case "uint":
      return KIND_UINT;
    case "float":
      return KIND_FLOAT;
    case "complex":
      return KIND_COMPLEX;
    default:
      return KIND_NONE;
  }
}

function typeKind(type: RuntimeType): number {
  const underlying = type.registry.underlying(type);
  if (underlying.ref.kind !== Kind.Primitive) return KIND_NONE;
  switch (underlying.ref.primitive) {
    case PrimitiveKind.PrimitiveBool:
      return KIND_BOOL;
    case PrimitiveKind.PrimitiveInt:
    case PrimitiveKind.PrimitiveInt8:
    case PrimitiveKind.PrimitiveInt16:
    case PrimitiveKind.PrimitiveInt32:
    case PrimitiveKind.PrimitiveInt64:
      return KIND_INT;
    case PrimitiveKind.PrimitiveUint:
    case PrimitiveKind.PrimitiveUint8:
    case PrimitiveKind.PrimitiveUint16:
    case PrimitiveKind.PrimitiveUint32:
    case PrimitiveKind.PrimitiveUint64:
    case PrimitiveKind.PrimitiveUintptr:
      return KIND_UINT;
    case PrimitiveKind.PrimitiveFloat32:
    case PrimitiveKind.PrimitiveFloat64:
      return KIND_FLOAT;
    case PrimitiveKind.PrimitiveComplex64:
    case PrimitiveKind.PrimitiveComplex128:
      return KIND_COMPLEX;
    default:
      return KIND_NONE;
  }
}

export function prepareScalarStorage(types: readonly RuntimeType[]): {
  classes: Uint8Array;
  offsets: Uint32Array;
  counts: number[];
} {
  const classes = Uint8Array.from(types, typeKind);
  const counts = [0, 0, 0, 0, 0, 0];
  for (const kind of classes) counts[kind] = counts[kind]! + 1;
  const next = [0, 0, 0, counts[KIND_INT]!, 0, 0];
  const offsets = Uint32Array.from(classes, (kind) => next[kind]!++);
  return { classes, offsets, counts };
}

/**
 * Typed storage for frame locals and temporary slots.
 *
 * Each slot has one storage class and one offset into the corresponding bank;
 * the bank lengths are the number of slots of that class, rather than the
 * total slot count. Aggregate and descriptor slots use inline byte ranges;
 * their root lanes are enumerated without materializing guest Values.
 */
export class FrameStorage {
  readonly root: FrameStorage;
  private readonly classes: Uint8Array;
  private readonly offsets: Uint32Array;
  readonly initialized: Uint8Array;
  readonly bools: Uint8Array;
  readonly integerLow: Uint32Array;
  readonly integerHigh: Uint32Array;
  readonly numbers: Float64Array;
  private readonly complexReal: Float64Array;
  private readonly complexImag: Float64Array;
  private readonly layouts: (StorageLayout | undefined)[];
  private readonly dynamicReleases: Array<(() => void) | undefined>;
  private readonly payload: Uint8Array;
  private readonly view: DataView;
  private readonly packedStorage: PackedStorage;
  private readonly payloadStart: number;
  private readonly payloadEnd: number;

  /** Numeric bank capacity, including slot offsets and initialization bits. */
  static byteLength(
    types: readonly RuntimeType[],
    preparedLayouts?: readonly StorageLayout[],
  ): number {
    let bytes = types.length * 6;
    let payload = 0;
    for (let index = 0; index < types.length; index++) {
      const type = types[index]!;
      switch (typeKind(type)) {
        case KIND_NONE: {
          const layout = preparedLayouts?.[index] ?? prepareStorageLayout(type);
          payload =
            Math.ceil(payload / layout.alignment) * layout.alignment +
            (isInlineLayout(layout) ? layout.size : 8);
          break;
        }
        case KIND_BOOL:
          bytes++;
          break;
        case KIND_COMPLEX:
          bytes += 16;
          break;
        default:
          bytes += 8;
      }
    }
    return bytes + payload;
  }

  static logicalByteLength(layouts: readonly StorageLayout[]): bigint {
    return layouts.reduce(
      (bytes, layout) => bytes + (isInlineLayout(layout) ? layout.logical : 8n),
      0n,
    );
  }

  reset(): void {
    this.initialized.fill(0);
    if (this.payloadEnd === 0) return;
    for (const release of this.dynamicReleases) release?.();
    this.dynamicReleases.fill(undefined);
    this.payload.fill(0, this.payloadStart, this.payloadEnd);
  }

  values(count = this.types.length): Value[] {
    return Array.from({ length: count }, (_, index) => this.read(index)!);
  }

  *allReferences(): IterableIterator<GuestHandle> {
    if (this.payloadEnd === 0) return;
    for (let index = 0; index < this.types.length; index++) yield* this.references(index);
  }

  constructor(
    private readonly types: readonly RuntimeType[],
    private readonly owner: StorageOwner,
    preparedLayouts?: readonly StorageLayout[],
    shared?: { bank: FrameStorage; start: number },
  ) {
    this.root = shared?.bank.root ?? this;
    if (shared) {
      const bank = shared.bank,
        start = shared.start,
        end = start + types.length;
      this.classes = bank.classes.subarray(start, end);
      this.offsets = bank.offsets.subarray(start, end);
      this.initialized = bank.initialized.subarray(start, end);
      this.bools = bank.bools;
      this.integerLow = bank.integerLow;
      this.integerHigh = bank.integerHigh;
      this.numbers = bank.numbers;
      this.complexReal = bank.complexReal;
      this.complexImag = bank.complexImag;
      this.layouts = bank.layouts.slice(start, end);
      this.payload = bank.payload;
      this.view = bank.view;
      this.packedStorage = bank.packedStorage;
      this.payloadStart = bank.payload.byteLength;
      this.payloadEnd = 0;
      for (let index = 0; index < types.length; index++) {
        const layout = this.layouts[index];
        if (!layout) continue;
        this.payloadStart = Math.min(this.payloadStart, this.offsets[index]!);
        this.payloadEnd = Math.max(
          this.payloadEnd,
          this.offsets[index]! + (isInlineLayout(layout) ? layout.size : 8),
        );
      }
      if (this.payloadEnd === 0) this.payloadStart = 0;
      this.dynamicReleases = new Array(types.length);
      return;
    }
    const scalar = prepareScalarStorage(types);
    this.classes = scalar.classes;
    this.offsets = scalar.offsets;
    const counts = scalar.counts;
    this.initialized = new Uint8Array(types.length);
    this.bools = new Uint8Array(counts[KIND_BOOL]!);
    const integerCount = counts[KIND_INT]! + counts[KIND_UINT]!;
    this.integerLow = new Uint32Array(integerCount);
    this.integerHigh = new Uint32Array(integerCount);
    this.numbers = new Float64Array(counts[KIND_FLOAT]!);
    this.complexReal = new Float64Array(counts[KIND_COMPLEX]!);
    this.complexImag = new Float64Array(counts[KIND_COMPLEX]!);
    let size = 0;
    this.layouts = types.map((type, index) => {
      if (this.classes[index] !== KIND_NONE) return undefined;
      const layout = preparedLayouts?.[index] ?? prepareStorageLayout(type);
      size = Math.ceil(size / layout.alignment) * layout.alignment;
      this.offsets[index] = size;
      size += isInlineLayout(layout) ? layout.size : 8;
      return layout;
    });
    this.payload = new Uint8Array(size);
    this.payloadStart = 0;
    this.payloadEnd = size;
    this.view = new DataView(this.payload.buffer);
    this.packedStorage = new FramePayloadStorage(this.payload);
    this.dynamicReleases = new Array(types.length);
  }

  read(index: number): Value | undefined {
    if (!this.initialized[index]) return undefined;
    const type = this.types[index];
    const kind = this.classes[index];
    const offset = this.offsets[index]!;
    if (!type) return undefined;
    switch (kind) {
      case KIND_BOOL:
        return { type, kind: "bool", value: this.bools[offset] !== 0 };
      case KIND_INT:
        return { type, kind: "int", value: this.integerBigInt(offset, true) };
      case KIND_UINT:
        return { type, kind: "uint", value: this.integerBigInt(offset, false) };
      case KIND_FLOAT:
        return { type, kind: "float", value: this.numbers[offset]! };
      case KIND_COMPLEX:
        return {
          type,
          kind: "complex",
          value: { real: this.complexReal[offset]!, imag: this.complexImag[offset]! },
        };
      default:
        const layout = this.layouts[index]!;
        const kind = aggregateKind(type);
        if (kind) {
          let storage = this.packedStorage;
          let origin = offset;
          if (!isInlineLayout(layout)) {
            const handle = {
              slot: this.view.getUint32(offset, true),
              generation: this.view.getUint32(offset + 4, true),
            };
            storage = {
              handle,
              read: (offset, length) => this.owner.heap.read(handle, offset, length),
              write: (offset, bytes) => this.owner.heap.write(handle, bytes, offset),
            };
            origin = 0;
          }
          return {
            type,
            kind,
            value: {
              storage,
              offset: origin,
              layout,
              type,
              owner: this.owner,
              ...(isInlineLayout(layout) ? { commit: () => this.refreshDynamic(index) } : {}),
            } satisfies PackedAggregate,
          };
        }
        return this.owner.decode(type, layout, this.payload.subarray(offset, offset + layout.size));
    }
  }

  /** String descriptors stay in the frame; reads are bounded by the requested prefix. */
  readString(
    index: number,
    position: number,
    destination: Uint8Array,
    limit = destination.length,
  ): number | undefined {
    if (!this.initialized[index]) return undefined;
    const at = this.offsets[index]!;
    const length = this.view.getUint32(at + 12, true);
    if (position > length) fail("index out of range", "index", "panic");
    const handle = {
      slot: this.view.getUint32(at, true),
      generation: this.view.getUint32(at + 4, true),
    };
    const count = Math.min(limit, destination.length, length - position);
    destination.fill(0);
    for (let i = 0; i < count; i++)
      destination[i] = Number(
        this.owner.heap.readScalar(handle, this.view.getUint32(at + 8, true) + position + i, "u8"),
      );
    return count;
  }

  canCopyFrom(index: number, source: FrameStorage, sourceIndex: number): boolean {
    const layout = this.layouts[index];
    return (
      source.initialized[sourceIndex] !== 0 &&
      this.classes[index] === source.classes[sourceIndex] &&
      (!layout || isInlineLayout(layout)) &&
      this.types[index]!.registry.identical(this.types[index]!, source.types[sourceIndex]!)
    );
  }

  loadManaged(index: number, source: AddressLocation): boolean {
    const layout = this.layouts[index];
    if (
      !layout ||
      !isInlineLayout(layout) ||
      layout.dynamics.length ||
      layout.size !== source.layout.size
    )
      return false;
    this.owner.heap.readInto(
      source.handle,
      source.offset,
      this.payload.subarray(this.offsets[index]!, this.offsets[index]! + layout.size),
    );
    this.initialized[index] = 1;
    return true;
  }

  loadSnapshot(index: number, bytes: Uint8Array): boolean {
    const layout = this.layouts[index];
    if (
      !layout ||
      !isInlineLayout(layout) ||
      layout.dynamics.length ||
      layout.size !== bytes.length
    )
      return false;
    this.payload.set(bytes, this.offsets[index]!);
    this.initialized[index] = 1;
    return true;
  }

  storeManaged(index: number, destination: AddressLocation): boolean {
    const layout = this.layouts[index];
    if (
      !this.initialized[index] ||
      !layout ||
      !isInlineLayout(layout) ||
      layout.dynamics.length ||
      destination.layout.dynamics.length ||
      layout.size !== destination.layout.size
    )
      return false;
    this.owner.heap.write(
      destination.handle,
      this.payload.subarray(this.offsets[index]!, this.offsets[index]! + layout.size),
      destination.offset,
    );
    return true;
  }

  private sliceOffset(
    at: number,
    element: number,
    stride: number,
    path: "address" | "index" = "address",
  ): number {
    if (element < 0 || element >= this.view.getUint32(at + 16, true))
      fail(path === "index" ? "index out of range" : "slice index out of range", path, "panic");
    const offset =
      this.view.getUint32(at + 8, true) + (this.view.getUint32(at + 12, true) + element) * stride;
    if (offset > 0xffff_ffff) fail("element address exceeds managed storage", "address", "panic");
    return offset;
  }

  writeSliceAddress(
    index: number,
    element: number,
    stride: number,
    destination: FrameStorage,
    target: number,
  ): boolean {
    const layout = this.layouts[index];
    const output = destination.layouts[target];
    if (!this.initialized[index] || layout?.kind !== Kind.Slice || output?.kind !== Kind.Pointer)
      return false;
    const at = this.offsets[index]!;
    const offset = this.sliceOffset(at, element, stride);
    const out = destination.offsets[target]!;
    destination.payload.fill(0, out, out + output.size);
    destination.view.setUint32(out, this.view.getUint32(at, true), true);
    destination.view.setUint32(out + 4, this.view.getUint32(at + 4, true), true);
    destination.view.setUint32(out + 8, offset, true);
    destination.initialized[target] = 1;
    return true;
  }

  readElement(
    index: number,
    element: number,
    primitive: number,
    width: number,
    destination: FrameStorage,
    target: number,
  ): boolean {
    const layout = this.layouts[index];
    if (!this.initialized[index] || !layout || !isInlineLayout(layout)) return false;
    const at = this.offsets[index]!;
    if (layout.kind === Kind.Slice) {
      const handle = {
        slot: this.view.getUint32(at, true),
        generation: this.view.getUint32(at + 4, true),
      };
      const offset = this.sliceOffset(at, element, width, "index");
      this.loadScalar(handle, offset, primitive, width, destination, target);
    } else {
      if (layout.length === undefined) return false;
      if (element < 0 || element >= layout.length) fail("index out of range", "index", "panic");
      this.loadScalar(undefined, at + element * width, primitive, width, destination, target);
    }
    return true;
  }

  readPointer(
    index: number,
    primitive: number,
    width: number,
    destination: FrameStorage,
    target: number,
  ): boolean {
    if (!this.initialized[index] || this.layouts[index]?.kind !== Kind.Pointer) return false;
    const at = this.offsets[index]!;
    const handle = {
      slot: this.view.getUint32(at, true),
      generation: this.view.getUint32(at + 4, true),
    };
    if (handle.slot === 0 && handle.generation === 0)
      fail("nil pointer dereference", "pointer", "panic");
    this.loadScalar(
      handle,
      this.view.getUint32(at + 8, true),
      primitive,
      width,
      destination,
      target,
    );
    return true;
  }

  private loadScalar(
    handle: GuestHandle | undefined,
    offset: number,
    primitive: number,
    width: number,
    destination: FrameStorage,
    target: number,
  ): void {
    const out = destination.offsets[target]!;
    if (primitive >= PrimitiveKind.PrimitiveInt && primitive <= PrimitiveKind.PrimitiveUintptr) {
      const signed = primitive <= PrimitiveKind.PrimitiveInt64;
      if (handle)
        this.owner.heap.readIntegerBits(
          handle,
          offset,
          width,
          signed,
          destination.integerLow,
          destination.integerHigh,
          out,
        );
      else
        readIntegerWords(
          this.view,
          offset,
          width,
          signed,
          destination.integerLow,
          destination.integerHigh,
          out,
        );
    } else if (primitive === PrimitiveKind.PrimitiveBool)
      destination.bools[out] = Number(
        handle
          ? this.owner.heap.readScalar(handle, offset, "u8") !== 0
          : this.view.getUint8(offset) !== 0,
      );
    else
      destination.numbers[out] = handle
        ? Number(this.owner.heap.readScalar(handle, offset, width === 4 ? "f32" : "f64"))
        : width === 4
          ? this.view.getFloat32(offset, true)
          : this.view.getFloat64(offset, true);
    destination.initialized[target] = 1;
  }

  writeIndirectScalar(
    index: number,
    element: number | undefined,
    primitive: number,
    width: number,
    low: number,
    high: number,
    scalar: number,
  ): boolean {
    const kind = element === undefined ? Kind.Pointer : Kind.Slice;
    if (!this.initialized[index] || this.layouts[index]?.kind !== kind) return false;
    const at = this.offsets[index]!;
    const offset =
      element === undefined
        ? this.view.getUint32(at + 8, true)
        : this.sliceOffset(at, element, width);
    const handle = {
      slot: this.view.getUint32(at, true),
      generation: this.view.getUint32(at + 4, true),
    };
    if (handle.slot === 0 && handle.generation === 0)
      fail("nil pointer dereference", "pointer", "panic");
    if (primitive >= PrimitiveKind.PrimitiveInt && primitive <= PrimitiveKind.PrimitiveUintptr)
      this.owner.heap.writeIntegerBits(handle, offset, width, low, high);
    else
      this.owner.heap.writeScalar(
        handle,
        offset,
        primitive === PrimitiveKind.PrimitiveBool ? "u8" : width === 4 ? "f32" : "f64",
        scalar,
      );
    return true;
  }

  /** Copy a proven same-type location without creating a language Value. */
  copyFrom(index: number, source: FrameStorage, sourceIndex: number): boolean {
    if (!this.canCopyFrom(index, source, sourceIndex)) return false;
    this.copyPreparedFrom(index, source, sourceIndex);
    return true;
  }

  /** The caller has already checked every source before publishing results. */
  copyPreparedFrom(index: number, source: FrameStorage, sourceIndex: number): void {
    const target = this.offsets[index]!,
      at = source.offsets[sourceIndex]!;
    switch (this.classes[index]) {
      case KIND_BOOL:
        this.bools[target] = source.bools[at]!;
        break;
      case KIND_INT:
      case KIND_UINT:
        this.integerLow[target] = source.integerLow[at]!;
        this.integerHigh[target] = source.integerHigh[at]!;
        break;
      case KIND_FLOAT:
        this.numbers[target] = source.numbers[at]!;
        break;
      case KIND_COMPLEX:
        this.complexReal[target] = source.complexReal[at]!;
        this.complexImag[target] = source.complexImag[at]!;
        break;
      default: {
        const layout = this.layouts[index]!;
        const bytes = source.payload.subarray(at, at + layout.size);
        const retained = this.owner.retainDynamic?.(layout, bytes);
        this.payload.set(bytes, target);
        this.dynamicReleases[index]?.();
        this.dynamicReleases[index] = retained;
      }
    }
    this.initialized[index] = 1;
  }

  /** Read a primitive lane without materializing a guest Value wrapper. */
  readScalar(index: number): ScalarLaneValue | undefined {
    if (!this.initialized[index]) return undefined;
    const offset = this.offsets[index]!;
    switch (this.classes[index]) {
      case KIND_BOOL:
        return this.bools[offset] !== 0;
      case KIND_INT:
        return this.integerBigInt(offset, true);
      case KIND_UINT:
        return this.integerBigInt(offset, false);
      case KIND_FLOAT:
        return this.numbers[offset]!;
      default:
        return undefined;
    }
  }

  private integerBigInt(offset: number, signed: boolean): bigint {
    const bits = (BigInt(this.integerHigh[offset]!) << 32n) | BigInt(this.integerLow[offset]!);
    return signed ? BigInt.asIntN(64, bits) : bits;
  }

  /** Copy an integer lane into caller-owned scratch storage. */
  readIntegerBits(index: number, target: Uint32Array, targetOffset: number): boolean {
    const kind = this.classes[index];
    if (!this.initialized[index] || (kind !== KIND_INT && kind !== KIND_UINT)) return false;
    const offset = this.offsets[index]!;
    target[targetOffset] = this.integerLow[offset]!;
    target[targetOffset + 1] = this.integerHigh[offset]!;
    return true;
  }

  readComplex(index: number, target: Float64Array, offset: number): boolean {
    if (!this.initialized[index] || this.classes[index] !== KIND_COMPLEX) return false;
    const at = this.offsets[index]!;
    target[offset] = this.complexReal[at]!;
    target[offset + 1] = this.complexImag[at]!;
    return true;
  }

  writeComplex(index: number, real: number, imag: number): boolean {
    if (this.classes[index] !== KIND_COMPLEX) return false;
    const at = this.offsets[index]!;
    this.complexReal[at] = real;
    this.complexImag[at] = imag;
    this.initialized[index] = 1;
    return true;
  }

  /** Write an already normalized pair-u32 integer lane. */
  writeIntegerBits(index: number, low: number, high: number): boolean {
    const kind = this.classes[index];
    if (kind !== KIND_INT && kind !== KIND_UINT) return false;
    const offset = this.offsets[index]!;
    this.integerLow[offset] = low;
    this.integerHigh[offset] = high;
    this.initialized[index] = 1;
    return true;
  }

  private refreshDynamic(index: number): void {
    const layout = this.layouts[index];
    if (!layout) return;
    this.dynamicReleases[index]?.();
    this.dynamicReleases[index] = this.owner.retainDynamic?.(
      layout,
      this.payload.subarray(this.offsets[index]!, this.offsets[index]! + layout.size),
    );
  }

  write(index: number, value: Value): boolean {
    const kind = valueKind(value);
    if (this.classes[index] === KIND_NONE) {
      const layout = this.layouts[index]!;
      if (!isInlineLayout(layout)) {
        const copied = this.owner.copyAggregate(value).value as PackedAggregate;
        const handle = copied.storage.handle!;
        const offset = this.offsets[index]!;
        this.view.setUint32(offset, handle.slot, true);
        this.view.setUint32(offset + 4, handle.generation, true);
        this.initialized[index] = 1;
        return true;
      }
      const releaseConstruction = this.owner.beginConstruction?.();
      try {
        const offset = this.offsets[index]!;
        const target = this.payload.subarray(offset, offset + layout.size);
        let source = value;
        const packed = packedAggregate(value);
        if (
          packed &&
          packed.storage === this.packedStorage &&
          packed.offset < offset + layout.size &&
          packed.offset + packed.layout.size > offset
        ) {
          // A direct encode may otherwise overwrite a field before it has
          // been read (parallel assignment and self-assignment are valid).
          const bytes = Uint8Array.from(packed.storage.read(packed.offset, packed.layout.size));
          source = {
            ...value,
            value: {
              ...packed,
              storage: new FramePayloadStorage(bytes),
              offset: 0,
            } satisfies PackedAggregate,
          };
        }
        const encoded = this.owner.encodeInto(source, layout, this.types[index]!, target);
        const retainDynamic = this.owner.retainDynamic?.(layout, encoded);
        if (encoded !== target) target.set(encoded);
        this.dynamicReleases[index]?.();
        this.dynamicReleases[index] = retainDynamic;
        this.initialized[index] = 1;
        return true;
      } finally {
        releaseConstruction?.();
      }
    }
    if (kind === KIND_NONE || this.classes[index] !== kind) return false;
    const offset = this.offsets[index]!;
    this.initialized[index] = 1;
    switch (kind) {
      case KIND_BOOL:
        this.bools[offset] = value.value ? 1 : 0;
        break;
      case KIND_INT:
      case KIND_UINT:
        {
          const bits = BigInt.asUintN(64, value.value as bigint);
          this.integerLow[offset] = Number(bits & 0xffff_ffffn);
          this.integerHigh[offset] = Number(bits >> 32n);
        }
        break;
      case KIND_FLOAT:
        this.numbers[offset] = value.value as number;
        break;
      case KIND_COMPLEX: {
        const complex = value.value as { real: number; imag: number };
        this.complexReal[offset] = complex.real;
        this.complexImag[offset] = complex.imag;
        break;
      }
    }
    return true;
  }

  /** Write a primitive lane whose type was proved by the prepared function. */
  writeScalar(index: number, value: ScalarLaneValue): boolean {
    const offset = this.offsets[index]!;
    switch (this.classes[index]) {
      case KIND_BOOL:
        if (typeof value !== "boolean") return false;
        this.bools[offset] = value ? 1 : 0;
        break;
      case KIND_INT:
      case KIND_UINT:
        if (typeof value !== "bigint") return false;
        {
          const bits = BigInt.asUintN(64, value);
          this.integerLow[offset] = Number(bits & 0xffff_ffffn);
          this.integerHigh[offset] = Number(bits >> 32n);
        }
        break;
      case KIND_FLOAT:
        if (typeof value !== "number") return false;
        this.numbers[offset] = value;
        break;
      default:
        return false;
    }
    this.initialized[index] = 1;
    return true;
  }

  clear(index: number): void {
    this.dynamicReleases[index]?.();
    this.dynamicReleases[index] = undefined;
    this.initialized[index] = 0;
    const layout = this.layouts[index];
    if (layout)
      this.payload.fill(
        0,
        this.offsets[index]!,
        this.offsets[index]! + (isInlineLayout(layout) ? layout.size : 8),
      );
  }

  initializeZero(index: number): void {
    this.clear(index);
    const type = this.types[index]!;
    const layout = this.layouts[index];
    if (layout && !isInlineLayout(layout)) {
      this.write(index, {
        type,
        kind: aggregateKind(type)!,
        value: {
          storage: new FramePayloadStorage(new Uint8Array(layout.size)),
          offset: 0,
          layout,
          type,
          owner: this.owner,
        } satisfies PackedAggregate,
      });
      return;
    }
    const offset = this.offsets[index]!;
    switch (this.classes[index]) {
      case KIND_BOOL:
        this.bools[offset] = 0;
        break;
      case KIND_INT:
      case KIND_UINT:
        this.integerLow[offset] = 0;
        this.integerHigh[offset] = 0;
        break;
      case KIND_FLOAT:
        this.numbers[offset] = 0;
        break;
      case KIND_COMPLEX:
        this.complexReal[offset] = this.complexImag[offset] = 0;
        break;
    }
    this.initialized[index] = 1;
  }

  *references(index: number): IterableIterator<GuestHandle> {
    const layout = this.layouts[index];
    if (!this.initialized[index] || !layout) return;
    if (!isInlineLayout(layout)) {
      const offset = this.offsets[index]!;
      yield {
        slot: this.view.getUint32(offset, true),
        generation: this.view.getUint32(offset + 4, true),
      };
      return;
    }
    yield* storageReferences(layout, this.view, this.offsets[index]!);
  }

  /** Collect dynamic type IDs stored in initialized aggregate payload lanes. */
  collectDynamicTypeIDs(target: Set<number>): void {
    for (let index = 0; index < this.types.length; index++) {
      const layout = this.layouts[index];
      // Scan the raw lane even for a currently uninitialized slot. A frame
      // can be collected while a slot is being replaced; retaining the
      // descriptor for that transient byte pattern keeps a following decode
      // valid until reset clears the bank.
      if (!layout || !isInlineLayout(layout) || layout.dynamics.length === 0) continue;
      const base = this.offsets[index]!;
      for (const offset of layout.dynamics) {
        const id = this.view.getUint32(base + offset, true);
        target.add(id);
      }
    }
  }

  collectRuntimeTypes(target: Set<RuntimeType>): void {
    for (const type of this.types) target.add(type);
  }
}
