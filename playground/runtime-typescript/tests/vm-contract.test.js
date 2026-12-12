import { CONTRACT, Kind, Opcode, PrimitiveKind, ReflectOp } from "../src/vm/contract.generated";
import assert from "node:assert/strict";
import { test } from "vitest";
import { UNLIMITED_STEPS } from "../src/runtime/client";
import { VirtualMachine } from "../src/vm/vm";
import { computeImplementations } from "../src/vm/compute";
import {
  allRuntimeVectors,
  mutableImage,
  runtimeVector,
  sealImage,
} from "./support/runtime-vectors.js";
import { executeVM, initializeVM } from "./support/vm.js";

const opcodeOf = (instruction) => instruction[0] & 0xffff;

test("fixed programs preserve globals and reject patch transitions atomically", async () => {
  for (const name of ["typed_places", "optimization_calls"]) {
    const vector = runtimeVector(name, 2);
    const image = mutableImage(vector.bytes);
    image.code_mode = 0;
    for (const profile of [false, true]) {
      const vm = await VirtualMachine.create(sealImage(structuredClone(image)), { profile });
      try {
        initializeVM(vm);
        assert.equal(executeVM(vm, vm.start("default", [])).roots[0].data.Integer, 42n);
        const generation = vm.stats().generation;
        await assert.rejects(vm.patch(vector.bytes), (error) => error.code === "code_mode");
        assert.equal(vm.stats().generation, generation);
      } finally {
        vm.close();
        vm.pump(1);
        assert.equal(vm.stats().occupiedBytes, 0n);
      }
    }
  }
});

test("guarded kernels fall back when backend implementations are absent", async () => {
  const original = new Map(computeImplementations);
  const expected = [17n, 2n, 66n, 41n];
  try {
    for (let mask = 0; mask < 4; mask++) {
      computeImplementations.clear();
      for (const [index, [opcode, implementation]] of [...original].entries())
        if (mask & (1 << index)) computeImplementations.set(opcode, implementation);
      for (const level of [0, 2]) {
        for (const allowed of [undefined, []]) {
          const vm = await VirtualMachine.create(
            runtimeVector("stdlib_asm_dispatch", level).bytes,
            allowed ? { load: { supportedExtensions: allowed } } : {},
          );
          try {
            initializeVM(vm);
            assert.equal(
              executeVM(vm, vm.start("default", [])).roots[0].data.Integer,
              expected[allowed ? 0 : mask],
            );
            await vm.patch(runtimeVector("stdlib_asm_dispatch", level === 0 ? 2 : 0).bytes);
            assert.equal(
              executeVM(vm, vm.start("default", [])).roots[0].data.Integer,
              expected[allowed ? 0 : mask],
            );
          } finally {
            vm.close();
            vm.pump(1);
          }
        }
      }
    }
  } finally {
    computeImplementations.clear();
    for (const [opcode, implementation] of original)
      computeImplementations.set(opcode, implementation);
  }
});

test("package hashes bind canonical base64 JSON bytes", async () => {
  const source = new TextDecoder().decode(runtimeVector("arithmetic", 0).bytes);
  const escaped = source.replace(
    /("artifact"\s*:\s*")([A-Za-z0-9+/])/,
    (_, prefix, char) => `${prefix}\\u${char.charCodeAt(0).toString(16).padStart(4, "0")}`,
  );
  assert.notEqual(escaped, source);
  await assert.rejects(async () => {
    const vm = await VirtualMachine.create(new TextEncoder().encode(escaped), {});
    vm.close();
    vm.pump(1);
  }, /canonical.*package|package.*base64|base64.*package/);
});

test("manifest module order follows UTF-8 bytes across Unicode planes", async () => {
  const image = mutableImage(runtimeVector("arithmetic", 0).bytes);
  for (const path of ["example/\u{10000}", "example/\ue000"]) {
    const archive = structuredClone(image.packages[image.root]);
    archive.artifact.module.path = path;
    image.packages[path] = archive;
  }
  const vm = await VirtualMachine.create(sealImage(image), {});
  initializeVM(vm);
  vm.close();
  vm.pump(1);
  assert.equal(vm.stats().occupiedBytes, 0n);
});

test.each(allRuntimeVectors)("direct VM executes $name O$optimization", async (vector) => {
  const vm = await VirtualMachine.create(vector.bytes, {}).catch((error) => {
    throw new Error(`${error.path ?? "image"}: ${error.message}`, { cause: error });
  });
  initializeVM(vm, `${vector.name} O${vector.optimization}`);
  const execution = vm.start("default", []);
  let state;
  for (let count = 0; count < 100_000; count++) {
    state = vm.pump(4096);
    if (state.executions.find((item) => item.id === execution)?.settled) break;
    assert.equal(vm.actions().length, 0, `${vector.name} O${vector.optimization}: host action`);
    if (!state.running && state.delay !== undefined && state.delay > 0)
      await new Promise((resolve) => setTimeout(resolve, Math.min(state.delay, 10)));
  }
  let result;
  try {
    result = vm.result(execution);
  } catch (error) {
    throw new Error(`${vector.name} O${vector.optimization}: execution failed`, { cause: error });
  }
  assert.equal(
    result.roots[0].data.Integer,
    BigInt(vector.result_integer),
    `${vector.name} O${vector.optimization}`,
  );
  vm.release(execution);
  vm.close();
  vm.pump(1);
  assert.equal(vm.stats().occupiedBytes, 0n, `${vector.name} O${vector.optimization}: release`);
});

test("a weakened assembly guard cannot authorize its original target", async () => {
  const image = mutableImage(runtimeVector("stdlib_asm_dispatch", 0).bytes);
  const main = image.packages[image.root].artifact.functions.find((f) => f.id === "fn.Main");
  const guard = main.code.descriptors.opset.find(
    (s) => s.ops?.includes("sha256_compress") && s.ops.includes("find_byte"),
  );
  guard.ops = ["sha256_compress"];
  await assert.rejects(
    VirtualMachine.create(sealImage(image), { load: { supportedExtensions: [] } }),
    /unguarded optional operation/,
  );
});

test("stepping out of an inlined kernel restores its caller's source and locals", async (t) => {
  const vector = runtimeVector("stdlib_asm_dispatch", 1);
  const vm = await VirtualMachine.create(vector.bytes, { symbols: vector.symbols() });
  t.onTestFinished(() => {
    vm.close();
    vm.pump(1);
  });
  initializeVM(vm);
  const path = "main.mgo";
  vm.debugOpen({ [path]: { module: "runtime/oracle", path, text: "" } }, "default");
  vm.debugRequest("setBreakpoints", { source: { path }, breakpoints: [{ line: 6 }] });
  vm.debugRequest("configurationDone", {});
  const namesAtStop = (name, line) => {
    vm.pump(4096);
    const stop = vm.debugEvents().find((event) => event.event === "stopped");
    assert.ok(stop);
    const thread = { threadId: stop.body.threadId };
    const [frame] = vm.debugRequest("stackTrace", thread).stackFrames;
    assert.equal(frame.name, name);
    assert.equal(frame.line, line);
    assert.equal(frame.source.path, path);
    const [scope] = vm.debugRequest("scopes", { frameId: frame.id }).scopes;
    const { variables } = vm.debugRequest("variables", {
      variablesReference: scope.variablesReference,
    });
    return { thread, names: variables.map((v) => v.name).sort() };
  };
  const inner = namesAtStop("fn.firstWord", 6);
  assert.deepEqual(inner.names, ["data", "digest", "state"]);
  vm.debugRequest("setBreakpoints", { source: { path }, breakpoints: [] });
  vm.debugRequest("stepOut", inner.thread);
  const outer = namesAtStop("fn.locate", 11);
  assert.deepEqual(outer.names, ["data", "key", "offset", "state"]);
});

test("closing during root initialization releases managed memory", async () => {
  const vm = await VirtualMachine.create(runtimeVector("imported_type").bytes, {});
  assert.equal(vm.pump(0).ready, false);
  vm.close();
  for (let count = 0; count < 100 && vm.stats().state !== "Closed"; count++) vm.pump(4096);
  assert.equal(vm.stats().state, "Closed");
  assert.equal(vm.stats().occupiedBytes, 0n);
});

test.each([1, 511, 512, 513])("pump(%i) preserves the exact bytecode budget", async (budget) => {
  const vm = await VirtualMachine.create(runtimeVector("parallel_cpu", 2).bytes, {});
  initializeVM(vm, `budget ${budget}`);
  const execution = vm.start("default", []);
  const before = vm.stats().steps;
  const state = vm.pump(budget);
  assert.equal(vm.stats().steps - before, BigInt(budget));
  assert.equal(state.executions.find((item) => item.id === execution)?.settled, false);
  vm.cancel(execution);
  vm.release(execution);
  vm.close();
  vm.pump(1);
  assert.equal(vm.stats().occupiedBytes, 0n);
});

test("early returns use the same fuel for scalar runs, single steps and exact budgets", async () => {
  const vector = runtimeVector("compare_branches");
  let expectedSteps;
  for (const [profile, budget, exact] of [
    [true, 4096, false],
    [false, 4096, false],
    [false, 1, true],
    [true, 4096, true],
  ]) {
    const vm = await VirtualMachine.create(vector.bytes, {
      profile,
      limits: exact ? { maxSteps: expectedSteps } : {},
    });
    initializeVM(vm);
    const id = vm.start("default", []);
    for (let count = 0; count < 1_000; count++) {
      if (!vm.pump(budget).running) break;
    }
    assert.equal(vm.result(id).roots[0].data.Integer, BigInt(vector.result_integer));
    expectedSteps ??= vm.stats().steps;
    assert.equal(vm.stats().steps, expectedSteps);
    vm.release(id);
    vm.close();
    vm.pump(1);
  }
});

test("large u32 instruction costs preserve a partial polling budget", async () => {
  const image = mutableImage(runtimeVector("arithmetic", 0).bytes);
  const fn = image.packages[image.root].artifact.functions.find((item) => item.id === "fn.Main");
  const integer = fn.signature.results[0];
  fn.locals = [];
  fn.code = {
    types: [integer, integer],
    instructions: [
      [Opcode.zero, 0, 0, 1],
      [Opcode.zero, 0, 1, 0x80000000],
      [Opcode.return, 0, 2, 1],
    ],
    descriptors: { type: [{ type: integer }], return: [{ result_count: 1 }] },
    operands: [{ outputs: [0] }, { outputs: [1], release: [0] }, { inputs: [[0, 1]] }],
  };
  for (const profile of [false, true]) {
    const vm = await VirtualMachine.create(sealImage(image), { profile });
    try {
      initializeVM(vm);
      const id = vm.start("default", []);
      const before = vm.stats().steps;
      const state = vm.pump(64);
      assert.equal(vm.stats().steps - before, 64n);
      assert.equal(state.executions.find((item) => item.id === id)?.settled, false);
      vm.cancel(id);
      vm.release(id);
    } finally {
      vm.close();
      vm.pump(1);
      assert.equal(vm.stats().occupiedBytes, 0n);
    }
  }
});

test("mixed polling and relocation preserve prepared values and frame reuse", async () => {
  const pattern = [1, 63, 2, 64, 5, 65, 17];
  let expected;
  for (const profile of [false, true]) {
    const vm = await VirtualMachine.create(runtimeVector("typed_places", 2).bytes, { profile });
    vm.guestMemory.managedHeap.poisonCollected = true;
    try {
      initializeVM(vm);
      for (let round = 0; round < 2; round++) {
        const before = vm.stats().steps;
        const id = vm.start("default", []);
        for (let iteration = 0; ; iteration++) {
          const quantum = pattern[iteration % pattern.length];
          const previous = vm.stats().steps;
          if (iteration % 7 === 0) vm.collectHeap(iteration % 2 === 0);
          const state = vm.pump(quantum);
          assert.ok(vm.stats().steps - previous <= BigInt(quantum));
          if (state.executions.find((item) => item.id === id)?.settled) break;
          assert.ok(state.running, "execution must make progress");
        }
        assert.equal(vm.result(id).roots[0].data.Integer, 42n);
        const steps = vm.stats().steps - before;
        expected ??= steps;
        assert.equal(steps, expected);
        vm.release(id);
      }
    } finally {
      vm.close();
      vm.pump(1);
      assert.equal(vm.stats().occupiedBytes, 0n);
    }
  }
});

test("execution image decoder enforces the current object schema", async () => {
  const source = new TextDecoder().decode(runtimeVector("arithmetic").bytes);
  for (const [name, input, pattern] of [
    ["duplicate", source.replace("{", '{"format":"duplicate",'), /duplicate object key format/],
    ["case", source.replace('"format"', '"Format"'), /unknown field Format/],
    ["unknown", source.replace("{", '{"unknown":true,'), /unknown field unknown/],
    ["null", source.replace(/"version":[0-9]+/, '"version":null'), /expected integer/],
  ]) {
    await assert.rejects(VirtualMachine.create(new TextEncoder().encode(input), {}), pattern, name);
  }
});

test("reflect map lookup boxes the element zero for a missing key", async () => {
  const image = mutableImage(runtimeVector("arithmetic").bytes);
  const artifact = image.packages[image.root].artifact;
  const fn = artifact.functions.find((item) => item.id === "fn.Main");
  const int = fn.signature.results[0];
  const any = { kind: Kind.Any, named: int.named };
  const map = { kind: Kind.Map, node: "map.int.int", named: int.named };
  const bool = { ...int, primitive: PrimitiveKind.PrimitiveBool };
  artifact.type_table.nodes.push({ id: map.node, kind: Kind.Map, key: int, elem: int });
  fn.code = {
    types: [map, any, any, any, bool, int],
    instructions: [
      [Opcode.zero, 0, 0],
      [Opcode.convert, 1, 1],
      [Opcode.convert, 1, 2],
      [Opcode.reflect, 0, 3],
      [Opcode.type_assert, 2, 4],
      [Opcode.return, 0, 5],
    ],
    descriptors: {
      type: [{ type: map }, { type: any }, { type: int }],
      reflect: [{ op: ReflectOp.map_lookup }],
      return: [{ result_count: 1 }],
    },
    operands: [
      { outputs: [0] },
      { inputs: [[0, 0]], outputs: [1] },
      { inputs: [[1, 0]], outputs: [2] },
      {
        inputs: [
          [0, 1],
          [0, 2],
        ],
        outputs: [3, 4],
      },
      { inputs: [[0, 3]], outputs: [5] },
      { inputs: [[0, 5]] },
    ],
  };
  const vm = await VirtualMachine.create(sealImage(image), {});
  initializeVM(vm);
  assert.equal(executeVM(vm, vm.start("default", [])).roots[0].data.Integer, 0n);
  vm.close();
});

test("typed min/max validates direction, arity and homogeneous ordered operands", async () => {
  const source = mutableImage(runtimeVector("arithmetic").bytes);
  for (const [name, left, right, output, operator, count, valid] of [
    ["integer", 3, 3, 3, "min", 2, true],
    ["direction", 3, 3, 3, "sum", 2, false],
    ["empty", 3, 3, 3, "min", 0, false],
    ["arity", 3, 3, 3, "min", 3, false],
    ["boolean", 1, 1, 1, "min", 2, false],
    ["complex", 16, 16, 16, "min", 2, false],
    ["input type", 3, 15, 3, "min", 2, false],
    ["output type", 3, 3, 15, "min", 2, false],
  ]) {
    const image = structuredClone(source);
    const artifact = Object.values(image.packages)[0].artifact;
    const fn = artifact.functions.find((item) => item.id === "fn.Main");
    const type = (primitive) => ({ kind: 3, primitive, named: { module_path: "", decl_id: "" } });
    fn.code = {
      types: [type(left), type(right), type(output)],
      instructions: [
        [Opcode.zero, 0, 0],
        [Opcode.zero, 1, 1],
        [Opcode.min_max, 0, 2],
        [Opcode.return, 0, 3],
      ],
      descriptors: {
        type: [{ type: type(left) }, { type: type(right) }],
        minmax: [{ type: type(left), operator, arg_count: count }],
        return: [{ result_count: 1 }],
      },
      operands: [
        { outputs: [0] },
        { outputs: [1] },
        {
          inputs: [
            [0, 0],
            [0, 1],
          ],
          outputs: [2],
        },
        { inputs: [[0, 2]] },
      ],
    };
    if (valid) {
      const vm = await VirtualMachine.create(sealImage(image), {});
      initializeVM(vm, name);
      assert.equal(executeVM(vm, vm.start("default", [])).roots[0].data.Integer, 0n);
      vm.close();
      vm.pump(1);
    } else {
      await assert.rejects(
        VirtualMachine.create(sealImage(image), {}),
        { code: "invalid_operand" },
        name,
      );
    }
  }
});

test("program loading rejects statically invalid scalar operators", async () => {
  const image = mutableImage(runtimeVector("arithmetic").bytes);
  const artifact = Object.values(image.packages)[0].artifact;
  const fn = artifact.functions.find((item) => item.id === "fn.Main");
  const bool = { kind: 3, primitive: 1, named: { module_path: "", decl_id: "" } };
  fn.signature = { results: [bool] };
  fn.locals = [
    { id: "local.left", type: bool },
    { id: "local.right", type: bool },
  ];
  fn.code = {
    instructions: [
      [Opcode.zero, 0, 0],
      [Opcode.zero, 0, 1],
      [Opcode.binary, 0, 2],
      [Opcode.return, 0, 3],
    ],
    descriptors: {
      type: [{ type: bool }],
      operator: [{ operator: "+" }],
      return: [{ result_count: 1 }],
    },
    operands: [
      { outputs: [0x80000000] },
      { outputs: [0x80000001] },
      {
        inputs: [
          [2, 0],
          [2, 1],
        ],
        outputs: [0x80000000],
      },
      { inputs: [[2, 0]] },
    ],
  };
  await assert.rejects(
    VirtualMachine.create(sealImage(image), {}),
    /operand types do not support operator/,
  );
});

test("map iteration publishes direct key/value locals with an ordinary ok slot", async () => {
  const vector = runtimeVector("map_range");
  const image = mutableImage(vector.bytes);
  const artifact = Object.values(image.packages)[0].artifact;
  const main = artifact.functions.find((candidate) => candidate.id === "fn.Main");
  const next = main.code.instructions.find(
    (instruction) => opcodeOf(instruction) === Opcode.map_iter_next,
  );
  assert.ok(next, "map_iter_next instruction");
  const operands = main.code.operands[next[2]];
  assert.equal(operands.outputs.length, 3);
  assert.ok(operands.outputs[0] >= 0x80000000);
  assert.ok(operands.outputs[1] >= 0x80000000);
  assert.ok(operands.outputs[2] < 0x80000000);

  const vm = await VirtualMachine.create(vector.bytes, {});
  initializeVM(vm, "mixed map iterator outputs");
  assert.equal(executeVM(vm, vm.start("default", [])).roots[0].data.Integer, 35n);
  vm.close();
});

test("reused local storage clears a slice before len observes it", async () => {
  const image = mutableImage(runtimeVector("slice_copy").bytes);
  const artifact = Object.values(image.packages)[0].artifact;
  const main = artifact.functions.find((candidate) => candidate.id === "fn.Main");
  const slice = main.locals.find((local) => local.type.kind === 5).type;
  const integer = { kind: 3, primitive: 3, named: { module_path: "", decl_id: "" } };
  main.signature = { results: [integer] };
  main.locals = [{ id: "local.slice", type: slice }];
  artifact.constants = [{ id: "one", type: integer, value: 1 }];
  main.code = {
    types: [integer, slice, slice, integer],
    descriptors: {
      makeslice: [{ has_capacity: true, type: slice }],
      type: [{ type: slice }, { type: integer }],
      local: [{ local: "local.slice" }],
      return: [{ result_count: 1 }],
    },
    instructions: [
      [Opcode.convert, 1, 0],
      [Opcode.make_slice, 0, 1],
      [Opcode.store_local, 0, 2],
      [Opcode.zero, 0, 3],
      [Opcode.store_local, 0, 4],
      [Opcode.len, 0, 5],
      [Opcode.return, 0, 6],
    ],
    operands: [
      { inputs: [[1, 0]], outputs: [0] },
      {
        inputs: [
          [0, 0],
          [0, 0],
        ],
        outputs: [1],
      },
      { inputs: [[0, 1]] },
      { outputs: [2] },
      { inputs: [[0, 2]] },
      { inputs: [[2, 0]], outputs: [3] },
      { inputs: [[0, 3]] },
    ],
  };
  const vm = await VirtualMachine.create(sealImage(image), {});
  initializeVM(vm, "reused nil slice");
  const result = executeVM(vm, vm.start("default", [])).roots[0].data.Integer;
  assert.equal(result, 0n);
  vm.close();
  vm.pump(1);
});

test("direct outputs require private locals while ordinary declarations can be rebound", async () => {
  for (const [name, optimization, functionID, localID, opcode] of [
    ["direct_call_results", 0, "fn.deferred", "local.value", Opcode.call_direct],
    ["direct_call_results", 0, "fn.deferred", "local.result", Opcode.call_direct],
    ["slot_locals", 2, "fn.pointers", "local.x", Opcode.binary],
  ]) {
    const image = mutableImage(runtimeVector(name, optimization).bytes);
    const artifact = Object.values(image.packages)[0].artifact;
    const fn = artifact.functions.find((candidate) => candidate.id === functionID);
    const local = fn.locals.findIndex((candidate) => candidate.id === localID);
    assert.ok(local >= 0);
    const producer = fn.code.instructions.find((instruction) => opcodeOf(instruction) === opcode);
    assert.ok(producer, `${name}: scalar producer`);
    fn.code.operands[producer[2]].outputs = [0x80000000 + local];
    await assert.rejects(
      VirtualMachine.create(sealImage(image), {}),
      /direct local output requires private local storage/,
      name,
    );
  }

  const inputImage = mutableImage(runtimeVector("direct_call_results", 0).bytes);
  const inputArtifact = Object.values(inputImage.packages)[0].artifact;
  const inputFunction = inputArtifact.functions.find((candidate) => candidate.id === "fn.deferred");
  const resultIndex = inputFunction.locals.findIndex(
    (candidate) => candidate.id === "local.result",
  );
  assert.ok(resultIndex >= 0);
  inputFunction.code.operands[1].inputs[0] = [2, resultIndex];
  await assert.rejects(
    VirtualMachine.create(sealImage(inputImage), {}),
    /direct local input requires private local storage/,
    "named result locals remain cells for direct inputs",
  );

  const vector = runtimeVector("direct_call_results");
  const vm = await VirtualMachine.create(vector.bytes, {});
  initializeVM(vm, "private local rebinding");
  const execution = vm.start("default", []);
  assert.equal(executeVM(vm, execution).roots[0].data.Integer, BigInt(vector.result_integer));
  vm.release(execution);
  vm.close();
});

test("direct calls in a running call tree use its captured revision", async () => {
  const vector = runtimeVector("direct_call_results", 0);
  const image = mutableImage(vector.bytes);
  const artifact = Object.values(image.packages)[0].artifact;
  const add = artifact.functions.find((fn) => fn.id === "fn.add");
  const original = sealImage(image);
  const binary = add.code.instructions.find(
    (instruction) => opcodeOf(instruction) === Opcode.binary,
  );
  const constant = add.code.operands[binary[2]].inputs.find(([kind]) => kind === 1)[1];
  artifact.constants[constant].value += 10;
  const replacement = sealImage(image);

  const probe = await VirtualMachine.create(replacement, {});
  initializeVM(probe, "direct call replacement");
  const expected = executeVM(probe, probe.start("default", [])).roots[0].data.Integer;
  probe.close();

  const vm = await VirtualMachine.create(original, {});
  initializeVM(vm, "direct call original");
  const execution = vm.start("default", []);
  let waiting;
  for (let count = 0; count < 100 && !waiting; count++) {
    vm.pump(1);
    waiting = [...vm.tasks.values()].some((task) => {
      const frame = task.frames.at(-1);
      return (
        frame?.fn.id === "fn.normal" && frame.fn.instructions[frame.pc]?.name === "call_direct"
      );
    });
  }
  assert.ok(waiting, "pause the old caller before its direct local result call");
  await vm.patch(replacement);
  assert.equal(executeVM(vm, execution).roots[0].data.Integer, BigInt(vector.result_integer));
  const next = vm.start("default", []);
  assert.equal(executeVM(vm, next).roots[0].data.Integer, expected);
  vm.release(execution);
  vm.release(next);
  vm.close();
});

test("cached interface calls retain the active revision across a patch", async (t) => {
  const vector = runtimeVector("interface_value", 0);
  const image = mutableImage(vector.bytes);
  const artifact = Object.values(image.packages)[0].artifact;
  const method = artifact.functions.find((fn) => fn.id === "method.Counter.Read");
  const integer = method.signature.results[0];
  artifact.constants.push({ id: "patch.answer", type: integer, value: 84 });
  method.code = {
    types: [integer],
    instructions: [
      [Opcode.convert, 0, 0],
      [Opcode.return, 0, 1],
    ],
    descriptors: { type: [{ type: integer }], return: [{ result_count: 1 }] },
    operands: [
      { inputs: [[1, artifact.constants.length - 1]], outputs: [0] },
      { inputs: [[0, 0]], release: [0] },
    ],
  };
  const vm = await VirtualMachine.create(vector.bytes, {});
  t.onTestFinished(() => {
    vm.close();
    vm.pump(1);
  });
  initializeVM(vm);
  const warm = vm.start("default", []);
  assert.equal(executeVM(vm, warm).roots[0].data.Integer, 42n);
  vm.release(warm);
  const active = vm.start("default", []);
  let waiting = false;
  for (let count = 0; count < 10 && !waiting; count++) {
    vm.pump(1);
    waiting = [...vm.tasks.values()].some((task) => {
      const frame = task.frames.at(-1);
      return frame?.fn.instructions[frame.pc]?.name === "call_interface";
    });
  }
  assert.ok(waiting, "pause the active caller before its cached interface call");
  await vm.patch(sealImage(image));
  assert.equal(executeVM(vm, active).roots[0].data.Integer, 42n);
  vm.release(active);
  const next = vm.start("default", []);
  assert.equal(executeVM(vm, next).roots[0].data.Integer, 84n);
  vm.release(next);
});

test("exported function values bind the caller's revision", async (t) => {
  const image = mutableImage(runtimeVector("direct_call_results", 0).bytes);
  const original = image.packages[image.root].artifact;
  const integer = { kind: Kind.Primitive, primitive: PrimitiveKind.PrimitiveInt };
  const callback = { kind: Kind.Function, node: "callback" };
  const artifact = {
    format: original.format,
    version: original.version,
    opcode_set: original.opcode_set,
    module: original.module,
    type_table: {
      nodes: [{ id: "callback", kind: Kind.Function, signature: { results: [integer] } }],
    },
    constants: [{ id: "answer", type: integer, value: 20 }],
    globals: [{ id: "saved", type: integer }],
    exports: [{ kind: "function", name: "Value", id: "fn.Value" }],
    functions: [
      {
        id: "fn.Main",
        signature: { results: [integer] },
        code: {
          types: [integer, callback, integer],
          instructions: [
            [Opcode.convert, 0, 0],
            [Opcode.store_global, 0, 1],
            [Opcode.load_export, 0, 2],
            [Opcode.call_value, 0, 3],
            [Opcode.return, 0, 4],
          ],
          descriptors: {
            type: [{ type: integer }],
            global: [{ global: "saved" }],
            export: [{ module_path: image.root, export: "Value" }],
            call: [{ arg_count: 0, result_count: 1 }],
            return: [{ result_count: 1 }],
          },
          operands: [
            { inputs: [[1, 0]], outputs: [0] },
            { inputs: [[0, 0]], release: [0] },
            { outputs: [1] },
            { inputs: [[0, 1]], outputs: [2], release: [1] },
            { inputs: [[0, 2]], release: [2] },
          ],
        },
      },
      {
        id: "fn.Value",
        signature: { results: [integer] },
        code: {
          types: [integer],
          instructions: [
            [Opcode.load_global, 0, 0],
            [Opcode.return, 0, 1],
          ],
          descriptors: { global: [{ global: "saved" }], return: [{ result_count: 1 }] },
          operands: [{ outputs: [0] }, { inputs: [[0, 0]], release: [0] }],
        },
      },
    ],
  };
  image.packages[image.root].artifact = artifact;
  const before = sealImage(image);
  artifact.constants[0].value = 42;
  artifact.globals[0].id = "other";
  for (const fn of artifact.functions) fn.code.descriptors.global[0].global = "other";
  const after = sealImage(image);
  for (const prefix of [2, 3]) {
    const vm = await VirtualMachine.create(before, {});
    t.onTestFinished(() => {
      vm.close();
      vm.pump(1);
    });
    initializeVM(vm);
    const active = vm.start("default", []);
    vm.pump(prefix);
    await vm.patch(after);
    assert.equal(executeVM(vm, active).roots[0].data.Integer, 20n);
    vm.release(active);
    const next = vm.start("default", []);
    assert.equal(executeVM(vm, next).roots[0].data.Integer, 42n);
    vm.release(next);
  }
});

test("hot patch keeps active frames on their revision and routes new calls to the new revision", async () => {
  const vector = runtimeVector("closure");
  const replacement = mutableImage(vector.bytes);
  const artifact = Object.values(replacement.packages)[0].artifact;
  const constant = artifact.constants.find((item) => typeof item.value === "number");
  assert.ok(constant);
  constant.value += 2;
  const replacementBytes = sealImage(replacement);

  const probe = await VirtualMachine.create(replacementBytes, {});
  initializeVM(probe, "replacement probe");
  const replacementResult = executeVM(probe, probe.start("default", [])).roots[0].data.Integer;
  probe.close();
  assert.notEqual(replacementResult, BigInt(vector.result_integer));

  const vm = await VirtualMachine.create(vector.bytes, { profile: true });
  initializeVM(vm, "original program");
  const oldExecution = vm.start("default", []);
  for (let count = 0; count < 10_000; count++) {
    vm.pump(1);
    if ((vm.stats().profile?.opcodes.make_closure ?? 0n) > 0n) break;
  }
  assert.ok((vm.stats().profile?.opcodes.make_closure ?? 0n) > 0n, "old closure was created");
  await vm.patch(replacementBytes);
  const newExecution = vm.start("default", []);
  assert.equal(executeVM(vm, oldExecution).roots[0].data.Integer, BigInt(vector.result_integer));
  assert.equal(executeVM(vm, newExecution).roots[0].data.Integer, replacementResult);
  vm.release(oldExecution);
  vm.release(newExecution);

  const extended = mutableImage(replacementBytes);
  const extendedArtifact = Object.values(extended.packages)[0].artifact;
  extendedArtifact.globals ??= [];
  extendedArtifact.globals.push({
    id: "global.breaking",
    type: { kind: 3, primitive: 3 },
  });
  await vm.patch(sealImage(extended));
  assert.equal(vm.stats().generation, 3n);
  vm.close();
});

test("profile counts avoid clock reads unless timing is explicitly enabled", async () => {
  const vector = runtimeVector("arithmetic");
  const originalNow = performance.now;
  let clock = 0;
  performance.now = () => {
    return ++clock;
  };
  try {
    const counted = await VirtualMachine.create(vector.bytes, { profile: true });
    initializeVM(counted, "count-only profile");
    executeVM(counted, counted.start("default", []));
    const countedStats = counted.stats();
    assert.equal(
      Object.values(countedStats.profile?.opcodes ?? {}).reduce((sum, count) => sum + count, 0n),
      countedStats.profile?.dispatches,
      "opcode profiling must count every dispatched instruction exactly once",
    );
    assert.equal(
      Object.values(countedStats.profile?.functions ?? {}).reduce(
        (sum, profile) => sum + profile.steps,
        0n,
      ),
      countedStats.steps,
      "function profiling must preserve total logical fuel",
    );
    assert.ok(
      Object.values(countedStats.profile?.functions ?? {}).every(({ nanos }) => nanos === 0n),
      "count-only profiling must not sample per-step time",
    );
    const snapshot = structuredClone(countedStats.profile);
    executeVM(counted, counted.start("default", []));
    assert.deepEqual(countedStats.profile, snapshot, "published profile is an owned snapshot");
    const [name, functionStats] = Object.entries(countedStats.profile.functions)[0];
    functionStats.steps = -1n;
    assert.ok(counted.stats().profile.functions[name].steps > 0n);
    counted.close();
    counted.pump(1);

    const timed = await VirtualMachine.create(vector.bytes, {
      profile: true,
      profileTiming: true,
    });
    initializeVM(timed, "timed profile");
    executeVM(timed, timed.start("default", []));
    assert.ok(
      Object.values(timed.stats().profile?.functions ?? {}).some(({ nanos }) => nanos > 0n),
      "timed profiling must sample the clock",
    );
    timed.close();
    timed.pump(1);
  } finally {
    performance.now = originalNow;
  }
});

test("step counter promotes after the safe Number range without losing exactness", async () => {
  const vm = await VirtualMachine.create(runtimeVector("arithmetic").bytes, {
    limits: { maxSteps: UNLIMITED_STEPS },
  });
  initializeVM(vm, "step counter promotion");
  const before = vm.stats().steps;
  const first = vm.start("default", []);
  executeVM(vm, first);
  const executionSteps = vm.stats().steps - before;
  vm.release(first);
  vm.steps = Number.MAX_SAFE_INTEGER - 1;
  vm.stepsOverflow = undefined;
  executeVM(vm, vm.start("default", []));
  assert.equal(vm.stats().steps, BigInt(Number.MAX_SAFE_INTEGER - 1) + executionSteps);
  vm.close();
  vm.pump(1);
});

test("number and bigint step budgets stop at the exact instruction boundary", async () => {
  for (const limit of [3, 3n, BigInt(Number.MAX_SAFE_INTEGER) + 1n]) {
    const vm = await VirtualMachine.create(runtimeVector("arithmetic").bytes, {
      limits: { maxSteps: limit },
    });
    initializeVM(vm, "exact step budget");
    vm.steps =
      typeof limit === "bigint" && limit > BigInt(Number.MAX_SAFE_INTEGER)
        ? Number.MAX_SAFE_INTEGER - 1
        : 0;
    const execution = vm.start("default", []);
    assert.throws(() => executeVM(vm, execution), { code: "step_limit" });
    assert.equal(vm.stats().steps, BigInt(limit));
    vm.pump(1);
    assert.equal(vm.stats().steps, BigInt(limit));
    vm.close();
    vm.pump(1);
  }
});

test("frame cache charges entry and scratch capacity against its bound", async () => {
  const vm = await VirtualMachine.create(runtimeVector("recursive_call").bytes, {
    limits: { maxFrameCacheBytes: 80 },
  });
  initializeVM(vm, "bounded frame cache");
  const canceled = vm.start("default", []);
  vm.pump(1);
  vm.cancel(canceled);
  for (
    let count = 0;
    count < 100 && !vm.pump(64).executions.find((item) => item.id === canceled)?.settled;
    count++
  ) {}
  vm.release(canceled);
  executeVM(vm, vm.start("default", []));
  assert.ok(vm.frameCacheBytes <= 80, "cached storage must stay within its configured bound");
  assert.ok(vm.frameCache.length <= 1, "a zero-local frame still consumes cache budget");
  for (const storage of vm.frameCache) {
    assert.equal(storage.locals.length, 0, "cached locals must not retain values");
    assert.ok(
      storage.slots.every((value) => value === undefined),
      "cached slots must be clear",
    );
  }
  vm.close();
  vm.pump(1);
  assert.equal(vm.stats().occupiedBytes, 0n, "closing a cached VM releases guest accounting");

  const active = await VirtualMachine.create(runtimeVector("recursive_call").bytes, {
    limits: { maxFrameCacheBytes: 80 },
  });
  initializeVM(active, "active frame cache close");
  active.start("default", []);
  active.pump(1);
  active.close();
  active.pump(1);
  assert.equal(active.frameCache.length, 0, "closing must prevent frame cache repopulation");
  assert.equal(active.frameCacheBytes, 0, "closing must release the frame cache budget");
});

test("debugger uses executable PCs for symbols and stack frames", async () => {
  const vector = runtimeVector("arithmetic");
  const image = mutableImage(vector.bytes);
  const modulePath = Object.keys(image.packages)[0];
  const artifact = image.packages[modulePath].artifact;
  const fn = artifact.functions.find((candidate) => candidate.id === "fn.Main");
  assert.ok(fn);
  const instructionPC = 0;
  const line = 73;
  const symbols = {
    format: CONTRACT.spec.symbols_format,
    version: CONTRACT.spec.symbols_version,
    program_hash: image.hash,
    packages: {
      [modulePath]: {
        files: [{ id: "source", path: "main.mgo" }],
        functions: [
          {
            id: fn.id,
            name: "Main",
            locations: [{ pc: instructionPC, points: [{ file: "source", line, column: 1 }] }],
          },
        ],
      },
    },
  };
  const vm = await VirtualMachine.create(vector.bytes, {
    symbols: new TextEncoder().encode(JSON.stringify(symbols)),
  });
  initializeVM(vm, "debug symbols");
  vm.debugOpen({ "main.mgo": { module: modulePath, path: "main.mgo", text: "" } }, "default");
  const configured = vm.debugRequest("setBreakpoints", {
    source: { path: "main.mgo" },
    breakpoints: [{ line }],
  });
  assert.deepEqual(configured.breakpoints, [
    { line, verified: true, source: { path: "main.mgo" } },
  ]);
  vm.debugRequest("configurationDone", {});

  let stopped;
  for (let count = 0; count < 32 && !stopped; count++) {
    vm.pump(1);
    stopped = vm.debugEvents().find((event) => event.event === "stopped");
  }
  assert.ok(stopped, "the breakpoint should stop before its instruction");
  const stack = vm.stack();
  assert.equal(stack.length, 1);
  assert.equal(
    stack[0].pc,
    BigInt(instructionPC),
    "stack PC must use the executable instruction PC",
  );
  assert.deepEqual(stack[0].locations, [{ file: "main.mgo", line: BigInt(line), column: 1n }]);

  const threadID = stopped.body.threadId;
  const trace = vm.debugRequest("stackTrace", { threadId: threadID, levels: 1 });
  assert.equal(trace.stackFrames[0].line, line);
  assert.equal(trace.stackFrames[0].source.path, "main.mgo");
  vm.close();
  vm.pump(1);
});
