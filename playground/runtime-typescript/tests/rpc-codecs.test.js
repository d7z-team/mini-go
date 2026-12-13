import { test, vi } from "vitest";
import assert from "node:assert/strict";
import {
  bytesCodec,
  messageCodec,
  optionalCodec,
  rpcCodecs,
  Schema,
  mapCodec,
  ValueDecoder,
  ValueKind,
} from "@d7z-team/mini-go/rpc";
import { decodeRPCWireValues, encodeRPCWireValues } from "../src/rpc/endpoint";
import { CallObservation } from "../src/rpc/observation";

test("binary strings preserve empty values and text preserves a leading BOM", () => {
  const bytes = rpcCodecs.bytestring;
  for (const v of [new Uint8Array(), Uint8Array.of(255, 0, 128, 97)]) {
    const wire = encodeRPCWireValues([bytes.encode(v), rpcCodecs.string.encode("\ufeff\0")]);
    const result = decodeRPCWireValues(wire);
    assert.deepEqual(bytes.decode(result[0]), v);
    assert.equal(rpcCodecs.string.decode(result[1]), "\ufeff\0");
    const input = Buffer.from(wire);
    const decoder = new ValueDecoder(new Schema(), input, 2);
    const decoded = bytes.read(decoder);
    assert.deepEqual(decoded, v);
    assert.equal(rpcCodecs.string.read(decoder), "\ufeff\0");
    decoder.done();
    decoded.fill(0);
    assert.ok(input.equals(wire));
  }
  assert.throws(() => bytes.encode(null));
  assert.throws(() => rpcCodecs.string.encode("\ud800"));
});

test("typed codecs share wire bytes and preserve caller ownership", () => {
  const codec = messageCodec("Pair", [
    { id: 1, name: "data", codec: bytesCodec() },
    {
      id: 2,
      name: "items",
      codec: mapCodec("map[string]int64", rpcCodecs.string, rpcCodecs.int64),
    },
  ]);
  const schema = new Schema(["Pair", "[]uint8", "map[string]int64", "int64", "string"]),
    value = {
      data: new Uint8Array(),
      items: new Map([
        ["b", -5n],
        ["a", 8n],
      ]),
    };
  const writer = schema.encoder(1);
  codec.write(writer, value);
  const encoded = writer.finish();
  assert.deepEqual(encoded.bytes(), schema.encode([codec.encode(value)]));
  assert.throws(() => writer.finish(), /finished/);
  const input = Buffer.alloc(encoded.bytes().length + 2).subarray(1, -1);
  input.set(encoded.bytes());
  const parsed = schema.parse(input);
  input.fill(0);
  parsed.bytes().fill(42);
  assert.deepEqual(parsed.bytes(), encoded.bytes());
  const decoder = parsed.decoder(1);
  assert.deepEqual(codec.read(decoder), value);
  decoder.done();
  const generic = new Schema(),
    converted = parsed.convert(generic);
  assert.deepEqual(converted.bytes(), encodeRPCWireValues([codec.encode(value)]));
  assert.deepEqual(converted.convert(schema).bytes(), encoded.bytes());
  for (let i = 0; i < input.length; i++) {
    const changed = encoded.bytes();
    changed[i] ^= 255;
    let accepted;
    try {
      accepted = schema.parse(changed);
    } catch {}
    if (accepted) assert.doesNotThrow(() => accepted.values());
    assert.deepEqual(schema.parse(encoded.bytes()).bytes(), encoded.bytes());
  }
});

test("raw resource mapping preserves data and aliases", () => {
  const hash = "a".repeat(64),
    schema = new Schema([hash, "string"]),
    w = schema.encoder(3);
  w.reference({ type: hash, data: { kind: "resource", value: 128 } });
  rpcCodecs.string.write(w, "body");
  w.reference({ type: hash, data: { kind: "resource", value: 128 } });
  const source = w.finish(),
    mapped = source.mapResources((reference) => ({ ...reference, epoch: 300, objectId: 1 }));
  assert.deepEqual(
    source.resources().map((ref) => ref.objectId),
    [128, 128],
  );
  const d = mapped.decoder(3);
  assert.equal(d.reference(hash).data.value, 1);
  assert.equal(rpcCodecs.string.read(d), "body");
  assert.equal(d.reference(hash).data.value, 1);
  d.done();
  assert.throws(() => schema.parse(Uint8Array.of(1, 1, ValueKind.Bool, 1)), /mismatch/);
});

test("raw transformations preserve resource adapters and codec observations", () => {
  let ticks = 0;
  const clock = vi.spyOn(performance, "now").mockImplementation(() => ++ticks);
  try {
    const hash = "a".repeat(64),
      schema = new Schema([hash, "string"]),
      writer = schema.encoder(2);
    writer.reference({ type: hash, data: { kind: "resource", value: 7 } });
    rpcCodecs.string.write(writer, "body");
    const source = writer.finish();
    for (const types of [[hash, "string"], ["string", hash], []]) {
      const observed = new CallObservation();
      const transformed = source
        .withResources({
          decode: (ref) => ({
            type: ref.typeHash,
            data: { kind: "resource", value: ref.objectId + 10 },
          }),
          encode: (value) => ({ epoch: 1, objectId: value.data.value - 10, typeHash: value.type }),
        })
        .withObservation(observed)
        .convert(new Schema(types))
        .mapResources((ref) => ({ ...ref, objectId: 8 }));
      const decoder = transformed.decoder(2);
      assert.equal(decoder.reference(hash).data.value, 18);
      assert.equal(rpcCodecs.string.read(decoder), "body");
      decoder.done();
      const result = transformed.encoder(1);
      result.reference({ type: hash, data: { kind: "resource", value: 19 } });
      assert.equal(result.finish().resources()[0].objectId, 9);
      assert.equal(observed.stages.decode, 1);
      assert.equal(observed.stages.encode, 1);
    }
  } finally {
    clock.mockRestore();
  }
});

test("RPC wire encoding owns large binary views and preserves every byte", () => {
  const backing = new Uint8Array((1 << 20) + 8);
  const source = backing.subarray(4, backing.length - 4);
  source.fill(0x7f);
  source[0] = 0;
  source[source.length - 1] = 255;
  const expected = Uint8Array.from(source);
  const encoded = encodeRPCWireValues([
    { type: "[]uint8", data: { kind: "bytes", value: source } },
  ]);
  source.fill(1);
  const decoded = decodeRPCWireValues(encoded);
  assert.deepEqual(decoded, [{ type: "[]uint8", data: { kind: "bytes", value: expected } }]);
  assert.deepEqual(encodeRPCWireValues(decoded), encoded);
});

test("RPC codecs preserve exact numeric and nil states", () => {
  assert.throws(() => rpcCodecs.int64.encode(1), /bigint/);
  assert.throws(() => rpcCodecs.int64.encode(1n << 63n), /range/);
  assert.throws(() => rpcCodecs.uint32.encode(-1), /range/);
  assert.equal(rpcCodecs.int64.decode(rpcCodecs.int64.encode(-(1n << 63n))), -(1n << 63n));
  assert.equal(
    rpcCodecs.uint64.decode(rpcCodecs.uint64.encode((1n << 64n) - 1n)),
    (1n << 64n) - 1n,
  );
  assert.ok(Object.is(rpcCodecs.float32.decode(rpcCodecs.float32.encode(-0)), -0));
  assert.deepEqual(rpcCodecs.complex64.decode(rpcCodecs.complex64.encode({ re: 1 / 3, im: -0 })), {
    re: Math.fround(1 / 3),
    im: -0,
  });

  const bytes = bytesCodec();
  const source = new Uint8Array([1, 2]);
  const encoded = bytes.encode(source);
  source[0] = 9;
  assert.deepEqual(bytes.decode(encoded), new Uint8Array([1, 2]));
  assert.equal(bytes.decode(bytes.encode(null)), null);

  const optionalBytes = optionalCodec("optional[[]uint8]", bytes);
  assert.equal(optionalBytes.decode(optionalBytes.encode(undefined)), undefined);
  assert.equal(optionalBytes.decode(optionalBytes.encode(null)), null);
  assert.deepEqual(optionalBytes.decode(optionalBytes.encode(new Uint8Array())), new Uint8Array());
});

test("RPC message codec rejects incomplete, duplicate and unknown wire fields", () => {
  const codec = messageCodec("example.Item", [{ id: 1, name: "value", codec: rpcCodecs.int32 }]);
  assert.deepEqual(codec.decode(codec.encode({ value: 42 })), { value: 42 });
  assert.throws(
    () => codec.decode({ type: "example.Item", data: { kind: "struct", value: [] } }),
    /missing/,
  );
  assert.throws(
    () =>
      codec.decode({
        type: "example.Item",
        data: {
          kind: "struct",
          value: [
            { id: 1, value: rpcCodecs.int32.encode(1) },
            { id: 1, value: rpcCodecs.int32.encode(2) },
          ],
        },
      }),
    /field ID/,
  );
  assert.throws(
    () =>
      codec.decode({
        type: "example.Item",
        data: {
          kind: "struct",
          value: [
            { id: 1, value: rpcCodecs.int32.encode(1) },
            { id: 2, value: rpcCodecs.int32.encode(2) },
          ],
        },
      }),
    /unknown/,
  );

  for (const malformed of [
    { type: "int64", data: { kind: "int", value: 1 } },
    { type: "float64", data: { kind: "float", value: "1" } },
    { type: "complex128", data: { kind: "complex", value: [1] } },
    { type: "bool", data: { kind: "bool", value: 1 } },
    { type: "string", data: { kind: "string", value: 1 } },
    { type: "[]uint8", data: { kind: "bytes", value: [1, 2] } },
  ]) {
    const decoder = {
      int64: rpcCodecs.int64,
      float64: rpcCodecs.float64,
      complex128: rpcCodecs.complex128,
      bool: rpcCodecs.bool,
      string: rpcCodecs.string,
      "[]uint8": bytesCodec(),
    }[malformed.type];
    assert.throws(() => decoder.decode(malformed), /invalid MRPC/);
  }
});

test("RPC map codecs reject duplicate keys in dynamic and typed values", () => {
  const codec = mapCodec("map[string]int64", rpcCodecs.string, rpcCodecs.int64),
    schema = new Schema(["map[string]int64", "string", "int64"]);
  const entries = [1n, 2n].map((value) => ({
    key: rpcCodecs.string.encode("same"),
    value: rpcCodecs.int64.encode(value),
  }));
  const value = { type: "map[string]int64", data: { kind: "map", value: entries } };
  assert.throws(() => codec.decode(value), /duplicate .* key/);
  const encoded = schema.parse(schema.encode([value]));
  assert.throws(() => codec.read(encoded.decoder(1)), /duplicate .* key/);
  assert.deepEqual(codec.decode(codec.encode(new Map([["same", 3n]]))), new Map([["same", 3n]]));
});
