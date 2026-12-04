import { Opcode } from "./contract.generated";
import { fail } from "./json";
import { asIndex, indexValue, intValue, type SliceValue, type Value } from "./value";
import { packedLength } from "./aggregate-storage";

export type ComputeImplementation = (
  inputs: readonly Value[],
  bytesFromSlice: (value: Value) => Uint8Array,
) => Value;

const invalid = (message: string, path: string): never => fail(message, path, "invalid_intrinsic");

// The dispatch table is also the backend's implementation declaration.
export const computeImplementations = new Map<number, ComputeImplementation>([
  [
    Opcode.find_byte,
    (inputs) => {
      const value = inputs[0]!;
      if (value.kind !== "string") invalid("expected bytes", "find_byte");
      const bytes = value.value as Uint8Array,
        start = asIndex(inputs[1]!),
        end = asIndex(inputs[2]!);
      if (end < start || end > bytes.length || end - start > 4096)
        invalid("invalid byte search bounds", "find_byte");
      const offset = bytes.subarray(start, end).indexOf(Number(inputs[3]!.value));
      return intValue(value.type.registry, BigInt(offset < 0 ? -1 : start + offset));
    },
  ],
  [
    Opcode.sha256_compress,
    (inputs, bytesFromSlice) => {
      const input = inputs[1]!;
      if (input.kind !== "slice" || (input.value as SliceValue).length !== 64)
        invalid("expected one 64-byte block", "sha256_compress");
      return sha256Block(inputs[0]!, bytesFromSlice(input));
    },
  ],
]);

const sha256Constants = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
];

function sha256Block(state: Value, bytes: Uint8Array): Value {
  if (
    state.kind !== "array" ||
    (packedLength(state) ?? (state.value as Value[]).length) !== 8 ||
    bytes.length !== 64
  )
    invalid("sha256 state layout is invalid", "sha256_compress");
  const stateValues = Array.from({ length: 8 }, (_, index) => indexValue(state, index));
  const hash = stateValues.map((word) => {
    if (word.kind !== "uint") invalid("sha256 state word is invalid", "sha256_compress");
    return Number(BigInt.asUintN(32, word.value as bigint));
  });

  const rotate = (value: number, count: number): number =>
    (value >>> count) | (value << (32 - count));
  const words = new Uint32Array(64);
  for (let index = 0; index < 16; index++) {
    const base = index * 4;
    words[index] =
      ((bytes[base]! << 24) |
        (bytes[base + 1]! << 16) |
        (bytes[base + 2]! << 8) |
        bytes[base + 3]!) >>>
      0;
  }
  for (let index = 16; index < 64; index++) {
    const a = words[index - 15]!;
    const b = words[index - 2]!;
    const s0 = rotate(a, 7) ^ rotate(a, 18) ^ (a >>> 3);
    const s1 = rotate(b, 17) ^ rotate(b, 19) ^ (b >>> 10);
    words[index] = (words[index - 16]! + s0 + words[index - 7]! + s1) >>> 0;
  }
  let [a, b, c, d, e, f, g, h] = hash;
  for (let index = 0; index < 64; index++) {
    const sum1 = rotate(e!, 6) ^ rotate(e!, 11) ^ rotate(e!, 25);
    const choice = (e! & f!) ^ (~e! & g!);
    const first = (h! + sum1 + choice + sha256Constants[index]! + words[index]!) >>> 0;
    const sum0 = rotate(a!, 2) ^ rotate(a!, 13) ^ rotate(a!, 22);
    const majority = (a! & b!) ^ (a! & c!) ^ (b! & c!);
    const second = (sum0 + majority) >>> 0;
    h = g;
    g = f;
    f = e;
    e = (d! + first) >>> 0;
    d = c;
    c = b;
    b = a;
    a = (first + second) >>> 0;
  }
  hash[0] = (hash[0]! + a!) >>> 0;
  hash[1] = (hash[1]! + b!) >>> 0;
  hash[2] = (hash[2]! + c!) >>> 0;
  hash[3] = (hash[3]! + d!) >>> 0;
  hash[4] = (hash[4]! + e!) >>> 0;
  hash[5] = (hash[5]! + f!) >>> 0;
  hash[6] = (hash[6]! + g!) >>> 0;
  hash[7] = (hash[7]! + h!) >>> 0;
  return {
    ...state,
    value: hash.map((word, index) => ({
      ...stateValues[index]!,
      kind: "uint" as const,
      value: BigInt(word),
    })),
  };
}
