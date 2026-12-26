import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "vitest";
import {
  RPCEndpoint,
  Schema,
  decodeRPCFfiRequest,
  decodeRPCWireValues,
  encodeRPCFfiResponse,
  limits,
} from "../src/rpc/endpoint";
import { CONTRACT_PROTOCOL, FFI_PROTOCOL } from "../src/rpc/protocol.generated";
import { flushRPCSocket } from "../src/rpc/transport";
import { deferred } from "../src/deferred";

test("FFI lease close matches the shared request and reply", async () => {
  const cases = JSON.parse(
    await readFile(new URL("../../../testdata/rpc/wire/envelopes.json", import.meta.url), "utf8"),
  );
  const request = cases.find((item) => item.name === "close-lease-seven");
  const reply = cases.find((item) => item.name === "lease-seven-reply");
  const { version, operation, lease } = decodeRPCFfiRequest(Buffer.from(request.hex, "hex"));
  assert.equal(version, FFI_PROTOCOL);
  assert.equal(operation, "close");
  assert.equal(lease, 7);
  assert.equal(Buffer.from(encodeRPCFfiResponse({ lease })).toString("hex"), reply.hex);
});

test("dynamic values and encoded scans agree on the shared wire corpus", async () => {
  const cases = JSON.parse(
    await readFile(new URL("../../../testdata/rpc/wire/values.json", import.meta.url), "utf8"),
  );
  const schema = new Schema();
  for (const type of [" int64 ", "[] int64", "map[string]\tint64", "dynamic.\u00a0Type"]) {
    assert.throws(() => new Schema([type]), { code: "invalid_argument" });
    assert.throws(() => schema.encode([{ type, data: { kind: "nil" } }]));
  }
  for (const type of ["bool", "[]example.Enum"]) {
    for (const types of [[], [type]])
      assert.throws(() => new Schema(types).encode([{ type, data: { kind: "int", value: 1n } }]), {
        code: "protocol",
      });
  }
  assert.throws(() => new Schema(new Array(1)), { code: "invalid_argument" });
  const type = "a".repeat(63) + "中";
  const reference = { epoch: 1, objectId: 1, typeHash: type };
  assert.throws(() => schema.encode([{ type, data: { kind: "wireResource", value: reference } }]), {
    code: "protocol",
  });
  for (const item of cases) {
    const bytes = Uint8Array.from(Buffer.from(item.hex, "hex"));
    if (item.invalid) {
      assert.throws(() => schema.decode(bytes), item.name);
      assert.throws(() => schema.parse(bytes), item.name);
    } else {
      const values = schema.decode(bytes);
      assert.deepEqual(schema.parse(bytes).values(), values, item.name);
      assert.deepEqual(schema.encode(values), bytes, item.name);
    }
  }
});

test("binding schema preserves the shared wire corpus", async () => {
  const cases = JSON.parse(
    await readFile(new URL("../../../testdata/rpc/wire/schemas.json", import.meta.url), "utf8"),
  );
  assert.throws(
    () => new Schema(Array.from({ length: limits.maxMethods + 1 }, (_, i) => String(i))),
    {
      code: "resource_exhausted",
    },
  );
  assert.throws(() => new Schema(["\ud800"]), { code: "invalid_argument" });
  for (const item of cases) {
    const schema = new Schema(item.types),
      values = decodeRPCWireValues(Buffer.from(item.values, "hex"));
    assert.equal(Buffer.from(schema.encode(values)).toString("hex"), item.schema, item.name);
    assert.deepEqual(schema.decode(Buffer.from(item.schema, "hex")), values, item.name);
    assert.throws(
      () => schema.decode(Buffer.concat([Buffer.from(item.schema, "hex"), Buffer.of(0)])),
      /trailing/,
    );
  }
});

test("socket backpressure pulls lazy binary fragments without a frame count limit", () => {
  let next = 0,
    pulled = 0,
    sent = 0;
  const owner = {
    outgoing() {
      pulled++;
      return next < 65 ? [{ id: ++next, payload: Uint8Array.of(next) }] : [];
    },
    sent() {
      sent++;
    },
  };
  const socket = {
    readyState: 1,
    bufferedAmount: 1 << 20,
    send(payload) {
      assert.ok(payload instanceof Uint8Array);
      this.bufferedAmount = 1 << 20;
    },
  };
  const queue = [];
  assert.equal(flushRPCSocket(socket, owner, queue), true);
  assert.equal(pulled, 0);
  for (let i = 0; i < 65; i++) {
    socket.bufferedAmount = 0;
    assert.equal(flushRPCSocket(socket, owner, queue), true);
    assert.equal(queue.length, 0);
  }
  socket.bufferedAmount = 0;
  assert.equal(flushRPCSocket(socket, owner, queue), false);
  assert.equal(sent, 65);
});

test("binding close releases retained bytes, cancels work and closes each resource once", async () => {
  const endpoint = new RPCEndpoint(
    {},
    () => {},
    (reason) => assert.fail(reason),
  );
  endpoint.readyState.resolve();
  const closed = [];
  endpoint.closeProviderResource = async (id) => closed.push(id);
  const binding = {
    publication: 1,
    resources: new Map([
      [1, { local: 11, active: false }],
      [2, { local: 12, active: true }],
    ]),
  };
  endpoint.inboundBindings.set(1, binding);
  const offered = {
    binding: 1,
    bytes: 32,
    delivered: [11],
    result: deferred(),
    retained: deferred(),
  };
  offered.result.resolve({ values: [] });
  const discarded = offered.retained.promise.then((retained) => {
    if (!retained.includes(11)) closed.push(11);
  });
  const pending = { binding: 1, result: deferred(), retained: deferred() };
  const canceled = pending.result.promise.catch((error) => error.code);
  endpoint.providerCalls.set(7, offered);
  endpoint.providerCalls.set(8, pending);
  endpoint.inboundOperations.add(7);
  endpoint.inboundOperations.add(8);
  endpoint.retainedBytes = 32;
  await assert.rejects(endpoint.handleDecision({ targetId: 7, binding: 2 }, {}), /stale/);
  assert.equal(endpoint.retainedBytes, 32);
  await endpoint.releaseInboundBinding(1, binding);
  await discarded;
  assert.equal(await canceled, "unavailable");
  assert.deepEqual(await pending.retained.promise, []);
  assert.deepEqual(
    closed.sort((a, b) => a - b),
    [11, 12],
  );
  assert.equal(endpoint.retainedBytes, 0);
  assert.equal(endpoint.providerCalls.size, 0);
  assert.equal(endpoint.inboundOperations.size, 0);
  assert.ok(
    endpoint.actions().some((action) => action.kind === "providerCancel" && action.id === 8),
  );
  assert.deepEqual(await endpoint.providerComplete(8, []), []);
  await endpoint.shutdown();
});

test("65-fragment calls retain buffer ownership and share the data lane fairly", async () => {
  const failures = [];
  const left = new RPCEndpoint(
    {},
    () => {},
    (reason) => failures.push(reason),
  );
  const right = new RPCEndpoint(
    {},
    () => {},
    (reason) => failures.push(reason),
  );
  const method = {
    id: "transport::Service.Echo",
    service: "transport::Service",
    name: "Echo",
    contractHash: "a".repeat(64),
    resourceTypeHash: "",
    final: true,
  };
  const contract = {
    protocol: CONTRACT_PROTOCOL,
    methods: [method],
    valueTypes: ["[]uint8"],
  };
  right.publish(1, contract, {});
  const providerSizes = [];
  const fragments = new Map();
  const pump = () => {
    for (const [from, to] of [
      [left, right],
      [right, left],
    ]) {
      for (const item of from.outgoing()) {
        if (from === left) {
          let cursor = 5,
            id = 0,
            shift = 0,
            byte;
          do {
            byte = item.payload[cursor++];
            id += (byte & 127) * 2 ** shift;
            shift += 7;
          } while (byte >= 128);
          if (id) fragments.set(id, (fragments.get(id) ?? 0) + 1);
        }
        to.receive(item.payload);
        from.sent(item.id);
      }
    }
    for (const action of right.actions()) {
      if (action.kind === "providerCall") {
        const arguments_ = new Schema(action.valueTypes).parse(action.encoded).values();
        if (arguments_.length === 0) {
          void right.providerComplete(
            action.id,
            [],
            { code: "permission_denied", message: "denied", metadata: { server: "status" } },
            { server: "context" },
            { complete: "yes" },
          );
          continue;
        }
        providerSizes.push(arguments_[0].data.value.byteLength);
        void right.providerComplete(
          action.id,
          arguments_,
          undefined,
          { server: "test" },
          { complete: "yes" },
        );
      }
    }
  };
  const settle = async (promise) => {
    let done = false,
      value,
      error;
    promise.then(
      (result) => {
        value = result;
        done = true;
      },
      (reason) => {
        error = reason;
        done = true;
      },
    );
    while (!done) {
      pump();
      await new Promise((resolve) => setImmediate(resolve));
      if (failures.length) throw failures[0];
    }
    if (error) throw error;
    return value;
  };
  try {
    await settle(Promise.all([left.ready, right.ready]));
    left.outboundLimits.maxMethods = 1;
    const second = { ...method, contractHash: "b".repeat(64) };
    for (const oversized of [
      { ...contract, methods: [method, second] },
      { ...contract, valueTypes: ["int64", "string"] },
    ]) {
      await assert.rejects(settle(left.bind(1, oversized, {})), { code: "resource_exhausted" });
    }
    await assert.rejects(settle(left.bind(1, contract, { labels: { a: "1", b: "2" } })), {
      code: "resource_exhausted",
    });
    const binding = await settle(left.bind(1, contract, {}));
    left.outboundLimits.maxFrameBytes = 256;
    const source = new Uint8Array(221 * 64).fill(7),
      expected = source.slice();
    const large = left.invoke(
      2,
      binding,
      method,
      undefined,
      [{ type: "[]uint8", data: { kind: "bytes", value: source } }],
      undefined,
      { "trace-id": "large" },
    );
    source.fill(9);
    await Promise.resolve();
    pump();
    const small = left.invoke(
      3,
      binding,
      method,
      undefined,
      [{ type: "[]uint8", data: { kind: "bytes", value: Uint8Array.of(1, 2) } }],
      undefined,
    );
    const [big, little] = await settle(Promise.all([large, small]));
    assert.deepEqual(providerSizes, [2, expected.length]);
    assert.deepEqual(big.values[0].data.value, expected);
    assert.deepEqual(little.values[0].data.value, Uint8Array.of(1, 2));
    assert.equal(big.metadata.server, "test");
    assert.equal(big.trailers.complete, "yes");
    assert.ok([...fragments.values()].includes(65));
    await settle(Promise.all([left.accept(big.result), left.accept(little.result)]));
    await assert.rejects(settle(left.invoke(4, binding, method, undefined, [])), (error) => {
      assert.equal(error.code, "permission_denied");
      assert.deepEqual(error.metadata, { server: "status" });
      assert.deepEqual(error.trailers, { complete: "yes" });
      return true;
    });
    await settle(right.drain());
    await assert.rejects(settle(left.invoke(5, binding, method, undefined, [])), /draining/);
    await settle(left.shutdown());
    await settle(right.shutdown());
    assert.deepEqual(failures, []);
  } finally {
    clearInterval(left.maintenance);
    clearInterval(right.maintenance);
  }
});

test("binding grants follow full method identity and invalid metadata stays local", async () => {
  const endpoint = new RPCEndpoint(
    {},
    () => {},
    (reason) => assert.fail(reason),
  );
  endpoint.readyState.resolve();
  const methods = ["a", "b"].map((hash) => ({
    id: "test::Service.Read",
    service: "test::Service",
    name: "Read",
    contractHash: hash.repeat(64),
    resourceTypeHash: "",
    final: true,
  }));
  const contract = { protocol: CONTRACT_PROTOCOL, methods };
  const calls = [],
    closed = [];
  let delivery = Uint8Array.of(64, 2, 0, 20, 0, 42);
  endpoint.renew = async () => {};
  endpoint.request = async (frame) => {
    if (frame.contract) return { id: 1, reply: { binding: 7, epoch: 1, values: delivery } };
    if (frame.call) {
      calls.push([
        frame.call.slot,
        frame.call.replyBytes,
        frame.call.replyDepth,
        frame.call.replyElements,
      ]);
      return { id: 2, reply: { kind: 14, values: Uint8Array.of(0), metadata: {}, trailers: {} } };
    }
    closed.push(frame.binding);
    return { id: 3, reply: {} };
  };
  await assert.rejects(endpoint.bind(1, contract, {}), { code: "protocol" });
  assert.deepEqual(closed, [7]);
  delivery = Uint8Array.of(64, 2, 1, 20, 0, 42);
  const binding = await endpoint.bind(2, contract, {});
  const read = async (method, metadata) => {
    const call = await endpoint.invoke(3, binding, method, undefined, [], undefined, metadata);
    await endpoint.accept(call.result);
  };
  await read(methods[0], { "trace-id": "ok" });
  for (const [metadata, code] of [
    [{ Trace: "x" }, "invalid_argument"],
    [{ trace: "\ud800" }, "invalid_argument"],
    [{ trace: "无".repeat(5500) }, "resource_exhausted"],
  ]) {
    await assert.rejects(read(methods[1], metadata), { code });
  }
  await read(methods[1], {});
  assert.deepEqual(calls, [
    [0, 42, 128, 1_000_000],
    [1, 20, 128, 1_000_000],
  ]);
  await endpoint.closeBinding(binding);
  await endpoint.shutdown();
});
