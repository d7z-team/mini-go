import {
  Kind,
  PrimitiveKind as P,
  STORAGE_PRIMITIVE_BYTES,
  WIRE_FIELDS,
  OPCODE_NAMES,
  KEYWORDS,
  COMPUTE_EXTENSIONS,
} from "./contract.generated";
import {
  array,
  boolean,
  fail,
  integer,
  schemaObject,
  sha256Hex,
  string,
  type JsonValue,
} from "./json";
import {
  parseTypeRef,
  primitive,
  type TypeRegistry,
  type TypeRef,
  type RuntimeType,
  type FunctionSignature,
} from "./value";

export interface InstructionSpec {
  readonly key: string;
  readonly fingerprint: string;
}
export interface InstructionPlan extends InstructionSpec {
  id: number;
  bit: bigint;
  cost: number;
  snapshot: boolean;
  inputs: {
    type: RuntimeType;
    limit: number;
    immediate: boolean;
    write: boolean;
    fields: { path: number[]; write: boolean }[];
  }[];
  outputs: RuntimeType[];
}

const utf8 = new TextEncoder();
export function compareNames(a: string, b: string): number {
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    const diff = a.codePointAt(i)! - b.codePointAt(i)!;
    if (diff) return diff;
  }
  return a.length - b.length;
}

export function instructionOwner(key: string): string {
  const match = /^([^@#\s\p{Cc}]+)#([\p{L}_][\p{L}\p{Nd}_]*)@([1-9]\d{0,9})$/u.exec(key);
  if (
    !match ||
    utf8.encode(key).length > 1024 ||
    Number(match[3]) > 0xffffffff ||
    KEYWORDS.has(match[2]!) ||
    OPCODE_NAMES.some((n, i) => i > 0 && n === match[2])
  )
    fail("invalid instruction key", key);
  return match[1]!;
}

export async function instructionPlans(
  registry: TypeRegistry,
  raw: JsonValue | undefined,
): Promise<InstructionPlan[]> {
  const plans: InstructionPlan[] = [];
  const items = array(raw, registry.module);
  if (items.length > 1024) fail("too many instruction contracts", registry.module);
  for (const item of items) {
    const c = schemaObject(item, registry.module, WIRE_FIELDS.InstructionContract);
    const key = string(c.key, registry.module);
    const owner = instructionOwner(key);
    const invalid = (): never => fail("invalid instruction contract", key);
    if (plans.length && compareNames(plans.at(-1)!.key, key) >= 0) invalid();
    const cost = integer(c.cost, key),
      snapshot = boolean(c.snapshot, key);
    const inputs = array(c.inputs, key),
      outputs = array(c.outputs, key);
    if (cost < 1 || cost > 1048576 || inputs.length + outputs.length > 64) invalid();
    const plan: InstructionPlan = {
      id: 0,
      bit: 0n,
      key,
      cost,
      snapshot,
      fingerprint: string(c.fingerprint, key),
      inputs: [],
      outputs: [],
    };
    // Encode logical types in declaration order. Node IDs and physical offsets are local to the backend.
    let buf = "",
      work = 0,
      bytes = 0,
      refs = 0,
      elements = 0,
      writes = 0;
    const seen = new Set<string>();
    const num = (n: number | boolean) => {
      buf += Number(n) + ";";
    };
    const text = (s: string) => {
      num(utf8.encode(s).length);
      buf += s;
    };
    const signature = (s: FunctionSignature, d: number) => {
      num(s.variadic);
      num(s.params.length);
      num(s.results.length);
      for (const p of s.params) encode(p.type, d + 1);
      for (const r of s.results) encode(r, d + 1);
    };
    function encode(t: TypeRef | undefined, d: number): void {
      if (!t || d > 64 || ++work > 8192 || buf.length > 262144) return invalid();
      const n = registry.node(registry.runtime(t));
      if (t.kind === Kind.Named && n?.alias) return encode(n.alias_target, d + 1);
      num(t.kind);
      if (t.kind === Kind.Any) return;
      if (t.kind === Kind.Primitive && t.primitive > 0 && t.primitive <= P.PrimitiveFunction)
        return num(t.primitive);
      if (!n || n.kind !== t.kind) return invalid();
      switch (n.kind) {
        case Kind.Named: {
          const { module_path, decl_id } = n.identity;
          if (
            t.named.module_path &&
            (t.named.module_path !== module_path || t.named.decl_id !== decl_id)
          )
            invalid();
          text(module_path);
          text(decl_id);
          if (seen.has(n.id)) return;
          seen.add(n.id);
          num(n.typeArgs.length);
          for (const arg of n.typeArgs) encode(arg, d + 1);
          encode(n.underlying, d + 1);
          break;
        }
        case Kind.Struct:
          num(n.fields.length);
          for (const f of n.fields) {
            text(f.name);
            text(f.packagePath);
            text(Array.from(f.tag, (b) => b.toString(16).padStart(2, "0")).join(""));
            num(f.embedded);
            encode(f.type, d + 1);
          }
          return;
        case Kind.Interface:
          if (n.typeSet) invalid();
          break;
        case Kind.Function:
          return signature(n.signature ?? invalid(), d);
        case Kind.Map:
          encode(n.key, d + 1);
          return encode(n.elem, d + 1);
        case Kind.Array:
          if (n.length < 0 || n.length > 1048576) invalid();
          num(n.length);
          return encode(n.elem, d + 1);
        case Kind.Waitable:
          num(n.direction);
          return encode(n.elem, d + 1);
        case Kind.Pointer:
        case Kind.Slice:
          return encode(n.elem, d + 1);
        default:
          return invalid();
      }
      num(n.methods.length);
      for (const m of [...n.methods].sort((a, b) => compareNames(a.name, b.name))) {
        text(m.name);
        num(m.receiver.kind === Kind.Pointer);
        signature(m.signature, d);
      }
    }
    function account(type: RuntimeType, count: number, d = 0): void {
      if (++work > 16384 || count > 65536 || d > 64) invalid();
      const shape = registry.underlying(type),
        n = registry.node(shape);
      switch (shape.ref.kind) {
        case Kind.Array:
          if (n!.length > 65536) invalid();
          account(registry.runtime(n!.elem!), count * n!.length, d + 1);
          break;
        case Kind.Struct:
          for (const f of n!.fields) account(registry.runtime(f.type), count, d + 1);
          break;
        case Kind.Primitive: {
          const p = shape.ref.primitive;
          bytes += count * STORAGE_PRIMITIVE_BYTES[p]!;
          if (p === P.PrimitiveString || p >= P.PrimitiveError) refs += count;
          break;
        }
        default:
          bytes += count * 32;
          refs += count;
      }
      if (bytes > 1048576 || refs > 16384) invalid();
    }
    text(key);
    num(cost);
    num(snapshot);
    num(inputs.length);
    num(outputs.length);
    for (const value of inputs) {
      const i = schemaObject(value, key, WIRE_FIELDS.InstructionInput);
      const type = registry.runtime(parseTypeRef(i.type!, key));
      const limit = integer(i.limit, key, true),
        immediate = boolean(i.immediate, key),
        write = boolean(i.write, key);
      const fields = array(i.fields, key);
      encode(type.ref, 0);
      num(limit);
      num(immediate);
      num(write);
      num(fields.length);
      const shape = registry.underlying(type),
        kind = shape.ref.kind;
      const isString = kind === Kind.Primitive && shape.ref.primitive === P.PrimitiveString;
      if (
        (isString || kind === Kind.Slice) !== limit > 0 ||
        limit < 0 ||
        limit > 65536 ||
        fields.length > 64 ||
        (write && fields.length) ||
        (immediate &&
          (kind !== Kind.Primitive || isString || shape.ref.primitive >= P.PrimitiveError))
      )
        invalid();
      const count = limit || (kind === Kind.Array ? registry.node(shape)!.length : 1);
      elements += count;
      if (elements > 65536) invalid();
      const element = isString
        ? primitive(registry, P.PrimitiveUint8)
        : kind === Kind.Array || kind === Kind.Pointer || kind === Kind.Slice
          ? registry.element(shape)!
          : type;
      if (!fields.length) account(element, count);
      const projections: { path: number[]; write: boolean }[] = [];
      for (const rawField of fields) {
        const f = schemaObject(rawField, key, WIRE_FIELDS.InstructionField);
        const path = array(f.path, key).map((index) => integer(index, key));
        if (!path.length || path.length > 16) invalid();
        const prev = projections.at(-1)?.path;
        if (prev) {
          const diff = prev.findIndex((v, i) => v !== path[i]);
          if (diff < 0 || diff >= path.length || prev[diff]! > path[diff]!) invalid();
        }
        const writable = boolean(f.write, key);
        num(writable);
        num(path.length);
        let target = element;
        for (const index of path) {
          const node = registry.node(registry.underlying(target));
          const field = node?.fields[index];
          if (
            node?.kind !== Kind.Struct ||
            !field ||
            field.name === "_" ||
            (field.packagePath && field.packagePath !== owner && !/^\p{Lu}/u.test(field.name))
          )
            invalid();
          num(index);
          target = registry.runtime(field!.type);
        }
        account(target, count);
        projections.push({ path, write: writable });
      }
      if (write || projections.some((f) => f.write)) {
        writes++;
        if (kind !== Kind.Pointer && kind !== Kind.Slice) invalid();
      }
      plan.inputs.push({ type, limit, write, immediate, fields: projections });
    }
    for (const output of outputs) {
      const type = registry.runtime(parseTypeRef(output, key));
      encode(type.ref, 0);
      account(type, 1);
      plan.outputs.push(type);
    }
    const encoded = utf8.encode(buf);
    if (
      (snapshot && (writes !== 1 || inputs.length < 2)) ||
      encoded.length > 262144 ||
      (await sha256Hex(encoded)) !== plan.fingerprint
    )
      invalid();
    plans.push(plan);
  }
  return plans;
}

export function linkInstructions(
  tables: ReadonlyMap<string, InstructionPlan[]>,
): InstructionPlan[] {
  const definitions = new Map<string, InstructionPlan>();
  for (const [module, plans] of tables)
    for (const p of plans) if (instructionOwner(p.key) === module) definitions.set(p.key, p);
  if (definitions.size > 4096) fail("instruction limit exceeded", "image");
  const ordered = [...definitions.values()].sort((a, b) => compareNames(a.key, b.key));
  ordered.forEach((p, i) => {
    p.id = i;
    p.bit = 1n << BigInt(COMPUTE_EXTENSIONS.size + i);
  });
  for (const plans of tables.values())
    for (const p of plans) {
      const definition = definitions.get(p.key);
      if (!definition || definition.fingerprint !== p.fingerprint)
        fail("conflicting instruction contract", p.key);
      p.id = definition.id;
      p.bit = definition.bit;
    }
  return ordered;
}
