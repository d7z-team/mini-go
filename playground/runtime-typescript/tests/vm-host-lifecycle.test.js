import { Kind, Opcode } from "../src/vm/contract.generated";
import assert from "node:assert/strict";
import { test, vi } from "vitest";
import { VirtualMachine } from "../src/vm/vm";
import { OPCODE_NAMES } from "../src/vm/contract.generated";
import { mutableImage, runtimeVector, sealImage } from "./support/runtime-vectors.js";

const integer = { kind: 3, primitive: 3 };
const string = { kind: 3, primitive: 2 };
const bytes = { kind: 5, node: "bytes" };

function ffiImage() {
  const image = mutableImage(runtimeVector("arithmetic").bytes);
  const artifact = image.packages[image.root].artifact;
  const fn = artifact.functions.find((candidate) => candidate.id === "fn.Main");
  artifact.type_table = { nodes: [{ id: "bytes", kind: 5, elem: { kind: 3, primitive: 9 } }] };
  artifact.constants = [
    { id: "route", type: string, value: "echo" },
    { id: "payload", type: string, value: "hello" },
  ];
  fn.signature = { results: [integer] };
  fn.code = {
    types: [string, string, bytes, string, integer, bytes],
    descriptors: {
      type: [{ type: bytes }, { type: string }],
      callimport: [
        {
          name: "host.call_bytes_v1",
          signature: "function(String, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)",
        },
      ],
      return: [{ result_count: 1 }],
    },
    instructions: [
      [Opcode.convert, 1, 0],
      [Opcode.convert, 1, 1],
      [Opcode.convert, 0, 4],
      [Opcode.call_import, 0, 2],
      [Opcode.return, 0, 3],
    ],
    operands: [
      { inputs: [[1, 0]], outputs: [0] },
      { inputs: [[1, 1]], outputs: [1] },
      {
        inputs: [
          [0, 0],
          [0, 5],
        ],
        outputs: [2, 3, 4],
      },
      { inputs: [[0, 4]], release: [4] },
      { inputs: [[0, 1]], outputs: [5] },
    ],
  };
  return sealImage(image);
}

function initialize(vm) {
  for (let count = 0; count < 1_000; count++) {
    vm.collectHeap(count % 2 === 0);
    const state = vm.pump(64);
    if (state.error) throw new Error(state.error);
    if (state.ready) return;
    assert.deepEqual(vm.actions(), []);
  }
  assert.fail("VM initialization did not settle");
}

function waitForHostCall(vm, execution) {
  for (let count = 0; count < 1_000; count++) {
    vm.collectHeap(count % 2 === 0);
    const state = vm.pump(1);
    if (state.executions.find((item) => item.id === execution)?.state === "Failed")
      vm.result(execution);
    const call = vm.actions().find((action) => action.kind === "call");
    if (call) return call;
    assert.equal(
      vm.stats().activeScopes > 0n,
      true,
      `execution ${execution} disappeared before the host call`,
    );
  }
  assert.fail("VM did not emit the FFI call");
}

function settle(vm, execution) {
  for (let count = 0; count < 1_000; count++) {
    vm.collectHeap(count % 2 === 0);
    const state = vm.pump(1);
    if (state.executions.find((item) => item.id === execution)?.settled) return;
  }
  assert.fail("execution did not settle");
}

test("entropy failure reports only completed Web Crypto chunks", async () => {
  const image = mutableImage(runtimeVector("arithmetic").bytes);
  const artifact = image.packages[image.root].artifact;
  const fn = artifact.functions.find((candidate) => candidate.id === "fn.Main");
  const byte = { kind: 3, primitive: 9 };
  const bool = { kind: 3, primitive: 1 };
  artifact.type_table = { nodes: [{ id: "bytes", kind: 5, elem: byte }] };
  artifact.constants = [
    { id: "length", type: integer, value: 65537 },
    { id: "boundary", type: integer, value: 65536 },
  ];
  fn.signature = { results: [integer, bool, byte, byte] };
  const operations = [
    ["make_slice", 0, { inputs: [[1, 0]], outputs: [0] }],
    ["call_import", 0, { inputs: [[0, 0]], outputs: [1, 2, 3] }],
    [
      "load_index",
      0,
      {
        inputs: [
          [0, 0],
          [1, 1],
        ],
        outputs: [4],
      },
    ],
    ["zero", 0, { outputs: [5] }],
    [
      "load_index",
      0,
      {
        inputs: [
          [0, 0],
          [0, 5],
        ],
        outputs: [6],
      },
    ],
    [
      "return",
      0,
      {
        inputs: [
          [0, 1],
          [0, 3],
          [0, 6],
          [0, 4],
        ],
      },
    ],
  ];
  fn.code = {
    types: [bytes, integer, string, bool, byte, integer, byte],
    descriptors: {
      makeslice: [{ type: bytes }],
      type: [{ type: integer }],
      callimport: [
        {
          name: "host.entropy_read_v1",
          signature: "function(Slice<Uint8>) tuple(Int, String, Bool)",
        },
      ],
      return: [{ result_count: 4 }],
    },
    instructions: operations.map(([op, descriptor], i) => [
      OPCODE_NAMES.indexOf(op),
      descriptor,
      i,
    ]),
    operands: operations.map(([, , operands]) => operands),
  };
  const vm = await VirtualMachine.create(sealImage(image), {});
  const random = vi.spyOn(crypto, "getRandomValues").mockImplementation((chunk) => {
    chunk.fill(42);
    if (chunk.length < 65536) throw new Error("source interrupted");
    return chunk;
  });
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    settle(vm, execution);
    assert.deepEqual(
      vm.result(execution).roots.map((v) => v.data),
      [{ Integer: 65536n }, { Bool: false }, { Unsigned: 42n }, { Unsigned: 0n }],
    );
    vm.release(execution);
  } finally {
    random.mockRestore();
    vm.close();
    vm.pump(1);
  }
});

test("FFI result fits the remaining byte budget and survives forced collection", async () => {
  const vm = await VirtualMachine.create(ffiImage(), { limits: { maxFfiBytes: 12 } });
  vm.guestMemory.managedHeap.poisonCollected = true;
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    const call = waitForHostCall(vm, execution);
    assert.deepEqual(call, {
      kind: "call",
      id: call.id,
      route: "echo",
      payload: Uint8Array.of(104, 101, 108, 108, 111),
    });

    assert.equal(vm.reserveReply(call.id, 100), 3);
    assert.equal(vm.reserveReply(call.id, 1), 0);
    vm.complete(call.id, Uint8Array.of(1, 2, 3));
    assert.equal(vm.pendingFfiBytes, 0);
    vm.collectHeap(true);
    settle(vm, execution);
    assert.deepEqual(vm.actions(), [{ kind: "decision", id: call.id, accepted: true }]);
    assert.equal(vm.result(execution).roots[0].data.Integer, 0n);

    vm.complete(call.id, Uint8Array.of(9));
    assert.deepEqual(vm.actions(), [], "a late host result must not produce another decision");
    vm.release(execution);
  } finally {
    vm.close();
    vm.pump(1);
  }
});

test("contended mutex retries retain input storage through wakeup and collection", async () => {
  const image = mutableImage(ffiImage());
  const artifact = image.packages[image.root].artifact;
  const fn = artifact.functions.find((item) => item.id === "fn.Main");
  const signal = { kind: Kind.Waitable, node: "signal" };
  const pointer = { kind: Kind.Pointer, node: "mutex" };
  artifact.type_table.nodes.push(
    {
      id: "signal",
      kind: Kind.Waitable,
      direction: 1,
      elem: { kind: Kind.Primitive, primitive: 1 },
    },
    { id: "mutex", kind: Kind.Pointer, elem: signal },
  );
  artifact.globals = [{ id: "mutex", type: signal }];
  fn.code.types.push(pointer, pointer);
  fn.code.descriptors.address = [{ kind: "global", global: "mutex" }];
  fn.code.operands.push(
    { outputs: [6] },
    { inputs: [[0, 6]], release: [6] },
    { outputs: [7] },
    { inputs: [[0, 7]], release: [7] },
  );
  fn.code.instructions.unshift([Opcode.address_of, 0, 5], [Opcode.mutex_lock, 0, 6]);
  fn.code.instructions.splice(-1, 0, [Opcode.address_of, 0, 7], [Opcode.mutex_unlock, 0, 8]);
  delete fn.code.blocks;
  const vm = await VirtualMachine.create(sealImage(image), {});
  vm.guestMemory.managedHeap.poisonCollected = true;
  try {
    initialize(vm);
    for (const canceled of [false, true]) {
      const holder = vm.start("default", []);
      const held = waitForHostCall(vm, holder);
      const contender = vm.start("default", []);
      const state = vm.pump(64);
      assert.equal(state.executions.find((item) => item.id === contender).state, "Running");
      assert.deepEqual(vm.actions(), []);
      assert.equal(vm.pendingHost.size, 1);
      vm.collectHeap(true);
      if (canceled) vm.cancel(contender);
      vm.complete(held.id, Uint8Array.of(1));
      if (!canceled) {
        const acquired = waitForHostCall(vm, contender);
        vm.complete(acquired.id, Uint8Array.of(2));
      }
      settle(vm, holder);
      settle(vm, contender);
      assert.equal(vm.result(holder).roots[0].data.Integer, 0n);
      if (canceled) assert.throws(() => vm.result(contender), { code: "canceled" });
      else assert.equal(vm.result(contender).roots[0].data.Integer, 0n);
      vm.release(holder);
      vm.release(contender);
    }
  } finally {
    vm.close();
    vm.pump(1);
  }
  assert.equal(vm.guestMemory.stats().occupiedBytes, 0n);
});

test("cancel and close emit one host cancellation and one close action", async () => {
  const vm = await VirtualMachine.create(ffiImage(), {});
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    const call = waitForHostCall(vm, execution);
    vm.cancel(execution);
    vm.close();
    assert.deepEqual(vm.actions(), [{ kind: "cancel", id: call.id }]);

    vm.complete(call.id, new Uint8Array(), "host canceled");
    vm.pump(1);
    assert.deepEqual(vm.actions(), [
      { kind: "decision", id: call.id, accepted: false },
      { kind: "close" },
    ]);
    vm.close();
    assert.deepEqual(vm.actions(), [], "repeated close must not duplicate the close action");
  } finally {
    vm.close();
    vm.pump(1);
  }
});

test("execution cancellation cancels its host call and discards a late reply once", async () => {
  const vm = await VirtualMachine.create(ffiImage(), {});
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    const call = waitForHostCall(vm, execution);
    vm.cancel(execution);
    assert.deepEqual(vm.actions(), [{ kind: "cancel", id: call.id }]);
    assert.throws(() => vm.result(execution), { code: "canceled" });
    vm.cancel(execution);
    assert.deepEqual(vm.actions(), []);

    vm.complete(call.id, Uint8Array.of(1, 2, 3));
    assert.deepEqual(vm.actions(), [{ kind: "decision", id: call.id, accepted: false }]);
    assert.equal(vm.pendingHost.size, 0);
    vm.complete(call.id, Uint8Array.of(4));
    vm.pump(1);
    assert.deepEqual(vm.actions(), []);
    vm.release(execution);
  } finally {
    vm.close();
    vm.pump(1);
  }
  assert.equal(vm.guestMemory.stats().occupiedBytes, 0n);
});

test("failed patch leaves a pending FFI operation on the current revision", async () => {
  const vm = await VirtualMachine.create(ffiImage(), {});
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    const call = waitForHostCall(vm, execution);
    await assert.rejects(vm.patch(Uint8Array.of(0x7b)), { code: "invalid_image" });
    assert.equal(vm.stats().generation, 1n);
    vm.complete(call.id, Uint8Array.of(7));
    settle(vm, execution);
    assert.equal(vm.result(execution).roots[0].data.Integer, 0n);
    vm.release(execution);
  } finally {
    vm.close();
    vm.pump(1);
  }
});

test("FFI control reservation failure publishes no pending host operation", async () => {
  const vm = await VirtualMachine.create(ffiImage(), {});
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    vm.testAllocationFault = { phase: "reserve", remaining: 1 };
    const state = vm.pump(64);
    assert.equal(state.executions.find((item) => item.id === execution)?.state, "Failed");
    assert.deepEqual(vm.actions(), []);
    assert.throws(() => vm.result(execution), { code: "injected_fault" });
  } finally {
    vm.close();
    vm.pump(1);
  }
});

test("FFI reply quota failures settle the execution and reject the reply once", async () => {
  for (const roomForReply of [0n, 64n]) {
    const vm = await VirtualMachine.create(ffiImage(), {});
    try {
      initialize(vm);
      const execution = vm.start("default", []);
      const call = waitForHostCall(vm, execution);
      vm.collectHeap(true);
      const heap = vm.guestMemory.managedHeap;
      // The first case rejects reply control admission; the second admits
      // those bytes but leaves no room to materialize the guest backing.
      heap.limits.maxGuestBytes = heap.stats().occupiedBytes + roomForReply;
      assert.doesNotThrow(() => vm.complete(call.id, new Uint8Array(64)));
      const state = vm.pump(1);
      const result = state.executions.find((item) => item.id === execution);
      assert.equal(result.state, "Failed");
      assert.equal(result.settled, true);
      assert.throws(() => vm.result(execution), { code: "allocation_limit" });
      assert.deepEqual(vm.actions(), [{ kind: "decision", id: call.id, accepted: false }]);
      assert.equal(vm.pendingHost.size, 0);
      assert.equal(heap.stats().reservedBytes, 0n);

      vm.complete(call.id, Uint8Array.of(1));
      vm.pump(1);
      assert.deepEqual(vm.actions(), []);
      vm.release(execution);
    } finally {
      vm.close();
      vm.pump(1);
    }
    assert.equal(vm.guestMemory.stats().occupiedBytes, 0n);
  }
});

test("a periodic scope timer uses nanoseconds, skips missed ticks and releases on stop or cancel", async () => {
  const image = mutableImage(runtimeVector("arithmetic").bytes);
  const artifact = image.packages[image.root].artifact;
  const fn = artifact.functions.find((item) => item.id === "fn.Main");
  const boolean = { kind: 3, primitive: 1 };
  const int64 = { kind: 3, primitive: 7 };
  const signal = { kind: 9, node: "signal" };
  artifact.type_table = { nodes: [{ id: "signal", kind: 9, direction: 1, elem: boolean }] };
  artifact.constants = [
    { id: "capacity", type: integer, value: 1 },
    { id: "delay", type: int64, value: 1_000_000 },
    { id: "period", type: int64, value: 2_000_000 },
  ];
  fn.signature = { results: [boolean] };
  fn.code = {
    types: [signal, boolean, boolean, boolean],
    descriptors: { makewaitable: [{ type: signal }], return: [{ result_count: 1 }] },
    instructions: [
      [Opcode.make_waitable, 0, 0],
      [Opcode.timer_arm, 0, 1],
      [Opcode.waitable_recv, 0, 2],
      [Opcode.waitable_recv, 0, 3],
      [Opcode.timer_disarm, 0, 4],
      [Opcode.return, 0, 5],
    ],
    operands: [
      { inputs: [[1, 0]], outputs: [0] },
      {
        inputs: [
          [0, 0],
          [1, 1],
          [1, 2],
        ],
      },
      { inputs: [[0, 0]], outputs: [1] },
      { inputs: [[0, 0]], outputs: [2] },
      { inputs: [[0, 0]], outputs: [3] },
      { inputs: [[0, 3]] },
    ],
  };
  let now = 0;
  const clock = vi.spyOn(performance, "now").mockImplementation(() => now);
  const vm = await VirtualMachine.create(sealImage(image), {});
  try {
    initialize(vm);
    const execution = vm.start("default", []);
    assert.equal(vm.pump(64).delay, 1);
    now = 4;
    assert.equal(vm.pump(64).delay, 1);
    now = 5;
    settle(vm, execution);
    assert.equal(vm.stats().timers, 0n);
    assert.equal(vm.result(execution).roots[0].data.Bool, true);
    vm.release(execution);
    const canceled = vm.start("default", []);
    assert.equal(vm.pump(64).delay, 1);
    vm.cancel(canceled);
    assert.equal(vm.stats().timers, 0n);
    assert.throws(() => vm.result(canceled), { code: "canceled" });
    vm.release(canceled);
  } finally {
    clock.mockRestore();
    vm.close();
    vm.pump(1);
  }
});
