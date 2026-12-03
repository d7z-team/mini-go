import assert from "node:assert/strict";
import { test } from "vitest";
import { JsonNumber, VMError, decodeJson } from "../src/vm/json";

const encoder = new TextEncoder();

async function parse(source, maxBytes = 1_000_000) {
  return decodeJson(encoder.encode(source), maxBytes);
}

test("JSON loader preserves canonical package strings", async () => {
  const image = await parse('{"packages":{"example/main":{"artifact":"TUdCAQ=="}}}');
  assert.equal(image.packages["example/main"].artifact, "TUdCAQ==");
  await assert.rejects(
    () => parse('{"packages":{"example/main":{"artifact":"\\u0054UdCAQ=="}}}'),
    (error) =>
      error instanceof VMError &&
      error.path === "$.packages.example/main.artifact" &&
      /canonical base64/.test(error.message),
  );
});

test("JSON loader preserves exact numbers and legal whitespace", async () => {
  const image = await parse('{ "value" : 9223372036854775808, "text" : "plain" }');
  assert.ok(image.value instanceof JsonNumber);
  assert.equal(image.value.raw, "9223372036854775808");
  assert.equal(image.text, "plain");
  const escaped = await parse('{"text":"line\\n\\u754c"}');
  assert.equal(escaped.text, "line\n界");
});

test("JSON loader rejects duplicate keys and non-JSON whitespace", async () => {
  await assert.rejects(() => parse('{"nested":{"x":1,"x":2}}'), /duplicate object key x/);
  await assert.rejects(() => parse('{"x":\u00a01}'), /expected JSON value|trailing JSON input/);
  await assert.rejects(() => parse('{"x":1,}'), /expected object key/);
});

test("JSON loader enforces UTF-8 and byte limits", async () => {
  await assert.rejects(() => decodeJson(Uint8Array.from([0xff]), 100), /valid UTF-8/);
  await assert.rejects(() => parse('{"x":"large"}', 5), /byte limit/);
});

test("JSON node budget scales with the admitted image bytes", async () => {
  const small = `{"values":[${Array.from({ length: 100 }, () => "0").join(",")}]}`;
  await parse(small, small.length * 4);
  const dense = `{"values":[${Array.from({ length: 200 }, () => "0").join(",")}]}`;
  await assert.rejects(() => parse(dense, small.length * 4), /node count/);
});
