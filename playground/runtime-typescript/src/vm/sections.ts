import { fail, type JsonValue } from "./json";

export interface SectionOperands {
  readonly inputs: readonly (readonly [number, number])[];
  readonly outputs: readonly number[];
  readonly release: readonly number[];
  readonly releaseBefore: readonly number[];
}

class SectionReader {
  private position = 1;

  constructor(
    private readonly bytes: Uint8Array,
    private readonly path: string,
  ) {
    if (bytes[0] !== 1) fail("invalid binary section version", path);
  }

  word(): number {
    let value = 0;
    for (let index = 0; index < 5; index++) {
      const byte = this.bytes[this.position++];
      if (byte === undefined || (index === 4 && byte > 15))
        fail("invalid binary section u32", this.path);
      value += (byte & 127) * 2 ** (index * 7);
      if (byte < 128) {
        if (index !== 0 && byte === 0) fail("noncanonical binary section u32", this.path);
        return value;
      }
    }
    return fail("invalid binary section u32", this.path);
  }

  count(words: number): number {
    const count = this.word();
    if (count > Math.floor((this.bytes.length - this.position) / words))
      fail("binary section count exceeds remaining payload", this.path);
    return count;
  }

  finish(): void {
    if (this.position !== this.bytes.length)
      fail("unexpected trailing binary section data", this.path);
  }
}

function reader(value: JsonValue, path: string): SectionReader {
  if (typeof value !== "string") fail("expected base64 binary section", path);
  let decoded: string;
  try {
    decoded = atob(value);
    if (btoa(decoded) !== value) fail("binary section requires canonical base64", path);
  } catch {
    return fail("invalid binary section base64", path);
  }
  return new SectionReader(
    Uint8Array.from(decoded, (character) => character.charCodeAt(0)),
    path,
  );
}

export function wordSection(value: JsonValue | undefined, path: string): Uint32Array {
  if (value === undefined || value === null) return new Uint32Array();
  const section = reader(value, path);
  const words = new Uint32Array(section.count(4) * 4);
  for (let i = 0; i < words.length; i++) words[i] = section.word();
  section.finish();
  return words;
}

export function operandSection(value: JsonValue | undefined, path: string): SectionOperands[] {
  if (value === undefined || value === null) return [];
  const section = reader(value, path);
  const records = new Array<SectionOperands>(section.count(4));
  for (let i = 0; i < records.length; i++) {
    const inputs = new Array<readonly [number, number]>(section.count(2));
    for (let j = 0; j < inputs.length; j++) {
      const kind = section.word();
      if (kind > 255) fail("invalid binary operand kind", path);
      inputs[j] = [kind, section.word()];
    }
    const lists: number[][] = [];
    for (let j = 0; j < 3; j++) {
      const values = new Array<number>(section.count(1));
      for (let k = 0; k < values.length; k++) values[k] = section.word();
      lists.push(values);
    }
    records[i] = { inputs, outputs: lists[0]!, release: lists[1]!, releaseBefore: lists[2]! };
  }
  section.finish();
  return records;
}
