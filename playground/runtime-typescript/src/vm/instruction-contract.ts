import {
  Kind,
  PrimitiveKind as P,
  WIRE_FIELDS,
  OPCODE_NAMES,
  KEYWORDS,
} from "./contract.generated";
import { array, fail, schemaObject, sha256Hex, string, type JsonValue } from "./json";
import {
  parseTypeRef,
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
  inputs: RuntimeType[];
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
  const match = /^([^@#\s\p{Cc}]+)#([\p{L}_][\p{L}\p{Nd}_]*)@1$/u.exec(key);
  if (
    !match ||
    match[2] === "_" ||
    KEYWORDS.has(match[2]!) ||
    OPCODE_NAMES.some((n, i) => i > 0 && n === match[2])
  )
    fail("invalid instruction key", key);
  return match[1]!;
}

export function instructionPolicy(names?: readonly string[]): ReadonlySet<string> | undefined {
  if (!names) return undefined;
  for (const name of names) instructionOwner(name);
  return new Set(names);
}

export async function instructionPlans(
  registry: TypeRegistry,
  raw: JsonValue | undefined,
): Promise<InstructionPlan[]> {
  const plans: InstructionPlan[] = [];
  const items = array(raw, registry.module);
  for (const item of items) {
    const c = schemaObject(item, registry.module, WIRE_FIELDS.InstructionContract);
    const key = string(c.key, registry.module);
    instructionOwner(key);
    const invalid = (): never => fail("invalid instruction contract", key);
    if (plans.length && compareNames(plans.at(-1)!.key, key) >= 0) invalid();
    const inputs = array(c.inputs, key),
      outputs = array(c.outputs, key);
    const plan: InstructionPlan = {
      id: 0,
      key,
      fingerprint: string(c.fingerprint, key),
      inputs: [],
      outputs: [],
    };
    // Encode logical types in declaration order. Node IDs and physical offsets are local to the backend.
    let buf = "",
      work = 0;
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
      if (!t || d > registry.nodeCount || ++work > 100000 || buf.length > 67108864)
        return invalid();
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
          if (n.length < 0) invalid();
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
    text(key);
    num(inputs.length);
    num(outputs.length);
    for (const [refs, types] of [
      [inputs, plan.inputs],
      [outputs, plan.outputs],
    ] as const) {
      for (const value of refs) {
        const type = registry.runtime(parseTypeRef(value, key));
        encode(type.ref, 0);
        types.push(type);
      }
    }
    if ((await sha256Hex(utf8.encode(buf))) !== plan.fingerprint) invalid();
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
  const ordered = [...definitions.values()].sort((a, b) => compareNames(a.key, b.key));
  ordered.forEach((p, i) => {
    p.id = i;
  });
  for (const plans of tables.values())
    for (const p of plans) {
      const definition = definitions.get(p.key);
      if (!definition || definition.fingerprint !== p.fingerprint)
        fail("conflicting instruction contract", p.key);
      p.id = definition.id;
    }
  return ordered;
}
