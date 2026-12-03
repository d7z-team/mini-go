import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { gunzipSync } from "node:zlib";
import { operandSection, wordSection } from "../../src/vm/sections";

const source = gunzipSync(
  await readFile(new URL("../../../../testdata/runtime/execution.json.gz", import.meta.url)),
).toString("utf8");
const vectors = [];
const header = /\{"name":"([^"]+)","optimization":([0-9]+),"image":/g;
for (let match; (match = header.exec(source)); ) {
  const start = header.lastIndex;
  let depth = 0;
  let string = false;
  let escaped = false;
  let end = start;
  for (; end < source.length; end++) {
    const character = source[end];
    if (string) {
      if (escaped) escaped = false;
      else if (character === "\\") escaped = true;
      else if (character === '"') string = false;
      continue;
    }
    if (character === '"') string = true;
    else if (character === "{" || character === "[") depth++;
    else if (character === "}" || character === "]") {
      depth--;
      if (depth === 0) {
        end++;
        break;
      }
    }
  }
  const next = source.indexOf('},{"name":', end);
  const tail = source.slice(end, next < 0 ? source.length : next);
  const result = /"result_integer":"(-?[0-9]+)"/.exec(tail);
  if (!result) throw new Error(`runtime vector ${match[1]} has no integer result`);
  vectors.push({
    name: match[1],
    optimization: Number(match[2]),
    result_integer: result[1],
    bytes: new TextEncoder().encode(source.slice(start, end)),
    symbols() {
      const field = ',"symbols":';
      if (!source.startsWith(field, end)) throw new Error("runtime vector has no symbols");
      return new TextEncoder().encode(
        source.slice(end + field.length, source.indexOf(',"result_type":', end)),
      );
    },
  });
  header.lastIndex = end;
}

export const allRuntimeVectors = vectors;

export function runtimeVector(name, optimization = 2) {
  const vector = vectors.find(
    (candidate) => candidate.name === name && candidate.optimization === optimization,
  );
  if (!vector) throw new Error(`missing runtime vector ${name} O${optimization}`);
  return vector;
}

export function sealImage(image) {
  image = structuredClone(image);
  for (const archive of Object.values(image.packages)) {
    for (const fn of archive.artifact.functions ?? []) {
      const code = fn.code;
      if (!code) continue;
      if (typeof code.instructions === "string") continue;
      code.instructions = (code.instructions ?? []).map((instruction) =>
        instruction.length === 3 ? [...instruction, 1] : instruction,
      );
      if (!code.blocks) {
        let executablePC = 0;
        code.blocks = [];
        for (const instruction of code.instructions) {
          if ((instruction[0] & 0xffff) === 14) continue;
          code.blocks.push({
            first: executablePC++,
            count: 1,
            fallthrough: 0xffff_ffff,
            cost: instruction[3],
          });
        }
      }
      code.instructions = encodeSection(code.instructions.flat());
      code.blocks = encodeSection(
        code.blocks.flatMap((block) => [block.first, block.count, block.fallthrough, block.cost]),
      );
      code.operands = encodeSection(
        (code.operands ?? []).flatMap((record) => [
          (record.inputs ?? []).length,
          ...(record.inputs ?? []).flat(),
          ...[record.outputs ?? [], record.release ?? [], record.release_before ?? []].flatMap(
            (list) => [list.length, ...list],
          ),
        ]),
        (code.operands ?? []).length,
      );
    }
    archive.artifact_hash = createHash("sha256")
      .update(JSON.stringify(archive.artifact))
      .digest("hex");
  }
  image.hash = "";
  image.hash = createHash("sha256").update(JSON.stringify(image)).digest("hex");
  return new TextEncoder().encode(JSON.stringify(image));
}

function encodeSection(words, count = words.length / 4) {
  const bytes = [1];
  for (let word of [count, ...words]) {
    do {
      const byte = word % 128;
      word = Math.floor(word / 128);
      bytes.push(byte | (word !== 0 ? 128 : 0));
    } while (word !== 0);
  }
  return Buffer.from(bytes).toString("base64");
}

export function mutableImage(bytes) {
  const image = JSON.parse(new TextDecoder().decode(bytes));
  for (const archive of Object.values(image.packages)) {
    for (const fn of archive.artifact.functions ?? []) {
      const code = fn.code;
      if (!code) continue;
      const words = wordSection(code.instructions, "instructions");
      code.instructions = Array.from({ length: words.length / 4 }, (_, i) =>
        Array.from(words.subarray(i * 4, i * 4 + 4)),
      );
      const blocks = wordSection(code.blocks, "blocks");
      code.blocks = Array.from({ length: blocks.length / 4 }, (_, i) => ({
        first: blocks[i * 4],
        count: blocks[i * 4 + 1],
        fallthrough: blocks[i * 4 + 2],
        cost: blocks[i * 4 + 3],
      }));
      code.operands = operandSection(code.operands, "operands").map((record) => ({
        inputs: record.inputs.map((input) => [...input]),
        outputs: [...record.outputs],
        release: [...record.release],
        release_before: [...record.releaseBefore],
      }));
    }
  }
  return image;
}
