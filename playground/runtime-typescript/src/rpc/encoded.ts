import {
  Decoder,
  Encoder,
  RPCError,
  Schema,
  checkReference,
  compareBytes,
  limits,
} from "./endpoint";
import type { RPCResourceReference, RPCWireValue } from "./endpoint";
import type { RPCValue } from "./types";
import type { CallObservation } from "./observation";

export enum ValueKind {
  Nil,
  Bool,
  Int,
  Uint,
  Float,
  Complex,
  String,
  Bytes,
  Slice,
  Map,
  Struct,
  Optional,
  Resource,
}
interface ResourceSpan {
  start: number;
  end: number;
  reference: RPCResourceReference;
}
export interface ResourceCodec {
  encode(value: RPCValue): RPCResourceReference;
  decode(reference: RPCResourceReference): RPCValue;
}
export const wireKinds = {
  nil: ValueKind.Nil,
  bool: ValueKind.Bool,
  int: ValueKind.Int,
  uint: ValueKind.Uint,
  float: ValueKind.Float,
  complex: ValueKind.Complex,
  string: ValueKind.String,
  bytes: ValueKind.Bytes,
  slice: ValueKind.Slice,
  map: ValueKind.Map,
  struct: ValueKind.Struct,
  optional: ValueKind.Optional,
  wireResource: ValueKind.Resource,
} as const satisfies Record<RPCWireValue["data"]["kind"], ValueKind>;

const noChildren = ["", ""] as const;

export function checkValueKind(
  type: string,
  kind: ValueKind,
  number: bigint,
): readonly [string, string] {
  if (kind === ValueKind.Nil && type !== "string" && type !== "bytestring") return noChildren;
  if (kind === ValueKind.Resource) return noChildren;
  if (type === "bool") {
    if (kind === ValueKind.Bool) return noChildren;
  } else if (type === "string") {
    if (kind === ValueKind.String) return noChildren;
  } else if (type === "bytestring" || type === "[]uint8") {
    if (kind === ValueKind.Bytes) return noChildren;
  } else if (/^int(8|16|32|64)$/.test(type)) {
    if (kind === ValueKind.Int) return noChildren;
  } else if (/^uint(8|16|32|64)$/.test(type)) {
    if (kind === ValueKind.Uint) return noChildren;
  } else if (type === "float32" || type === "float64") {
    if (kind === ValueKind.Float) return noChildren;
  } else if (type === "complex64" || type === "complex128") {
    if (kind === ValueKind.Complex) return noChildren;
  } else if (type.startsWith("[]")) {
    if (kind === ValueKind.Slice && type.length > 2) return ["", type.slice(2)];
  } else if (type.startsWith("optional[")) {
    if (kind === ValueKind.Optional && type.length > 10 && type.endsWith("]"))
      return ["", type.slice(9, -1)];
  } else if (type.startsWith("map[")) {
    if (kind === ValueKind.Map) {
      let level = 1;
      for (let i = 4; i < type.length; i++) {
        if (type[i] === "[") level++;
        if (type[i] === "]" && --level === 0) {
          if (i > 4 && i + 1 < type.length) return [type.slice(4, i), type.slice(i + 1)];
          break;
        }
      }
    }
  } else if (
    kind === ValueKind.Struct ||
    (kind === ValueKind.Int &&
      type.includes(".") &&
      number >= -2147483648n &&
      number <= 2147483647n)
  )
    return noChildren;
  throw new RPCError("protocol", "RPC type and kind mismatch");
}

/** Immutable validated schema bytes. Public binary input and output are copied. */
export class EncodedValues {
  private constructor(
    readonly schema: Schema,
    private readonly data: Uint8Array,
    readonly count: number,
    private readonly spans: readonly ResourceSpan[],
    private readonly resourceCodec?: ResourceCodec,
    private readonly observation?: CallObservation,
  ) {}
  bytes(): Uint8Array {
    return this.data.slice();
  }
  resources(): readonly RPCResourceReference[] {
    return this.spans.map(({ reference }) => ({ ...reference }));
  }
  values(): RPCWireValue[] {
    return this.schema.decode(this.data);
  }
  compare(other: EncodedValues): number {
    return compareBytes(this.data, other.data);
  }
  withResources(codec: ResourceCodec): EncodedValues {
    return new EncodedValues(
      this.schema,
      this.data,
      this.count,
      this.spans,
      codec,
      this.observation,
    );
  }
  withObservation(observation: CallObservation): EncodedValues {
    return new EncodedValues(
      this.schema,
      this.data,
      this.count,
      this.spans,
      this.resourceCodec,
      observation,
    );
  }
  encoder(count: number): ValueEncoder {
    return new ValueEncoder(this.schema, count, this.resourceCodec, this.observation);
  }
  decoder(count: number): ValueDecoder {
    return new ValueDecoder(this.schema, this.data, count, this.resourceCodec, this.observation);
  }
  static parse(schema: Schema, input: Uint8Array): EncodedValues {
    Decoder.checkSize(input, limits.maxMessageBytes);
    return this.scan(schema, new Uint8Array(input));
  }
  private static scan(
    schema: Schema,
    data: Uint8Array,
    target?: Schema,
    codec?: ResourceCodec,
    observation?: CallObservation,
  ): EncodedValues {
    const d = new Decoder(data, limits.maxMessageBytes, schema.types),
      out = target ? new Encoder(target.slots) : undefined;
    const count = d.count(limits.maxValueElements);
    out?.uint(count);
    const spans: ResourceSpan[] = [];
    let elements = 0;
    const copy = (start: number) => out?.fixed(data.subarray(start, d.position));
    const visit = (depth: number, expected = ""): void => {
      if (++elements > limits.maxValueElements || depth > limits.maxValueDepth)
        throw new RPCError("resource_exhausted", "RPC value structure limit exceeded");
      const type = d.type();
      if (expected && type !== expected)
        throw new RPCError("protocol", "RPC element type mismatch");
      out?.type(type);
      const start = d.position,
        kind = d.number();
      const [key, element] = checkValueKind(type, kind, kind === ValueKind.Int ? d.int() : 0n);
      if (kind === ValueKind.Nil) {
        copy(start);
        return;
      }
      if (kind === ValueKind.Resource) {
        const refStart = d.position,
          reference = d.resourceRef(type, depth);
        const mapped = out ? out.byteLength + refStart - start : refStart;
        spans.push({ start: mapped, end: mapped + d.position - refStart, reference });
        copy(start);
        return;
      }
      switch (kind) {
        case ValueKind.Bool:
          d.bool();
          break;
        case ValueKind.Int:
          break;
        case ValueKind.Uint:
          d.uint();
          break;
        case ValueKind.Float:
          d.fixed(8);
          break;
        case ValueKind.Complex:
          d.fixed(16);
          break;
        case ValueKind.String:
          d.string();
          break;
        case ValueKind.Bytes:
          d.rawView();
          break;
        case ValueKind.Slice:
        case ValueKind.Map:
        case ValueKind.Struct:
        case ValueKind.Optional: {
          const width = kind === ValueKind.Map ? 2 : 1;
          const children =
            kind === ValueKind.Optional
              ? 1
              : d.count(Math.floor((limits.maxValueElements - elements) / width));
          copy(start);
          const fields = kind === ValueKind.Struct ? new Set<number>() : undefined;
          for (let i = 0; i < children; i++) {
            if (fields) {
              const start = d.position;
              d.fieldID(fields);
              copy(start);
            }
            if (kind === ValueKind.Map) visit(depth + 1, key);
            visit(depth + 1, element);
          }
          return;
        }
        default:
          throw new RPCError("protocol", "invalid RPC value kind");
      }
      copy(start);
    };
    for (let i = 0; i < count; i++) visit(0);
    d.done();
    return new EncodedValues(
      target ?? schema,
      out?.result() ?? data,
      count,
      spans,
      codec,
      observation,
    );
  }
  convert(schema: Schema): EncodedValues {
    if (this.schema.identity === schema.identity)
      return new EncodedValues(
        schema,
        this.data,
        this.count,
        this.spans,
        this.resourceCodec,
        this.observation,
      );
    return EncodedValues.scan(this.schema, this.data, schema, this.resourceCodec, this.observation);
  }
  mapResources(map: (reference: RPCResourceReference) => RPCResourceReference): EncodedValues {
    if (!this.spans.length) return this;
    const out = new Encoder(),
      spans: ResourceSpan[] = [];
    let last = 0;
    for (const span of this.spans) {
      const reference = map({ ...span.reference });
      checkReference(reference, span.reference.typeHash, 0);
      out.fixed(this.data.subarray(last, span.start));
      const start = out.byteLength;
      out.resourceRef(reference);
      spans.push({ start, end: out.byteLength, reference });
      last = span.end;
    }
    out.fixed(this.data.subarray(last));
    return new EncodedValues(
      this.schema,
      out.result(),
      this.count,
      spans,
      this.resourceCodec,
      this.observation,
    );
  }
}

/** Typed writers are sealed by finish; no returned payload shares mutable writer storage. */
export class ValueEncoder {
  private readonly started: number | undefined;
  private readonly wire: Encoder;
  private depth = 0;
  private elements = 0;
  private finished = false;
  constructor(
    readonly schema: Schema,
    count: number,
    private readonly resourceCodec?: ResourceCodec,
    private readonly observation?: CallObservation,
  ) {
    this.started = observation?.start();
    this.wire = new Encoder(schema.slots);
    this.size(count, 1);
  }
  begin(type: string, kind: ValueKind): void {
    if (this.finished) throw new RPCError("failed_precondition", "RPC encoder is finished");
    if (++this.elements > limits.maxValueElements || ++this.depth > limits.maxValueDepth + 1)
      throw new RPCError("resource_exhausted", "RPC structure limit exceeded");
    this.wire.type(type);
    this.wire.uint(kind);
  }
  end(): void {
    this.depth--;
  }
  uint(v: number | bigint): void {
    this.wire.uint(v);
  }
  int(v: bigint): void {
    this.wire.int(v);
  }
  bool(v: boolean): void {
    this.wire.bool(v);
  }
  float(v: number): void {
    this.wire.float(v);
  }
  string(v: string): void {
    this.wire.string(v);
  }
  bytes(v: Uint8Array): void {
    this.wire.raw(v);
  }
  size(count: number, width: number): void {
    if (
      !Number.isSafeInteger(count) ||
      count < 0 ||
      width <= 0 ||
      count > (limits.maxValueElements - this.elements) / width
    )
      throw new RPCError("resource_exhausted", "RPC element limit exceeded");
    this.wire.uint(count);
  }
  keyEncoder(): ValueEncoder {
    return new ValueEncoder(this.schema, 1, this.resourceCodec);
  }
  key(key: EncodedValues): void {
    if (key.count !== 1) throw new RPCError("protocol", "invalid RPC map key");
    this.wire.fixed(key.convert(this.schema).bytes().subarray(1));
  }
  reference(value: RPCValue): void {
    if (value.data.kind === "nil") {
      this.begin(value.type, ValueKind.Nil);
      this.end();
      return;
    }
    let reference = this.resourceCodec?.encode(value);
    if (!reference) {
      if (value.data.kind !== "resource" || typeof value.data.value !== "number")
        throw new RPCError("invalid_argument", "resource requires its binding owner");
      reference = { epoch: 1, objectId: value.data.value, typeHash: value.type };
    }
    this.begin(value.type, ValueKind.Resource);
    this.wire.resourceRef(reference);
    this.end();
  }
  finish(): EncodedValues {
    if (this.finished || this.depth !== 0)
      throw new RPCError("failed_precondition", "unfinished or finished RPC encoder");
    this.finished = true;
    const values = this.schema.parse(this.wire.result());
    this.observation?.end("encode", this.started);
    return this.resourceCodec ? values.withResources(this.resourceCodec) : values;
  }
}

export class ValueDecoder {
  private readonly started: number | undefined;
  private finished = false;
  private readonly wire: Decoder;
  constructor(
    schema: Schema,
    data: Uint8Array,
    count: number,
    private readonly resourceCodec?: ResourceCodec,
    private readonly observation?: CallObservation,
  ) {
    this.started = observation?.start();
    this.wire = new Decoder(data, limits.maxMessageBytes, schema.types);
    if (this.wire.number() !== count) throw new RPCError("protocol", "RPC tuple count mismatch");
  }
  kind(type: string): ValueKind {
    if (this.wire.type() !== type) throw new RPCError("protocol", "RPC typed value mismatch");
    const kind = this.wire.number();
    if (kind > ValueKind.Resource) throw new RPCError("protocol", "invalid RPC value kind");
    return kind;
  }
  header(type: string, kind: ValueKind): void {
    if (this.kind(type) !== kind) throw new RPCError("protocol", "RPC typed kind mismatch");
  }
  uint(): bigint {
    return this.wire.uint();
  }
  number(): number {
    return this.wire.number();
  }
  int(): bigint {
    return this.wire.int();
  }
  bool(): boolean {
    return this.wire.bool();
  }
  float(): number {
    return this.wire.float();
  }
  string(): string {
    return this.wire.string();
  }
  bytes(): Uint8Array {
    return this.wire.bytes();
  }
  count(): number {
    return this.wire.count(limits.maxValueElements);
  }
  reference(type: string): RPCValue {
    const kind = this.kind(type);
    if (kind === ValueKind.Nil) return { type, data: { kind: "nil" } };
    if (kind !== ValueKind.Resource) throw new RPCError("protocol", "invalid RPC resource");
    const reference = this.wire.resourceRef(type);
    return (
      this.resourceCodec?.decode(reference) ?? {
        type,
        data: { kind: "resource", value: reference.objectId },
      }
    );
  }
  done(): void {
    this.wire.done();
    if (!this.finished) this.observation?.end("decode", this.started);
    this.finished = true;
  }
}
