import type { InstructionBinding, OpFrame } from "./instructions";
import * as ops from "./standard.generated";

export const standardInstructions: readonly InstructionBinding[] = [
  { spec: ops.FindByteSpec, execute: findByte },
  { spec: ops.Sha256CompressSpec, execute: sha256Compress },
];

function findByte(frame: OpFrame): void {
  const bytes = frame.input(ops.FindByteInputS).data;
  const key = Number(frame.bits(ops.FindByteInputKey));
  frame.setBits(ops.FindByteResult0, BigInt(bytes.indexOf(key)));
}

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

function sha256Compress(frame: OpFrame): void {
  const { data, stride } = frame.input(ops.Sha256CompressInputState);
  const bytes = frame.input(ops.Sha256CompressInputData).data;
  if (bytes.length !== 64) throw new RangeError("expected one SHA256 block");
  const state = new DataView(data.buffer, data.byteOffset, data.byteLength);
  const hash = new Uint32Array(8);
  for (let i = 0; i < hash.length; i++) hash[i] = state.getUint32(i * stride, true);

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
  const slot = frame.result(ops.Sha256CompressResult0);
  const result = new DataView(slot.buffer, slot.byteOffset, slot.byteLength);
  for (let i = 0; i < hash.length; i++) result.setUint32(i * stride, hash[i]!, true);
}
