import { createHash } from "node:crypto";
import { IMAGE_HASH_DOMAIN } from "../../src/vm/contract.generated";
import { readFile } from "node:fs/promises";
import { gunzipSync } from "node:zlib";
import { operandSection, wordSection } from "../../src/vm/sections";
import { decodePackageBinary, encodePackageBinary } from "../../src/vm/package-binary";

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
    if (typeof archive.artifact !== "string")
      archive.artifact = encodePackageBinary(archive.artifact);
    archive.artifact_hash = createHash("sha256")
      .update(JSON.stringify(archive.artifact))
      .digest("hex");
  }
  const hash = createHash("sha256").update(IMAGE_HASH_DOMAIN);
  const count = (value) => {
    const data = Buffer.alloc(8);
    data.writeBigUInt64LE(BigInt(value));
    hash.update(data);
  };
  const text = (value) => {
    const data = Buffer.from(value);
    count(data.length);
    hash.update(data);
  };
  text(image.format);
  count(image.version);
  text(image.compiler_id);
  text(image.contract_id);
  count(image.code_mode);
  count(image.target.tags.length);
  image.target.tags.forEach(text);
  text(image.root);
  count(image.entries.length);
  for (const entry of image.entries) {
    text(entry.name);
    text(entry.module_path);
    text(entry.function_id);
  }
  count(image.capabilities?.length ?? 0);
  image.capabilities?.forEach(text);
  const paths = Object.keys(image.packages).sort((left, right) =>
    Buffer.compare(Buffer.from(left), Buffer.from(right)),
  );
  count(paths.length);
  for (const path of paths) {
    text(path);
    text(image.packages[path].artifact_hash);
  }
  image.hash = hash.digest("hex");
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
    archive.artifact = JSON.parse(
      JSON.stringify(decodePackageBinary(archive.artifact), (_key, value) => {
        if (
          value &&
          typeof value === "object" &&
          "raw" in value &&
          Object.keys(value).length === 1
        ) {
          const number = Number(value.raw);
          if (Number.isSafeInteger(number)) return number;
        }
        return value;
      }),
    );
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
