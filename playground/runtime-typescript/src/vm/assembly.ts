import { COMPUTE_EXTENSIONS, OPCODE_NAMES } from "./contract.generated";
import { computeImplementations } from "./compute";
import { compareNames } from "./instruction-contract";
import { fail } from "./json";
import type { PreparedFunction, PreparedModule } from "./program";

const bits = new Map<string, bigint>(
  Array.from(
    COMPUTE_EXTENSIONS.keys(),
    (opcode, index) => [OPCODE_NAMES[opcode]!, 1n << BigInt(index)] as const,
  ),
);
const localBase = 0x80000000;

export function operationSet(
  names: readonly unknown[],
  path: string,
  local: ReadonlyMap<string, bigint>,
): bigint {
  let mask = 0n;
  let previous = "";
  for (const name of names) {
    if (typeof name !== "string" || compareNames(name, previous) <= 0)
      fail("invalid operation set", path);
    previous = name;
    const bit = bits.get(name) ?? local.get(name);
    if (bit === undefined) fail("unknown optional operation", path);
    mask |= bit;
  }
  return mask;
}

export function supportedOperations(names?: readonly string[]): bigint {
  let supported = 0n;
  for (const opcode of computeImplementations.keys()) {
    const name = OPCODE_NAMES[opcode]!;
    if (!names || names.includes(name)) supported |= bits.get(name) ?? 0n;
  }
  return supported;
}

interface State {
  known: bigint;
  predicates: Map<number, readonly [bigint, bigint]>;
}

export function verifyAssembly(modules: ReadonlyMap<string, PreparedModule>): void {
  for (const module of modules.values()) {
    for (const node of module.registry.typeNodes()) {
      for (const method of node.methods) {
        const fn = modules
          .get(method.module_path || module.path)
          ?.functions.get(method.function_id);
        if (fn?.requiredOps) fail("method requires optional operations", method.name);
      }
    }
    for (const fn of module.functions.values()) verifyFunction(fn);
  }
}

function verifyFunction(fn: PreparedFunction): void {
  const demands = new Map<number, bigint>();
  const escaped = new Set([...fn.cellLocals].map((index) => localBase + index));
  if (fn.id === "fn.init" && fn.requiredOps)
    fail("initializer requires optional operations", fn.id);
  for (const [pc, inst] of fn.instructions.entries()) {
    if (
      inst.callTarget?.requiredOps &&
      inst.name !== "call_direct" &&
      inst.name !== "tail_call_direct"
    )
      fail("guarded function reference", fn.id);
    if (
      inst.name === "load_export" &&
      inst.exported?.kind === "function" &&
      inst.exportModule?.functions.get(inst.exported.id)?.requiredOps
    )
      fail("guarded function export", fn.id);
    const needs = inst.callTarget?.requiredOps || inst.extension?.bit || bits.get(inst.name);
    if (needs) demands.set(pc, needs);
    const dispatch = inst.typeDispatch;
    for (const index of [
      dispatch?.defaultBinding,
      ...(dispatch?.cases.map((c) => c.binding) ?? []),
      inst.selectIndex,
      ...(inst.selectCases?.flatMap((c) => [c.value, c.ok]) ?? []),
    ]) {
      if (index !== undefined) escaped.add(localBase + index);
    }
  }
  if (!demands.size) return;
  const states = new Map<number, State>();
  const pending = new Set<number>();
  const queue: number[] = [];
  let work = 0;
  const merge = (pc: number, known: bigint, predicates: State["predicates"]): void => {
    if (pc >= fn.instructions.length) return;
    const prev = states.get(pc);
    let changed = !prev;
    if (!prev) states.set(pc, { known, predicates: new Map(predicates) });
    else {
      known &= prev.known;
      changed = prev.known !== known;
      prev.known = known;
      for (const [key, [yes, no]] of prev.predicates) {
        const other = predicates.get(key);
        const y = yes & (other?.[0] ?? 0n),
          n = no & (other?.[1] ?? 0n);
        if (y === yes && n === no) continue;
        changed = true;
        if (y || n) prev.predicates.set(key, [y, n]);
        else prev.predicates.delete(key);
      }
    }
    if (changed && !pending.has(pc)) {
      pending.add(pc);
      queue.push(pc);
    }
  };
  merge(0, fn.requiredOps, new Map());
  while (queue.length) {
    const pc = queue.pop()!;
    pending.delete(pc);
    const { known, predicates } = states.get(pc)!;
    work += 1 + predicates.size;
    if (work > 1048576 + fn.instructions.length * 64)
      fail("capability verification work limit", fn.id, "load_limit");
    if ((demands.get(pc) ?? 0n) & ~known)
      fail("unguarded optional operation", fn.id + ".instructions[" + pc + "]");
    const inst = fn.instructions[pc]!,
      facts = new Map(predicates);
    const input = inst.operands.inputs[0];
    const source =
      input && input[0] !== 1 ? facts.get(input[1] + (input[0] === 2 ? localBase : 0)) : undefined;
    let produced: readonly [bigint, bigint] | undefined;
    if (inst.name === "has_ops") produced = [inst.queryOps!, 0n];
    if (inst.name === "unary" && inst.descriptor?.operator === "!" && source)
      produced = [source[1], source[0]];
    const local = localBase + (inst.local ?? 0);
    if (inst.name === "load_local") produced = facts.get(local);
    if (inst.name === "store_local") {
      facts.delete(local);
      if (source && !escaped.has(local)) facts.set(local, source);
    }
    for (const slot of inst.operands.releaseBefore) facts.delete(slot);
    for (const slot of inst.operands.outputs) {
      facts.delete(slot);
      if (produced && !escaped.has(slot)) facts.set(slot, produced);
    }
    for (const slot of inst.operands.release) facts.delete(slot);
    if (inst.valueSwitch) {
      merge(inst.valueSwitch.fallback, known, facts);
      for (const target of inst.valueSwitch.targets) merge(target, known, facts);
    } else if (inst.typeDispatch) {
      merge(inst.typeDispatch.defaultTarget, known, facts);
      for (const arm of inst.typeDispatch.cases) merge(arm.target, known, facts);
    } else if (inst.name === "jump") merge(inst.target!, known, facts);
    else if (inst.name === "jump_if") {
      merge(inst.target!, known | (source?.[inst.negate ? 1 : 0] ?? 0n), facts);
      merge(pc + 1, known | (source?.[inst.negate ? 0 : 1] ?? 0n), facts);
    } else if (!["panic", "return", "tail_call_direct"].includes(inst.name))
      merge(pc + 1, known, facts);
  }
}
