import { PACKAGE_BINARY_MAGIC, PACKAGE_BINARY_SCHEMA } from "./contract.generated";
import { fail, JsonNumber, parseJsonValue, type JsonValue } from "./json";

type Shape = string | readonly ["pointer" | "slice", Shape];
interface Schema {
  readonly sections: readonly (readonly [string, Shape])[];
  readonly records: Readonly<Record<string, readonly (readonly [string, Shape, boolean])[]>>;
}
const schema = PACKAGE_BINARY_SCHEMA as unknown as Schema;
const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

class Reader {
  private at = 0;
  constructor(
    private readonly data: Uint8Array,
    private readonly strings: readonly string[],
  ) {}

  word(bits = 64): bigint {
    let value = 0n;
    for (let index = 0; index < 10; index++) {
      const byte = this.data[this.at++];
      if (byte === undefined || (index === 9 && byte > 1))
        fail("invalid binary integer", "package");
      value |= BigInt(byte & 127) << BigInt(index * 7);
      if (byte < 128) {
        if ((index > 0 && byte === 0) || value >> BigInt(bits) !== 0n)
          fail("invalid binary integer width", "package");
        return value;
      }
    }
    return fail("invalid binary integer", "package");
  }

  bytes(length: number): Uint8Array {
    if (length > this.data.length - this.at) fail("binary length exceeds section", "package");
    const bytes = this.data.subarray(this.at, this.at + length);
    this.at += length;
    return bytes;
  }

  raw(): Uint8Array | null {
    const count = Number(this.word(32));
    return count === 0 ? null : this.bytes(count - 1);
  }

  read(shape: Shape, depth = 0): JsonValue {
    if (depth > 128) fail("binary package nesting exceeds limit", "package");
    if (typeof shape !== "string") {
      if (shape[0] === "pointer")
        return this.word(1) === 0n ? null : this.read(shape[1], depth + 1);
      const count = Number(this.word(32));
      if (count === 0) return null;
      if (count - 1 > this.data.length - this.at) fail("binary count exceeds section", "package");
      return Array.from({ length: count - 1 }, () => this.read(shape[1], depth + 1));
    }
    if (shape === "string") {
      const value = this.strings[Number(this.word(32))];
      if (value === undefined) fail("invalid binary string index", "package");
      return value;
    }
    if (shape === "bool") return this.word(1) !== 0n;
    if (shape === "raw" || shape === "section" || shape === "bytes") {
      const bytes = this.raw();
      if (shape === "bytes" && !bytes?.length) fail("empty byte string", "package");
      if (bytes === null) return null;
      if (shape === "raw") return parseJsonValue(bytes);
      let text = "";
      for (let i = 0; i < bytes.length; i += 8192)
        text += String.fromCharCode(...bytes.subarray(i, i + 8192));
      return btoa(text);
    }
    if (/^[iu][0-9]+$/.test(shape)) {
      const bits = Number(shape.slice(1));
      let value = this.word(shape[0] === "i" ? 64 : bits);
      if (shape[0] === "i") {
        value = (value >> 1n) ^ -(value & 1n);
        if (value < -(1n << BigInt(bits - 1)) || value >= 1n << BigInt(bits - 1))
          fail("binary signed integer overflow", "package");
      }
      return new JsonNumber(String(value));
    }
    const fields = schema.records[shape];
    if (!fields) fail("unknown binary record", "package");
    const mask = this.word();
    if (mask >> BigInt(fields.length) !== 0n) fail("invalid binary field mask", "package");
    const value: Record<string, JsonValue> = Object.create(null);
    fields.forEach(([name, field, optional], index) => {
      if ((mask & (1n << BigInt(index))) !== 0n) value[name] = this.read(field, depth + 1);
      else if (!optional) fail("missing binary record field", "package");
    });
    return value;
  }

  pool(): string[] {
    const count = Number(this.word(32));
    if (count > this.data.length - this.at) fail("invalid binary string count", "package");
    return Array.from({ length: count }, () => {
      const bytes = this.bytes(Number(this.word(32)));
      try {
        return utf8.decode(bytes);
      } catch {
        return fail("invalid binary UTF-8", "package");
      }
    });
  }

  finish(): void {
    if (this.at !== this.data.length) fail("trailing binary package data", "package");
  }
}

export function decodePackageBinary(text: string): Record<string, JsonValue> {
  let bytes: Uint8Array;
  try {
    const raw = atob(text);
    if (btoa(raw) !== text) fail("noncanonical package base64", "package");
    bytes = Uint8Array.from(raw, (c) => c.charCodeAt(0));
  } catch {
    return fail("invalid package base64", "package");
  }
  if (bytes.length < 8 || !PACKAGE_BINARY_MAGIC.every((byte, i) => byte === bytes[i]))
    fail("invalid binary package version", "package");
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const count = view.getUint32(4, true);
  if (count !== schema.sections.length + 1 || 8 + count * 8 > bytes.length)
    fail("invalid package section directory", "package");
  let at = 8 + count * 8;
  const sections: Uint8Array[] = [];
  for (let i = 0; i < count; i++) {
    const id = view.getUint32(8 + i * 8, true),
      size = view.getUint32(12 + i * 8, true);
    if (id !== i || size > bytes.length - at) fail("invalid package section boundary", "package");
    sections.push(bytes.subarray(at, at + size));
    at += size;
  }
  if (at !== bytes.length) fail("trailing package sections", "package");
  const pool = new Reader(sections[0]!, []),
    strings = pool.pool();
  pool.finish();
  const artifact: Record<string, JsonValue> = Object.create(null);
  schema.sections.forEach(([name, shape], index) => {
    const reader = new Reader(sections[index + 1]!, strings);
    const value = reader.read(shape);
    if (value !== null) artifact[name] = value;
    reader.finish();
  });
  return artifact;
}

/** Produces the same package representation used by the Go image writer. */
export function encodePackageBinary(artifact: Record<string, unknown>): string {
  let data: number[] = [];
  const strings: string[] = [],
    indexes = new Map<string, number>();
  const word = (input: bigint) => {
    let value = input;
    while (value >= 128n) {
      data.push(Number(value & 127n) | 128);
      value >>= 7n;
    }
    data.push(Number(value));
  };
  const raw = (bytes: Uint8Array | undefined) => {
    if (!bytes) {
      word(0n);
      return;
    }
    word(BigInt(bytes.length) + 1n);
    for (const byte of bytes) data.push(byte);
  };
  const integer = (value: unknown) =>
    value && typeof value === "object" && "raw" in value
      ? BigInt(String(value.raw))
      : BigInt((value ?? 0) as number | string | bigint);
  const constant = (value: unknown): string => {
    if (value && typeof value === "object") {
      if ("raw" in value && Object.keys(value).length === 1) return String(value.raw);
      if (Array.isArray(value)) return `[${value.map(constant).join(",")}]`;
      return `{${Object.entries(value)
        .map(([key, item]) => `${JSON.stringify(key)}:${constant(item)}`)
        .join(",")}}`;
    }
    return JSON.stringify(value) ?? "null";
  };
  const empty = (value: unknown) =>
    value === undefined ||
    value === null ||
    value === false ||
    value === "" ||
    value === 0 ||
    value === 0n ||
    (Array.isArray(value) && value.length === 0);
  const write = (shape: Shape, input: unknown): void => {
    if (typeof shape !== "string") {
      if (shape[0] === "pointer") {
        word(input === undefined || input === null ? 0n : 1n);
        if (input !== undefined && input !== null) write(shape[1], input);
      } else {
        if (input === undefined || input === null) {
          word(0n);
          return;
        }
        const values = input as unknown[];
        word(BigInt(values.length) + 1n);
        values.forEach((value) => write(shape[1], value));
      }
      return;
    }
    if (shape === "string") {
      const text = String(input ?? "");
      let index = indexes.get(text);
      if (index === undefined) {
        index = strings.length;
        strings.push(text);
        indexes.set(text, index);
      }
      word(BigInt(index));
      return;
    }
    if (shape === "bool") {
      word(input ? 1n : 0n);
      return;
    }
    if (shape === "section" || shape === "bytes") {
      const text = atob(String(input));
      raw(Uint8Array.from(text, (c) => c.charCodeAt(0)));
      return;
    }
    if (shape === "raw") {
      raw(input === undefined ? undefined : new TextEncoder().encode(constant(input)));
      return;
    }
    if (/^[iu][0-9]+$/.test(shape)) {
      const value = integer(input);
      word(shape[0] === "i" ? BigInt.asUintN(64, (value << 1n) ^ (value >> 63n)) : value);
      return;
    }
    const fields = schema.records[shape];
    if (!fields) fail("unknown binary record", "package");
    const value = (input ?? {}) as Record<string, unknown>;
    let mask = 0n;
    fields.forEach(([key, , optional], index) => {
      if (!optional || !empty(value[key])) mask |= 1n << BigInt(index);
    });
    word(mask);
    fields.forEach(([key, field], index) => {
      if ((mask & (1n << BigInt(index))) !== 0n) write(field, value[key]);
    });
  };
  const sections = schema.sections.map(([key, shape]) => {
    data = [];
    const input = artifact[key];
    if (Array.isArray(shape) && shape[0] === "slice" && empty(input)) word(0n);
    else write(shape, input);
    return Uint8Array.from(data);
  });
  data = [];
  word(BigInt(strings.length));
  const encoder = new TextEncoder();
  for (const text of strings) {
    const bytes = encoder.encode(text);
    word(BigInt(bytes.length));
    for (const byte of bytes) data.push(byte);
  }
  sections.unshift(Uint8Array.from(data));
  const header = 8 + sections.length * 8;
  const bytes = new Uint8Array(
    header + sections.reduce((total, section) => total + section.length, 0),
  );
  bytes.set(PACKAGE_BINARY_MAGIC);
  const view = new DataView(bytes.buffer);
  view.setUint32(4, sections.length, true);
  let at = header;
  sections.forEach((section, index) => {
    view.setUint32(8 + index * 8, index, true);
    view.setUint32(12 + index * 8, section.length, true);
    bytes.set(section, at);
    at += section.length;
  });
  let text = "";
  for (let i = 0; i < bytes.length; i += 8192)
    text += String.fromCharCode(...bytes.subarray(i, i + 8192));
  return btoa(text);
}
