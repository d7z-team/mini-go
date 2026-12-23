import type { RPCFailure, RPCWorkerStats } from "./protocol";
import {
  CONTRACT_PROTOCOL,
  ENDPOINT_PROTOCOL,
  FFI_PROTOCOL,
  FRAME_HEADER,
  FRAGMENT_HEADER,
} from "./protocol.generated";
import { deferred, type Deferred } from "../deferred";
import { EncodedValues, ValueEncoder, checkStringKind } from "./encoded";
import { CallObservation, type CallMetrics } from "./observation";
import type { RPCBindOptions, RPCContract, RPCMethod, RPCPublishOptions, RPCValue } from "./types";

const HELLO = 1;
const READY = 2;
const BIND = 3;
const CALL = 4;
const DECISION = 5;
const DROP = 6;
const CLOSE = 7;
const CANCEL = 8;
const RENEW = 10;
const RENEW_ACK = 11;
const ACCEPTED = 12;
const OFFER = 13;
const DONE = 14;
const DRAIN = 15;
const CREDIT = 16;
const LEASE_BINDING = 1;
const LEASE_OPERATION = 2;
const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

export function rawSize(n: number): number {
  return n + Math.max(1, Math.ceil((32 - Math.clz32(n)) / 7));
}
export function rawCapacity(space: number): number {
  let n = Math.max(0, space - 1);
  while (n && rawSize(n) > space) n--;
  return n;
}

export interface Limits {
  maxFrameBytes: number;
  maxMessageBytes: number;
  maxInFlightBytes: number;
  maxBindings: number;
  maxPendingCalls: number;
  maxPendingResults: number;
  maxPendingControls: number;
  maxResources: number;
  maxMethods: number;
  maxValueDepth: number;
  maxValueElements: number;
}

export const limits: Limits = {
  maxFrameBytes: 1 << 20,
  maxMessageBytes: 8 << 20,
  maxInFlightBytes: 16 << 20,
  maxBindings: 4096,
  maxPendingCalls: 1024,
  maxPendingResults: 1024,
  maxPendingControls: 4096,
  maxResources: 65536,
  maxMethods: 4096,
  maxValueDepth: 128,
  maxValueElements: 1_000_000,
};

interface ResourceReference {
  epoch: number;
  objectId: number;
  typeHash: string;
}

type WireData =
  | { kind: "nil" }
  | { kind: "bool"; value: boolean }
  | { kind: "int"; value: bigint }
  | { kind: "uint"; value: bigint }
  | { kind: "float"; value: number }
  | { kind: "complex"; value: readonly [number, number] }
  | { kind: "string"; value: string }
  | { kind: "bytes"; value: Uint8Array }
  | { kind: "slice"; value: readonly WireValue[] }
  | { kind: "map"; value: readonly { key: WireValue; value: WireValue }[] }
  | { kind: "struct"; value: readonly { id: number; value: WireValue }[] }
  | { kind: "optional"; value: WireValue }
  | { kind: "wireResource"; value: ResourceReference };

interface WireValue {
  type: string;
  data: WireData;
}

export type RPCResourceReference = ResourceReference;
export type RPCWireValue = WireValue;

interface WireCall {
  replyBytes: number;
  replyDepth: number;
  replyElements: number;
  slot: number;
  receiver?: ResourceReference;
  arguments: Uint8Array;
}

interface Frame {
  observation?: CallObservation;
  kind: number;
  protocol: string;
  limits?: Limits;
  leaseTtl: bigint;
  admissionTimeout: bigint;
  maxCallDuration: bigint;
  origin: string;
  id: number;
  targetId: number;
  binding: number;
  reply: boolean;
  epoch: number;
  contract?: RPCContract;
  affinityKey: string;
  labels: Record<string, string>;
  hops: bigint;
  call?: WireCall;
  reference?: ResourceReference;
  values: Uint8Array;
  accept: boolean;
  code: string;
  message: string;
  timeout: bigint;
  metadata: Record<string, string>;
  trailers: Record<string, string>;
  receivedBytes?: number;
}

export interface RPCFfiRequest {
  version: string;
  operation: string;
  target: string;
  lease: number;
  contract: RPCContract;
  affinityKey: string;
  labels: Record<string, string>;
  method: RPCMethod;
  receiver?: RPCResourceReference;
  payload: Uint8Array;
  resource?: RPCResourceReference;
  requestId: number;
  code: string;
  message: string;
  timeoutNanos: bigint;
}

export interface RPCFfiResponse {
  version?: string;
  operation?: string;
  lease?: number;
  requestId?: number;
  method?: RPCMethod;
  receiver?: RPCResourceReference;
  payload?: Uint8Array;
  code?: string;
  message?: string;
}

function canUseControlLane(message: Frame): boolean {
  if (message.kind === DONE) return message.values.length === 0;
  return [ACCEPTED, RENEW, RENEW_ACK, CANCEL, DECISION, DRAIN, CREDIT].includes(message.kind);
}

function frame(kind: number): Frame {
  return {
    kind,
    protocol: "",
    leaseTtl: 0n,
    admissionTimeout: 0n,
    maxCallDuration: 0n,
    origin: "",
    id: 0,
    targetId: 0,
    binding: 0,
    reply: false,
    epoch: 0,
    affinityKey: "",
    labels: {},
    hops: 0n,
    values: new Uint8Array(),
    accept: false,
    code: "",
    message: "",
    timeout: 0n,
    metadata: {},
    trailers: {},
  };
}

export class RPCError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly metadata: Readonly<Record<string, string>> = {},
    readonly trailers: Readonly<Record<string, string>> = {},
  ) {
    super(message);
    this.name = "RPCError";
  }
}

function status(reason: unknown, fallback = "unknown"): RPCError {
  if (reason instanceof RPCError) return reason;
  if (reason && typeof reason === "object") {
    const value = reason as Partial<RPCFailure>;
    return new RPCError(
      typeof value.code === "string" ? value.code : fallback,
      String(value.message ?? reason),
      value.metadata,
      value.trailers,
    );
  }
  return new RPCError(fallback, String(reason));
}

export class Encoder {
  constructor(readonly types?: ReadonlyMap<string, number>) {}
  private bytes = new Uint8Array(128);
  private length = 0;
  get byteLength(): number {
    return this.length;
  }

  private reserve(count: number): void {
    const needed = this.length + count;
    if (needed > limits.maxMessageBytes)
      throw new RPCError("resource_exhausted", "RPC encoded bytes limit exceeded");
    if (needed > this.bytes.byteLength) {
      const grown = new Uint8Array(
        Math.max(needed, Math.min(limits.maxMessageBytes, this.bytes.byteLength * 2)),
      );
      grown.set(this.bytes.subarray(0, this.length));
      this.bytes = grown;
    }
  }

  fixed(value: Uint8Array): void {
    this.reserve(value.byteLength);
    this.bytes.set(value, this.length);
    this.length += value.byteLength;
  }

  uint(input: number | bigint): void {
    if (
      (typeof input === "number" && (!Number.isSafeInteger(input) || input < 0)) ||
      (typeof input !== "number" &&
        (typeof input !== "bigint" || input < 0n || input > 0xffff_ffff_ffff_ffffn))
    )
      throw new RPCError("invalid_argument", "RPC unsigned integer is out of range");
    let needed = 10;
    if (limits.maxMessageBytes - this.length < 10) {
      needed = 1;
      if (typeof input === "number") {
        for (let value = input; value >= 128; value = Math.floor(value / 128)) needed++;
      } else {
        for (let value = input; value >= 128n; value >>= 7n) needed++;
      }
    }
    this.reserve(needed);
    if (typeof input === "number") {
      let value = input;
      while (value >= 128) {
        this.bytes[this.length++] = value % 128 | 128;
        value = Math.floor(value / 128);
      }
      this.bytes[this.length++] = value;
      return;
    }
    let value = input;
    while (value >= 128n) {
      this.bytes[this.length++] = Number(value & 127n) | 128;
      value >>= 7n;
    }
    this.bytes[this.length++] = Number(value);
  }

  int(value: bigint): void {
    if (value < -(1n << 63n) || value >= 1n << 63n)
      throw new RPCError("invalid_argument", "RPC signed integer is out of range");
    this.uint((value << 1n) ^ (value >> 63n));
  }

  bool(value: boolean): void {
    this.reserve(1);
    this.bytes[this.length++] = value ? 1 : 0;
  }

  raw(value: Uint8Array): void {
    this.uint(value.byteLength);
    this.fixed(value);
  }

  string(value: string): void {
    if (/[\uD800-\uDFFF]/u.test(value)) throw new TypeError("invalid UTF-16 string");
    this.raw(textEncoder.encode(value));
  }
  type(value: string): void {
    if (!this.types) {
      this.string(value);
      return;
    }
    const slot = this.types.get(value);
    if (slot === undefined)
      throw new RPCError("invalid_argument", "RPC type is not in the binding schema");
    this.uint(slot);
  }

  float(value: number): void {
    const bytes = new Uint8Array(8);
    new DataView(bytes.buffer).setFloat64(0, value, true);
    this.fixed(bytes);
  }

  result(): Uint8Array {
    return this.bytes.slice(0, this.length);
  }
}

export class Decoder {
  private offset = 0;

  constructor(
    private readonly data: Uint8Array,
    limit: number,
    private readonly types?: readonly string[],
  ) {
    Decoder.checkSize(data, limit);
  }

  static checkSize(data: Uint8Array, limit: number): void {
    if (data.byteLength > limit) throw new RPCError("protocol", "RPC payload byte limit exceeded");
  }

  get remaining(): number {
    return this.data.byteLength - this.offset;
  }
  get position(): number {
    return this.offset;
  }
  type(): string {
    if (!this.types) return this.string();
    const type = this.types[this.number()];
    if (type === undefined)
      throw new RPCError("protocol", "RPC type slot is not in the binding schema");
    return type;
  }

  done(): void {
    if (this.remaining !== 0) throw new RPCError("protocol", "trailing RPC bytes");
  }

  fixed(count: number): Uint8Array {
    if (!Number.isSafeInteger(count) || count < 0 || count > this.remaining)
      throw new RPCError("protocol", "truncated RPC payload");
    const result = this.data.subarray(this.offset, this.offset + count);
    this.offset += count;
    return result;
  }

  uint(): bigint {
    let value = 0n;
    for (let index = 0; index < 10; index++) {
      if (!this.remaining) throw new RPCError("protocol", "truncated RPC varint");
      const byte = this.data[this.offset];
      if (byte === undefined) throw new RPCError("protocol", "truncated RPC varint");
      this.offset++;
      if (index === 9 && byte > 1) throw new RPCError("protocol", "overflowing RPC varint");
      value |= BigInt(byte & 127) << BigInt(index * 7);
      if (byte < 128) {
        if (index !== 0 && byte === 0) throw new RPCError("protocol", "non-canonical RPC varint");
        return value;
      }
    }
    throw new RPCError("protocol", "overflowing RPC varint");
  }

  number(): number {
    const value = this.uint();
    if (value > BigInt(Number.MAX_SAFE_INTEGER))
      throw new RPCError("protocol", "RPC identity exceeds JavaScript capacity");
    return Number(value);
  }

  int(): bigint {
    const value = this.uint();
    return (value >> 1n) ^ -(value & 1n);
  }

  bool(): boolean {
    const value = this.fixed(1)[0];
    if (value === undefined) throw new RPCError("protocol", "truncated RPC bool");
    if (value > 1) throw new RPCError("protocol", "invalid RPC bool");
    return value === 1;
  }

  rawView(): Uint8Array {
    return this.fixed(this.number());
  }

  bytes(): Uint8Array {
    return new Uint8Array(this.rawView());
  }

  string(): string {
    try {
      return textDecoder.decode(this.rawView());
    } catch {
      throw new RPCError("protocol", "invalid RPC UTF-8");
    }
  }

  float(): number {
    const bytes = this.fixed(8);
    return new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength).getFloat64(0, true);
  }

  count(limit: number): number {
    const value = this.number();
    if (value > limit || value > this.remaining)
      throw new RPCError("protocol", "RPC element limit exceeded");
    return value;
  }
}

function encodeMethod(encoder: Encoder, method: RPCMethod): void {
  encoder.string(method.id);
  encoder.string(method.service);
  encoder.string(method.name);
  encoder.string(method.contractHash);
  encoder.string(method.resourceTypeHash);
  encoder.bool(Boolean(method.final));
}

function decodeMethod(decoder: Decoder): RPCMethod {
  return {
    id: decoder.string(),
    service: decoder.string(),
    name: decoder.string(),
    contractHash: decoder.string(),
    resourceTypeHash: decoder.string(),
    final: decoder.bool(),
  };
}

function encodeReference(encoder: Encoder, reference?: ResourceReference): void {
  encoder.bool(Boolean(reference));
  if (!reference) return;
  encoder.uint(reference.epoch);
  encoder.uint(reference.objectId);
  encoder.string(reference.typeHash);
}

function decodeReference(decoder: Decoder): ResourceReference | undefined {
  if (!decoder.bool()) return;
  const reference = {
    epoch: decoder.number(),
    objectId: decoder.number(),
    typeHash: decoder.string(),
  };
  if (!reference.epoch || !reference.objectId || reference.typeHash.length !== 64)
    throw new RPCError("protocol", "invalid RPC resource reference");
  return reference;
}

const emptyMethod: RPCMethod = {
  id: "",
  service: "",
  name: "",
  contractHash: "",
  resourceTypeHash: "",
};

export function decodeRPCFfiRequest(payload: Uint8Array): RPCFfiRequest {
  const decoder = new Decoder(payload, limits.maxMessageBytes);
  const version = decoder.string();
  const operation = decoder.string();
  const target = decoder.string();
  const lease = decoder.number();
  const protocol = decoder.string();
  const count = decoder.count(limits.maxMethods);
  const methods: RPCMethod[] = [];
  for (let index = 0; index < count; index++) methods.push(decodeMethod(decoder));
  const typeCount = decoder.count(limits.maxMethods),
    valueTypes: string[] = [];
  for (let i = 0; i < typeCount; i++) valueTypes.push(decoder.string());
  const affinityKey = decoder.string();
  const labelCount = decoder.count(limits.maxMethods);
  const labels: Record<string, string> = {};
  for (let index = 0; index < labelCount; index++) {
    const key = decoder.string();
    if (!key || Object.hasOwn(labels, key)) throw new RPCError("protocol", "invalid RPC labels");
    labels[key] = decoder.string();
  }
  const method = decodeMethod(decoder);
  const receiver = decodeReference(decoder);
  const payloadBytes = decoder.bytes();
  const resource = decodeReference(decoder);
  const requestId = decoder.number();
  const code = decoder.string();
  const message = decoder.string();
  const timeoutNanos = decoder.int();
  const result: RPCFfiRequest = {
    version,
    operation,
    target,
    lease,
    contract: { protocol: protocol as RPCContract["protocol"], methods, valueTypes },
    affinityKey,
    labels,
    method,
    payload: payloadBytes,
    requestId,
    code,
    message,
    timeoutNanos,
  };
  if (receiver) result.receiver = receiver;
  if (resource) result.resource = resource;
  decoder.done();
  return result;
}

export function encodeRPCFfiResponse(response: RPCFfiResponse): Uint8Array {
  const encoder = new Encoder();
  encoder.string(response.version ?? FFI_PROTOCOL);
  encoder.string(response.operation ?? "");
  encoder.uint(response.lease ?? 0);
  encoder.uint(response.requestId ?? 0);
  encodeMethod(encoder, response.method ?? emptyMethod);
  encodeReference(encoder, response.receiver);
  encoder.raw(response.payload ?? new Uint8Array());
  encoder.string(response.code ?? "");
  encoder.string(response.message ?? "");
  return encoder.result();
}

function limitValues(value: Limits): number[] {
  return [
    value.maxFrameBytes,
    value.maxMessageBytes,
    value.maxInFlightBytes,
    value.maxBindings,
    value.maxPendingCalls,
    value.maxPendingResults,
    value.maxPendingControls,
    value.maxResources,
    value.maxMethods,
    value.maxValueDepth,
    value.maxValueElements,
  ];
}

interface WireTimeout {
  nanos: bigint;
  started: number;
  start: number;
  end: number;
}

function encodeFrame(value: Frame, limit: number, timeout?: WireTimeout): Uint8Array {
  const encoder = new Encoder();
  encoder.fixed(FRAME_HEADER);
  encoder.uint(value.kind);
  encoder.string(value.origin);
  encoder.uint(value.id);
  encoder.uint(value.targetId);
  encoder.uint(value.binding);
  encoder.bool(value.reply);
  if (value.reply) {
    encoder.string(value.code);
    encoder.string(value.message);
    encoder.uint(value.epoch);
    encoder.int(value.leaseTtl);
    encoder.raw(value.values);
    encodeMetadata(encoder, value.metadata);
    encodeMetadata(encoder, value.trailers);
  } else {
    switch (value.kind) {
      case HELLO:
        encoder.string(value.protocol);
        encoder.bool(Boolean(value.limits));
        if (value.limits) for (const item of limitValues(value.limits)) encoder.uint(item);
        encoder.int(value.leaseTtl);
        encoder.int(value.admissionTimeout);
        encoder.int(value.maxCallDuration);
        break;
      case BIND: {
        encoder.bool(Boolean(value.contract));
        if (value.contract) {
          encoder.string(value.contract.protocol);
          encoder.uint(value.contract.methods.length);
          for (const method of value.contract.methods) encodeMethod(encoder, method);
          encoder.uint(value.contract.valueTypes?.length ?? 0);
          for (const typ of value.contract.valueTypes ?? []) encoder.string(typ);
        }
        encoder.string(value.affinityKey);
        const labels = Object.entries(value.labels).sort(([a], [b]) =>
          compareBytes(textEncoder.encode(a), textEncoder.encode(b)),
        );
        encoder.uint(labels.length);
        for (const [key, label] of labels) {
          encoder.string(key);
          encoder.string(label);
        }
        encoder.int(value.hops);
        break;
      }
      case CALL:
        encoder.bool(Boolean(value.call));
        if (value.call) {
          encoder.uint(value.call.slot);
          encodeReference(encoder, value.call.receiver);
          encoder.raw(value.call.arguments);
        }
        break;
      case DECISION:
        encoder.bool(value.accept);
        break;
      case DROP:
        encodeReference(encoder, value.reference);
        break;
      case RENEW:
        encoder.raw(value.values);
        break;
    }
    if (![HELLO, READY, CANCEL, DRAIN, CREDIT].includes(value.kind)) {
      if (timeout) timeout.start = encoder.byteLength;
      encoder.int(value.timeout);
      if (timeout) timeout.end = encoder.byteLength;
    }
    if (value.kind === CALL) {
      encodeMetadata(encoder, value.metadata);
      encoder.uint(value.call?.replyBytes ?? 0);
      if (value.call?.replyBytes) {
        encoder.uint(value.call.replyDepth);
        encoder.uint(value.call.replyElements);
      }
    }
  }
  const result = encoder.result();
  if (result.byteLength > limit)
    throw new RPCError("resource_exhausted", "RPC frame message limit exceeded");
  return result;
}

function decodeFrame(payload: Uint8Array): Frame {
  const decoder = new Decoder(payload, limits.maxMessageBytes);
  if (!equalBytes(decoder.fixed(FRAME_HEADER.length), FRAME_HEADER))
    throw new RPCError("protocol", "invalid RPC frame header");
  const value = frame(decoder.number());
  value.origin = decoder.string();
  value.id = decoder.number();
  value.targetId = decoder.number();
  value.binding = decoder.number();
  value.reply = decoder.bool();
  if (value.reply) {
    value.code = decoder.string();
    value.message = decoder.string();
    value.epoch = decoder.number();
    value.leaseTtl = decoder.int();
    value.values = decoder.bytes();
    value.metadata = decodeMetadata(decoder);
    value.trailers = decodeMetadata(decoder);
  } else {
    switch (value.kind) {
      case HELLO:
        value.protocol = decoder.string();
        if (decoder.bool()) {
          value.limits = {
            maxFrameBytes: decoder.number(),
            maxMessageBytes: decoder.number(),
            maxInFlightBytes: decoder.number(),
            maxBindings: decoder.number(),
            maxPendingCalls: decoder.number(),
            maxPendingResults: decoder.number(),
            maxPendingControls: decoder.number(),
            maxResources: decoder.number(),
            maxMethods: decoder.number(),
            maxValueDepth: decoder.number(),
            maxValueElements: decoder.number(),
          };
        }
        value.leaseTtl = decoder.int();
        value.admissionTimeout = decoder.int();
        value.maxCallDuration = decoder.int();
        break;
      case BIND: {
        if (decoder.bool()) {
          const protocol = decoder.string() as RPCContract["protocol"];
          const count = decoder.count(limits.maxMethods);
          const methods: RPCMethod[] = [];
          for (let i = 0; i < count; i++) methods.push(decodeMethod(decoder));
          const typeCount = decoder.count(limits.maxMethods),
            valueTypes: string[] = [];
          for (let i = 0; i < typeCount; i++) valueTypes.push(decoder.string());
          value.contract = { protocol, methods, valueTypes };
        }
        value.affinityKey = decoder.string();
        const count = decoder.count(limits.maxMethods);
        for (let i = 0; i < count; i++) {
          const key = decoder.string();
          if (!key || Object.hasOwn(value.labels, key))
            throw new RPCError("protocol", "invalid RPC labels");
          value.labels[key] = decoder.string();
        }
        value.hops = decoder.int();
        break;
      }
      case CALL:
        if (decoder.bool()) {
          const call: WireCall = {
            slot: decoder.number(),
            replyBytes: 0,
            replyDepth: 0,
            replyElements: 0,
            arguments: new Uint8Array(),
          };
          const receiver = decodeReference(decoder);
          if (receiver) call.receiver = receiver;
          call.arguments = decoder.bytes();
          value.call = call;
        }
        break;
      case DECISION:
        value.accept = decoder.bool();
        break;
      case DROP: {
        const reference = decodeReference(decoder);
        if (reference) value.reference = reference;
        break;
      }
      case RENEW:
        value.values = decoder.bytes();
        break;
      case READY:
      case CANCEL:
      case CLOSE:
      case DRAIN:
      case CREDIT:
        break;
      default:
        throw new RPCError("protocol", "unknown RPC frame kind");
    }
    if (![HELLO, READY, CANCEL, DRAIN, CREDIT].includes(value.kind)) value.timeout = decoder.int();
    if (value.kind === CALL) {
      value.metadata = decodeMetadata(decoder);
      if (value.call) {
        value.call.replyBytes = decoder.number();
        if (value.call.replyBytes) {
          value.call.replyDepth = decoder.number();
          value.call.replyElements = decoder.number();
        }
      }
    }
  }
  decoder.done();
  if (!value.origin || value.origin.length > 64)
    throw new RPCError("protocol", "invalid RPC frame origin");
  return value;
}

function encodeMetadata(encoder: Encoder, metadata: Readonly<Record<string, string>>): void {
  const entries = Object.entries(metadata).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  let bytes = 0;
  if (entries.length > 64)
    throw new RPCError("resource_exhausted", "RPC metadata entry limit exceeded");
  encoder.uint(entries.length);
  for (const [key, value] of entries) {
    if (!/^[a-z0-9._-]+$/.test(key) || typeof value !== "string" || /[\uD800-\uDFFF]/u.test(value))
      throw new RPCError("invalid_argument", "invalid RPC metadata");
    bytes += textEncoder.encode(key).byteLength + textEncoder.encode(value).byteLength;
    encoder.string(key);
    encoder.string(value);
  }
  if (bytes > 16 * 1024)
    throw new RPCError("resource_exhausted", "RPC metadata byte limit exceeded");
}

function decodeMetadata(decoder: Decoder): Record<string, string> {
  const count = decoder.count(64);
  const result: Record<string, string> = {};
  let bytes = 0;
  for (let i = 0; i < count; i++) {
    const key = decoder.string(),
      value = decoder.string();
    bytes += textEncoder.encode(key).byteLength + textEncoder.encode(value).byteLength;
    if (!/^[a-z0-9._-]+$/.test(key) || Object.hasOwn(result, key) || bytes > 16 * 1024)
      throw new RPCError("protocol", "invalid RPC metadata");
    result[key] = value;
  }
  return result;
}

function equalBytes(left: Uint8Array, right: Uint8Array): boolean {
  return (
    left.byteLength === right.byteLength && left.every((value, index) => value === right[index])
  );
}

function encodeValue(
  encoder: Encoder,
  value: WireValue,
  depth: number,
  budget: { value: number },
): void {
  if (depth > limits.maxValueDepth || --budget.value < 0)
    throw new RPCError("resource_exhausted", "RPC value limit exceeded");
  encoder.type(value.type);
  checkStringKind(value.type, value.data.kind);
  switch (value.data.kind) {
    case "nil":
      encoder.uint(0);
      break;
    case "bool":
      encoder.uint(1);
      encoder.bool(value.data.value);
      break;
    case "int":
      encoder.uint(2);
      encoder.int(value.data.value);
      break;
    case "uint":
      encoder.uint(3);
      encoder.uint(value.data.value);
      break;
    case "float":
      encoder.uint(4);
      encoder.float(value.data.value);
      break;
    case "complex":
      encoder.uint(5);
      encoder.float(value.data.value[0]);
      encoder.float(value.data.value[1]);
      break;
    case "string":
      encoder.uint(6);
      encoder.string(value.data.value);
      break;
    case "bytes":
      encoder.uint(7);
      encoder.raw(value.data.value);
      break;
    case "slice":
      encoder.uint(8);
      encoder.uint(value.data.value.length);
      for (const item of value.data.value)
        encodeValue(encoder, item as WireValue, depth + 1, budget);
      break;
    case "map": {
      encoder.uint(9);
      encoder.uint(value.data.value.length);
      const entries = value.data.value.map((entry) => {
        const key = new Encoder(encoder.types);
        encodeValue(key, entry.key as WireValue, depth + 1, budget);
        return { key: key.result(), value: entry.value as WireValue };
      });
      entries.sort((left, right) => compareBytes(left.key, right.key));
      for (const entry of entries) {
        encoder.fixed(entry.key);
        encodeValue(encoder, entry.value, depth + 1, budget);
      }
      break;
    }
    case "struct":
      encoder.uint(10);
      encoder.uint(value.data.value.length);
      for (const field of [...value.data.value].sort((left, right) => left.id - right.id)) {
        encoder.uint(field.id);
        encodeValue(encoder, field.value as WireValue, depth + 1, budget);
      }
      break;
    case "optional":
      encoder.uint(11);
      encodeValue(encoder, value.data.value as WireValue, depth + 1, budget);
      break;
    case "wireResource":
      encoder.uint(12);
      encoder.uint(value.data.value.epoch);
      encoder.uint(value.data.value.objectId);
      encoder.string(value.data.value.typeHash);
      break;
  }
}

export function compareBytes(left: Uint8Array, right: Uint8Array): number {
  for (let index = 0; index < Math.min(left.byteLength, right.byteLength); index++) {
    const leftByte = left[index];
    const rightByte = right[index];
    if (leftByte === undefined || rightByte === undefined)
      throw new RPCError("internal", "byte comparison index is unavailable");
    if (leftByte !== rightByte) return leftByte - rightByte;
  }
  return left.byteLength - right.byteLength;
}

function encodeValues(values: readonly WireValue[], schema?: Schema): Uint8Array {
  const encoder = new Encoder(schema?.slots);
  encoder.uint(values.length);
  const budget = { value: limits.maxValueElements };
  for (const value of values) encodeValue(encoder, value, 0, budget);
  const result = encoder.result();
  if (result.byteLength > limits.maxMessageBytes)
    throw new RPCError("resource_exhausted", "RPC encoded bytes limit exceeded");
  return result;
}

export function encodeRPCWireValues(values: readonly RPCWireValue[]): Uint8Array {
  return encodeValues(values);
}

function decodeValue(decoder: Decoder, depth: number, budget: { value: number }): WireValue {
  if (depth > limits.maxValueDepth || --budget.value < 0)
    throw new RPCError("protocol", "RPC value limit exceeded");
  const type = decoder.type();
  if (!type) throw new RPCError("protocol", "RPC value has no type");
  const kind = decoder.number();
  checkStringKind(type, kind);
  switch (kind) {
    case 0:
      return { type, data: { kind: "nil" } };
    case 1:
      return { type, data: { kind: "bool", value: decoder.bool() } };
    case 2:
      return { type, data: { kind: "int", value: decoder.int() } };
    case 3:
      return { type, data: { kind: "uint", value: decoder.uint() } };
    case 4:
      return { type, data: { kind: "float", value: decoder.float() } };
    case 5:
      return { type, data: { kind: "complex", value: [decoder.float(), decoder.float()] } };
    case 6:
      return { type, data: { kind: "string", value: decoder.string() } };
    case 7:
      return { type, data: { kind: "bytes", value: decoder.bytes() } };
    case 8: {
      const count = decoder.count(budget.value);
      const value: WireValue[] = [];
      for (let index = 0; index < count; index++)
        value.push(decodeValue(decoder, depth + 1, budget));
      return { type, data: { kind: "slice", value } };
    }
    case 9: {
      const count = decoder.count(Math.floor(budget.value / 2));
      const value: Array<{ key: WireValue; value: WireValue }> = [];
      for (let index = 0; index < count; index++)
        value.push({
          key: decodeValue(decoder, depth + 1, budget),
          value: decodeValue(decoder, depth + 1, budget),
        });
      return { type, data: { kind: "map", value } };
    }
    case 10: {
      const count = decoder.count(budget.value);
      const value: Array<{ id: number; value: WireValue }> = [];
      const seen = new Set<number>();
      for (let index = 0; index < count; index++) {
        const id = decoder.number();
        if (!id || seen.has(id))
          throw new RPCError("protocol", "invalid or duplicate RPC field ID");
        seen.add(id);
        value.push({ id, value: decodeValue(decoder, depth + 1, budget) });
      }
      return { type, data: { kind: "struct", value } };
    }
    case 11:
      return { type, data: { kind: "optional", value: decodeValue(decoder, depth + 1, budget) } };
    case 12: {
      const reference = {
        epoch: decoder.number(),
        objectId: decoder.number(),
        typeHash: decoder.string(),
      };
      if (!reference.epoch || !reference.objectId || reference.typeHash.length !== 64)
        throw new RPCError("protocol", "invalid RPC resource value");
      return { type, data: { kind: "wireResource", value: reference } };
    }
    default:
      throw new RPCError("protocol", "unknown RPC value kind");
  }
}

function decodeValues(payload: Uint8Array, schema?: Schema): WireValue[] {
  const decoder = new Decoder(payload, limits.maxMessageBytes, schema?.types);
  const count = decoder.count(limits.maxValueElements);
  const budget = { value: limits.maxValueElements };
  const result: WireValue[] = [];
  for (let index = 0; index < count; index++) result.push(decodeValue(decoder, 0, budget));
  decoder.done();
  return result;
}

export function decodeRPCWireValues(payload: Uint8Array): RPCWireValue[] {
  return decodeValues(payload);
}

function encodeLeaseTargets(
  bindings: readonly number[],
  operations: readonly number[],
): Uint8Array {
  const encoder = new Encoder();
  encoder.uint(bindings.length + operations.length);
  for (const id of bindings) {
    encoder.fixed(Uint8Array.of(LEASE_BINDING));
    encoder.uint(id);
  }
  for (const id of operations) {
    encoder.fixed(Uint8Array.of(LEASE_OPERATION));
    encoder.uint(id);
  }
  return encoder.result();
}

function decodeLeaseTargets(payload: Uint8Array): { bindings: number[]; operations: number[] } {
  const decoder = new Decoder(payload, limits.maxMessageBytes);
  const count = decoder.count(limits.maxPendingControls);
  const bindings: number[] = [];
  const operations: number[] = [];
  const seen = new Set<string>();
  for (let index = 0; index < count; index++) {
    const kind = decoder.fixed(1)[0];
    const id = decoder.number();
    const key = `${kind}:${id}`;
    if (!id || seen.has(key) || (kind !== LEASE_BINDING && kind !== LEASE_OPERATION))
      throw new RPCError("protocol", "invalid RPC lease target");
    seen.add(key);
    (kind === LEASE_BINDING ? bindings : operations).push(id);
  }
  decoder.done();
  return { bindings, operations };
}

export class Schema {
  readonly identity: string;
  readonly types: readonly string[] | undefined;
  readonly slots: ReadonlyMap<string, number> | undefined;
  constructor(types: readonly string[] = []) {
    if (types.length > limits.maxMethods)
      throw new RPCError("resource_exhausted", "RPC schema type limit exceeded");
    if (
      types.some((type) => !type || /[\uD800-\uDFFF]/u.test(type)) ||
      new Set(types).size !== types.length
    )
      throw new RPCError("invalid_argument", "invalid RPC schema vocabulary");
    this.identity = JSON.stringify(types);
    this.types = types.length ? [...types] : undefined;
    this.slots = types.length ? new Map(types.map((type, index) => [type, index])) : undefined;
  }
  encode(values: readonly RPCWireValue[]): Uint8Array {
    return encodeValues(values, this);
  }
  decode(payload: Uint8Array): RPCWireValue[] {
    return decodeValues(payload, this);
  }
  parse(payload: Uint8Array): EncodedValues {
    return EncodedValues.parse(this, payload);
  }
  encoder(count: number): ValueEncoder {
    return new ValueEncoder(this, count);
  }
  convert(values: EncodedValues): EncodedValues {
    return values.convert(this);
  }
}

class Assembly {
  clear(): void {
    this.messages.clear();
    this.bytes = 0;
  }
  private previous = 0;
  private readonly messages = new Map<number, { data: Uint8Array; received: number }>();
  private bytes = 0;

  push(payload: Uint8Array): Uint8Array | undefined {
    const decoder = new Decoder(payload, limits.maxFrameBytes);
    if (!equalBytes(decoder.fixed(FRAGMENT_HEADER.length), FRAGMENT_HEADER))
      throw new RPCError("protocol", "invalid RPC fragment header");
    const id = decoder.number();
    const total = decoder.number();
    const offset = decoder.number();
    if (!total || total > limits.maxMessageBytes || offset > total || !decoder.remaining)
      throw new RPCError("protocol", "invalid RPC fragment bounds");
    const bytes = decoder.fixed(decoder.remaining);
    if (bytes.byteLength > total - offset)
      throw new RPCError("protocol", "invalid RPC fragment bounds");
    if (id === 0) {
      if (offset !== 0 || bytes.byteLength !== total)
        throw new RPCError("protocol", "RPC control fragment must be complete");
      return bytes;
    }
    let message = this.messages.get(id);
    if (!message) {
      if (offset !== 0 || id !== this.previous + 1)
        throw new RPCError("protocol", "RPC fragment sequence is not strictly increasing");
      if (
        this.bytes + total > limits.maxInFlightBytes / 2 ||
        this.messages.size >= limits.maxPendingCalls
      )
        throw new RPCError("resource_exhausted", "RPC assembly limit exceeded");
      message = { data: new Uint8Array(total), received: 0 };
      this.messages.set(id, message);
      this.previous = id;
      this.bytes += total;
    }
    if (total !== message.data.byteLength || offset !== message.received)
      throw new RPCError("protocol", "RPC fragment is not contiguous");
    message.data.set(bytes, message.received);
    message.received += bytes.byteLength;
    if (message.received !== total) return;
    this.messages.delete(id);
    this.bytes -= total;
    return message.data;
  }
}

interface PendingRequest {
  control: boolean;
  kind: number;
  binding: number;
  operation: number | undefined;
  resolve(value: Frame): void;
  reject(reason: unknown): void;
  timer?: ReturnType<typeof setTimeout>;
}

interface OutgoingMessage {
  timeout?: WireTimeout;
  observation?: CallObservation;
  observedReady?: number;
  writeStarted?: number;
  wireBytes?: number;
  payload: Uint8Array;
  message: number;
  offset: number;
  control: boolean;
  exempt: boolean;
  kind: number;
  request: number;
}

interface OutboundBinding {
  args: number;
  slots: Map<string, number>;
  replies: Map<number, number>;
  wire: number;
  epoch: number;
  contract: RPCContract;
  draining: boolean;
  schema: Schema;
}

interface ClientResource {
  binding: number;
  reference: ResourceReference;
  active: boolean;
}

interface ClientResult {
  observation?: CallObservation;
  binding: number;
  call: number;
  resources: number[];
  final: boolean;
}

interface Publication {
  provider: number;
  contract: RPCContract;
  options: RPCPublishOptions;
  leases: number;
}

interface ProviderResource {
  local: number;
  reference: ResourceReference;
  active: boolean;
}

interface InboundBinding {
  publication: number;
  provider: number;
  providerName: string;
  contract: RPCContract;
  epoch: number;
  resources: Map<number, ProviderResource>;
  schema: Schema;
}

interface ProviderCompletion {
  observation?: CallObservation;
  binding: number;
  bytes?: number;
  delivered?: number[];
  result: Deferred<{
    values: readonly RPCValue[] | EncodedValues;
    error?: RPCFailure;
    metadata?: Readonly<Record<string, string>>;
    trailers?: Readonly<Record<string, string>>;
  }>;
  retained: Deferred<number[]>;
}

interface ResourceCompletion {
  result: Deferred<RPCFailure | undefined>;
}

export type RPCEndpointAction =
  | { kind: "callObserved"; event: import("./types").RPCCallEvent }
  | {
      kind: "providerCall";
      id: number;
      provider: number;
      resource?: number;
      method: string;
      arguments: RPCValue[];
      encoded: Uint8Array;
      valueTypes: readonly string[];
      peer: { identity: string; attributes: Record<string, string> };
      providerName: string;
      metadata: Readonly<Record<string, string>>;
      requestBytes: number;
      timeoutMs?: number;
    }
  | { kind: "providerCancel"; id: number }
  | { kind: "resourceClose"; id: number; resource: number };

export interface RPCEndpointOptions {
  observe?: boolean;
  leaseTtlMs?: number;
  admissionTimeoutMs?: number;
  maxCallDurationMs?: number;
}

export class RPCEndpoint {
  private readonly origin = Array.from(crypto.getRandomValues(new Uint8Array(16)), (value) =>
    value.toString(16).padStart(2, "0"),
  ).join("");
  private readonly readyState = deferred<void>();
  private readonly assembly = new Assembly();
  private readonly outgoingMessages: OutgoingMessage[] = [];
  private readonly sending = new Map<number, OutgoingMessage>();
  private outgoingBytes = 0;
  private controlBytes = 0;
  private retainedBytes = 0;
  private receivedBytes = 0;
  private readonly receiving = new Map<number, number>();
  private readonly outboundLimits: Limits = { ...limits };
  private peerCredit = 0;
  private peerRequest = 0;
  private activeDispatches = 0;
  private drainSent = false;
  private controlBurst = 0;
  private readonly actionsQueue: RPCEndpointAction[] = [];
  private readonly pending = new Map<number, PendingRequest>();
  private pendingData = 0;
  private pendingControls = 0;
  private readonly operations = new Map<number, number>();
  private readonly outboundBindings = new Map<number, OutboundBinding>();
  private readonly clientResources = new Map<number, ClientResource>();
  private readonly clientResults = new Map<number, ClientResult>();
  private readonly publications = new Map<number, Publication>();
  private readonly inboundBindings = new Map<number, InboundBinding>();
  private readonly providerCalls = new Map<number, ProviderCompletion>();
  private readonly resourceCloses = new Map<number, ResourceCompletion>();
  private readonly inboundOperations = new Set<number>();
  private readonly publicationWaiters = new Set<() => void>();
  private peer = "";
  private peerReady = false;
  private nextRequest = 1;
  private nextWireMessage = 0;
  private nextIdentity = 1;
  private nextBinding = 1;
  private nextEpoch = 1;
  private closed = false;
  private draining = false;
  private peerDraining = false;
  private maintenance?: ReturnType<typeof setInterval>;
  private readonly leaseTtlMs: number;
  private readonly admissionTimeoutMs: number;
  private readonly maxCallDurationMs: number | undefined;
  private readonly observe: boolean;

  constructor(
    options: RPCEndpointOptions,
    private readonly wake: () => void,
    private readonly fatal: (reason: unknown) => void,
  ) {
    for (const n of [options.leaseTtlMs, options.admissionTimeoutMs, options.maxCallDurationMs])
      if (n !== undefined && (!Number.isSafeInteger(n) || n <= 0))
        throw new RPCError("invalid_argument", "RPC timeouts must be positive integers");
    this.observe = options.observe === true;
    this.leaseTtlMs = options.leaseTtlMs ?? 60_000;
    this.admissionTimeoutMs = options.admissionTimeoutMs ?? 10_000;
    this.maxCallDurationMs = options.maxCallDurationMs;
    const hello = frame(HELLO);
    hello.protocol = ENDPOINT_PROTOCOL;
    hello.limits = limits;
    hello.leaseTtl = BigInt(this.leaseTtlMs) * 1_000_000n;
    hello.admissionTimeout = BigInt(this.admissionTimeoutMs) * 1_000_000n;
    hello.maxCallDuration = BigInt(this.maxCallDurationMs ?? 0) * 1_000_000n;
    this.send(hello);
  }

  get ready(): Promise<void> {
    return this.readyState.promise;
  }

  outgoing(): Array<{ id: number; payload: Uint8Array }> {
    // The transport asks only when the socket has room. Retain at most one
    // materialized fragment until sent() hands it to the socket.
    if (this.sending.size || !this.outgoingMessages.length) return [];
    let index = this.outgoingMessages.findIndex((message) => message.control);
    let blockedStart = false;
    const data = this.outgoingMessages.findIndex((message) => {
      if (message.control) return false;
      if (message.message || message.exempt) return true;
      const eligible = !blockedStart && message.payload.byteLength <= this.peerCredit;
      blockedStart = true;
      return eligible;
    });
    // A new reply must stay behind its ACCEPTED and returned credit. Fragments
    // already in progress may still interleave with queued controls.
    if (
      index < 0 ||
      (this.controlBurst >= 4 &&
        data >= 0 &&
        (data < index || this.outgoingMessages[data]!.offset > 0))
    )
      index = data;
    if (index < 0) return [];
    const message = this.outgoingMessages.splice(index, 1)[0]!;
    if (message.timeout) {
      // Only shorten the timeout varint. The encoded arguments belong to the queue.
      const { nanos, started, start, end } = message.timeout;
      delete message.timeout;
      const left = nanos - BigInt(Math.floor((performance.now() - started) * 1_000_000));
      if (left <= 0n) {
        if (message.control) this.controlBytes -= message.payload.byteLength;
        else this.outgoingBytes -= message.payload.byteLength;
        this.takePending(message.request)?.reject(
          new RPCError("deadline_exceeded", "RPC deadline exceeded"),
        );
        this.wake();
        return [];
      }
      const duration = new Encoder();
      duration.int(left);
      const encoded = duration.result();
      const saved = end - start - encoded.length;
      message.payload.set(encoded, start);
      if (saved > 0) {
        message.payload.copyWithin(end - saved, end);
        message.payload = message.payload.subarray(0, message.payload.length - saved);
        if (message.control) this.controlBytes -= saved;
        else this.outgoingBytes -= saved;
      }
    }
    const observed = message.observation,
      stage = observed?.start();
    observed?.end("queue", message.observedReady);
    if (message.control) this.controlBurst++;
    else {
      this.controlBurst = 0;
      if (!message.message) {
        if (!message.exempt) this.peerCredit -= message.payload.byteLength;
        message.message = ++this.nextWireMessage;
      }
    }
    const chunk = message.payload.subarray(
      message.offset,
      message.offset + this.outboundLimits.maxFrameBytes - 35,
    );
    const encoder = new Encoder();
    encoder.fixed(FRAGMENT_HEADER);
    encoder.uint(message.control ? 0 : message.message);
    encoder.uint(message.payload.byteLength);
    encoder.uint(message.offset);
    encoder.fixed(chunk);
    message.offset += chunk.byteLength;
    const id = this.allocateIdentity();
    this.sending.set(id, message);
    const payload = encoder.result();
    observed?.end("encode", stage);
    if (observed) {
      message.writeStarted = observed.start();
      message.wireBytes = payload.byteLength;
    }
    return [{ id, payload }];
  }

  sent(id: number): void {
    const message = this.sending.get(id);
    if (!message) return;
    this.sending.delete(id);
    const observed = message.observation;
    if (observed) {
      observed.end("write", message.writeStarted);
      observed.sentBytes += message.wireBytes ?? 0;
      message.observedReady = observed.start();
    }
    if (message.offset < message.payload.byteLength) this.outgoingMessages.push(message);
    else if (message.control) {
      this.controlBytes -= message.payload.byteLength;
      if (message.kind === DRAIN) this.drainSent = true;
    } else this.outgoingBytes -= message.payload.byteLength;
    if (observed && message.offset === message.payload.byteLength) {
      observed.waitStarted = observed.start();
      if (observed.event) {
        this.actionsQueue.push({
          kind: "callObserved",
          event: {
            ...observed.event,
            ...observed.metrics(),
            durationMs: performance.now() - observed.started,
          },
        });
        this.wake();
      }
    }
  }

  actions(): RPCEndpointAction[] {
    return this.actionsQueue.splice(0);
  }

  receive(fragment: Uint8Array): void {
    if (this.closed) return;
    try {
      const header = new Decoder(fragment, limits.maxFrameBytes);
      if (!equalBytes(header.fixed(FRAGMENT_HEADER.length), FRAGMENT_HEADER))
        throw new RPCError("protocol", "invalid RPC fragment header");
      const id = header.number(),
        total = header.number(),
        offset = header.number();
      if (id && !offset) {
        const prefix = new Decoder(header.fixed(header.remaining), limits.maxMessageBytes);
        if (!equalBytes(prefix.fixed(FRAME_HEADER.length), FRAME_HEADER))
          throw new RPCError("protocol", "invalid RPC frame header");
        const kind = prefix.number();
        prefix.string();
        const request = prefix.number();
        prefix.number();
        prefix.number();
        const reply = prefix.bool();
        if (!reply && [BIND, CALL, DROP, CLOSE].includes(kind)) {
          if (request <= this.peerRequest)
            throw new RPCError("protocol", "RPC request IDs are not increasing");
          this.peerRequest = request;
        }
        if (![HELLO, READY].includes(kind)) {
          if (total > limits.maxInFlightBytes / 2 - this.receivedBytes)
            throw new RPCError("resource_exhausted", "RPC receive byte budget exhausted");
          this.receivedBytes += total;
          this.receiving.set(id, total);
        }
      }
      const payload = this.assembly.push(fragment);
      if (!payload) return;
      const incoming = decodeFrame(payload);
      if (id === 0 && !canUseControlLane(incoming))
        throw new RPCError("protocol", "RPC data message on control channel");
      const received = this.receiving.get(id);
      this.receiving.delete(id);
      if (received !== undefined) incoming.receivedBytes = received;
      void this.handle(incoming)
        .finally(() => this.releaseIncoming(incoming))
        .catch((reason) => this.fail(reason));
    } catch (reason) {
      this.fail(reason);
    }
  }

  disconnect(): void {
    this.fail(new RPCError("unavailable", "RPC WebSocket disconnected"));
  }

  private allocateIdentity(): number {
    if (this.nextIdentity >= 0xffff_ffff)
      throw new RPCError("resource_exhausted", "RPC endpoint identity exhausted");
    return this.nextIdentity++;
  }

  private send(outgoing: Frame): void {
    if (this.closed) throw new RPCError("unavailable", "RPC endpoint is closed");
    outgoing.origin = this.origin;
    const stage = outgoing.observation?.start();
    const timeout =
      outgoing.timeout > 0n
        ? { nanos: outgoing.timeout, started: performance.now(), start: 0, end: 0 }
        : undefined;
    const payload = encodeFrame(outgoing, this.outboundLimits.maxMessageBytes, timeout);
    outgoing.observation?.end("encode", stage);
    const control =
      canUseControlLane(outgoing) && payload.byteLength <= this.outboundLimits.maxFrameBytes - 35;
    if (
      (!control &&
        this.outgoingBytes + this.retainedBytes + payload.byteLength >
          this.outboundLimits.maxInFlightBytes / 2) ||
      (control &&
        this.controlBytes + payload.byteLength >
          Math.min(limits.maxInFlightBytes, 32 * limits.maxFrameBytes))
    )
      throw new RPCError("resource_exhausted", "RPC outgoing byte limit exceeded");
    if (control) this.controlBytes += payload.byteLength;
    else this.outgoingBytes += payload.byteLength;
    this.outgoingMessages.push({
      payload,
      message: 0,
      offset: 0,
      control,
      exempt: [HELLO, READY].includes(outgoing.kind),
      kind: outgoing.kind,
      request: outgoing.id,
      ...(timeout ? { timeout } : {}),
      ...(outgoing.observation
        ? { observation: outgoing.observation, observedReady: outgoing.observation.start() }
        : {}),
    });
    this.wake();
  }

  private releaseIncoming(incoming: Frame): void {
    if (!incoming.receivedBytes || this.closed) return;
    const bytes = incoming.receivedBytes;
    delete incoming.receivedBytes;
    this.receivedBytes -= bytes;
    const credit = frame(CREDIT);
    credit.binding = bytes;
    this.send(credit);
  }

  private async request(
    outgoing: Frame,
    operation?: number,
    timeoutMs?: number,
  ): Promise<{ id: number; reply: Frame }> {
    const started = timeoutMs === undefined ? 0 : performance.now();
    await this.ready;
    if (timeoutMs !== undefined) {
      timeoutMs = Math.ceil(timeoutMs - (performance.now() - started));
      if (timeoutMs <= 0) throw new RPCError("deadline_exceeded", "RPC deadline exceeded");
    }
    if (this.closed) throw new RPCError("unavailable", "RPC endpoint is closed");
    if (outgoing.kind === BIND && outgoing.contract) {
      const { maxMethods, maxBindings } = this.outboundLimits;
      if (this.outboundBindings.size >= maxBindings)
        throw new RPCError("resource_exhausted", "RPC binding limit exceeded");
      if (
        outgoing.contract.methods.length > maxMethods ||
        (outgoing.contract.valueTypes?.length ?? 0) > maxMethods
      )
        throw new RPCError("resource_exhausted", "RPC contract limit exceeded");
      if (Object.keys(outgoing.labels).length > maxMethods)
        throw new RPCError("resource_exhausted", "RPC label limit exceeded");
    }
    const control = ![CALL, BIND].includes(outgoing.kind);
    if (
      (control && this.pendingControls >= this.outboundLimits.maxPendingControls) ||
      (!control && this.pendingData >= this.outboundLimits.maxPendingCalls)
    )
      throw new RPCError("resource_exhausted", "RPC pending operation limit exceeded");
    if (this.peerDraining && [CALL, BIND].includes(outgoing.kind))
      throw new RPCError("unavailable", "RPC peer is draining");
    const id = outgoing.kind === DECISION ? outgoing.targetId : this.nextRequest++;
    outgoing.id = id;
    if (outgoing.observation) outgoing.observation.callId = id;
    const pending = deferred<Frame>();
    const entry: PendingRequest = {
      control,
      kind: outgoing.kind,
      binding: outgoing.binding,
      operation,
      resolve: pending.resolve,
      reject: pending.reject,
    };
    if (operation !== undefined) {
      if (this.operations.has(operation))
        throw new RPCError("already_exists", "RPC operation identity is already active");
      this.operations.set(operation, id);
    }
    const duration = timeoutMs ?? (outgoing.kind === RENEW ? this.admissionTimeoutMs : undefined);
    if (duration !== undefined) {
      outgoing.timeout = BigInt(duration) * 1_000_000n;
      entry.timer = setTimeout(() => {
        this.abandon(id, new RPCError("deadline_exceeded", "RPC deadline exceeded"));
      }, duration);
    }
    this.pending.set(id, entry);
    if (control) this.pendingControls++;
    else this.pendingData++;
    try {
      this.send(outgoing);
      const reply = await pending.promise;
      return { id, reply };
    } catch (reason) {
      this.takePending(id);
      throw reason;
    } finally {
      outgoing.observation?.end("wait", outgoing.observation.waitStarted);
      if (operation !== undefined) this.operations.delete(operation);
    }
  }

  cancel(operation: number): void {
    const request = this.operations.get(operation);
    if (!request) return;
    this.abandon(request, new RPCError("canceled", "RPC call canceled"));
  }

  private takePending(id: number): PendingRequest | undefined {
    const pending = this.pending.get(id);
    if (!pending) return;
    this.pending.delete(id);
    clearTimeout(pending.timer);
    if (pending.control) this.pendingControls--;
    else this.pendingData--;
    return pending;
  }

  private abandon(request: number, reason: RPCError): void {
    const pending = this.takePending(request);
    if (!pending) return;
    if (pending.operation !== undefined) this.operations.delete(pending.operation);
    pending.reject(reason);
    const queued = this.outgoingMessages.findIndex((message) => message.request === request);
    if (queued >= 0) {
      const message = this.outgoingMessages[queued]!;
      if (!message.message) {
        this.outgoingMessages.splice(queued, 1);
        if (message.control) this.controlBytes -= message.payload.byteLength;
        else this.outgoingBytes -= message.payload.byteLength;
        return;
      }
      this.fail(new RPCError("unavailable", "RPC partial write canceled"));
      return;
    }
    if (
      [...this.sending.values()].some((message) => message.request === request && !message.control)
    ) {
      this.fail(new RPCError("unavailable", "RPC physical write canceled"));
      return;
    }
    const cancel = frame(CANCEL);
    cancel.targetId = request;
    this.send(cancel);
  }

  async bind(
    operation: number,
    contract: RPCContract,
    options: Omit<RPCBindOptions, "signal">,
  ): Promise<number> {
    validateContract(contract);
    const schema = new Schema(contract.valueTypes);
    const request = frame(BIND);
    request.contract = contract;
    request.affinityKey = options.affinityKey ?? "";
    request.labels = { ...options.labels };
    if (
      /[\uD800-\uDFFF]/u.test(request.affinityKey) ||
      Object.entries(request.labels).some(
        ([key, value]) => !key || /[\uD800-\uDFFF]/u.test(key) || /[\uD800-\uDFFF]/u.test(value),
      )
    )
      throw new RPCError("invalid_argument", "invalid RPC bind options");
    const { reply } = await this.request(request, operation, options.timeoutMs);
    if (!reply.binding || !reply.epoch)
      throw new RPCError("protocol", "RPC peer returned an invalid binding");
    let id: number | undefined;
    try {
      id = this.allocateIdentity();
      const delivery = new Decoder(reply.values, limits.maxMessageBytes);
      const args = Math.min(delivery.number(), this.outboundLimits.maxMessageBytes);
      if (!args) throw new RPCError("protocol", "invalid RPC argument capacity");
      const replies = new Map<number, number>();
      const count = delivery.count(contract.methods.length);
      for (let i = 0; i < count; i++) {
        const slot = delivery.number(),
          n = delivery.number();
        if (!contract.methods[slot]?.final || !n || replies.has(slot))
          throw new RPCError("protocol", "invalid RPC delivery limits");
        replies.set(slot, Math.min(n, this.outboundLimits.maxMessageBytes));
      }
      delivery.done();
      const probe = frame(CALL);
      probe.origin = this.origin;
      probe.id = Number.MAX_SAFE_INTEGER;
      probe.binding = reply.binding;
      probe.timeout = 0x7fffffffffffffffn;
      probe.call = {
        slot: contract.methods.length - 1,
        replyBytes: this.outboundLimits.maxMessageBytes,
        replyDepth: this.outboundLimits.maxValueDepth,
        replyElements: this.outboundLimits.maxValueElements,
        arguments: new Uint8Array(),
      };
      const resource = contract.methods.find((m) => m.resourceTypeHash);
      if (resource?.resourceTypeHash)
        probe.call.receiver = {
          epoch: reply.epoch,
          objectId: Number.MAX_SAFE_INTEGER,
          typeHash: resource.resourceTypeHash,
        };
      const header = encodeFrame(probe, this.outboundLimits.maxMessageBytes).length - 1;
      this.outboundBindings.set(id, {
        args: Math.min(args, rawCapacity(this.outboundLimits.maxMessageBytes - header)),
        replies,
        slots: new Map(contract.methods.map((m, i) => [methodKey(m), i])),
        wire: reply.binding,
        epoch: reply.epoch,
        contract,
        draining: false,
        schema,
      });
      await this.renew([reply.binding], []);
      return id;
    } catch (reason) {
      if (id !== undefined) this.outboundBindings.delete(id);
      const close = frame(CLOSE);
      close.binding = reply.binding;
      await this.request(close, undefined, this.admissionTimeoutMs).catch(() => {});
      throw reason;
    }
  }

  argumentCapacity(bindingId: number): Uint8Array {
    const w = new Encoder();
    w.uint(this.outboundBindings.get(bindingId)!.args);
    return w.result();
  }

  async invoke(
    operation: number,
    bindingId: number,
    method: RPCMethod,
    receiver: number | undefined,
    arguments_: readonly RPCValue[] | EncodedValues,
    timeoutMs?: number,
    metadata: Readonly<Record<string, string>> = {},
    reserve?: (want: number) => number,
  ): Promise<{
    metrics?: CallMetrics;
    result: number;
    values: RPCValue[];
    encoded: EncodedValues;
    metadata: Record<string, string>;
    trailers: Record<string, string>;
    requestBytes: number;
    responseBytes: number;
  }> {
    const binding = this.outboundBindings.get(bindingId);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    if (binding.draining && receiver === undefined)
      throw new RPCError("unavailable", "RPC binding is closed");
    const slot = binding.slots.get(methodKey(method));
    if (slot === undefined) throw new RPCError("unimplemented", "RPC method is not bound");
    if (Object.keys(metadata).length) encodeMetadata(new Encoder(), metadata);
    const want = binding.replies.get(slot) ?? 0;
    const replyBytes = want && reserve ? Math.min(want, reserve(want)) : want;
    if (want && replyBytes <= 0)
      throw new RPCError("resource_exhausted", "insufficient RPC reply capacity");
    const request = frame(CALL);
    const observed = this.observe ? new CallObservation() : undefined;
    if (observed) request.observation = observed;
    const stage = observed?.start();
    request.binding = binding.wire;
    request.metadata = { ...metadata };
    const receiverReference =
      receiver === undefined ? undefined : this.clientResource(bindingId, receiver);
    const wireCall: WireCall = {
      slot,
      replyBytes,
      replyDepth: this.outboundLimits.maxValueDepth,
      replyElements: this.outboundLimits.maxValueElements,
      arguments:
        arguments_ instanceof EncodedValues
          ? binding.schema
              .convert(
                arguments_.mapResources((reference) => {
                  const mapped = this.outboundValue(bindingId, {
                    type: reference.typeHash,
                    data: { kind: "resource", value: reference.objectId },
                  });
                  if (mapped.data.kind !== "wireResource")
                    throw new RPCError("protocol", "invalid RPC resource");
                  return mapped.data.value;
                }),
              )
              .bytes()
          : encodeValues(
              arguments_.map((value) => this.outboundValue(bindingId, value)),
              binding.schema,
            ),
    };
    if (receiverReference) wireCall.receiver = receiverReference;
    request.call = wireCall;
    observed?.end("encode", stage);
    const { id: call, reply } = await this.request(request, operation, timeoutMs);
    if (replyBytes && reply.values.length > replyBytes)
      throw new RPCError("protocol", "RPC reply exceeds grant");
    const resources: number[] = [];
    let encoded: EncodedValues;
    try {
      const stage = observed?.start();
      encoded = binding.schema.parse(reply.values).mapResources((reference) => {
        const value = this.inboundValue(
          bindingId,
          binding,
          { type: reference.typeHash, data: { kind: "wireResource", value: reference } },
          resources,
        );
        if (value.data.kind !== "resource") throw new RPCError("protocol", "invalid RPC resource");
        return { epoch: 1, objectId: value.data.value, typeHash: reference.typeHash };
      });
      observed?.end("decode", stage);
    } catch (reason) {
      if (reply.kind !== DONE) await this.decide(binding.wire, call, false).catch(() => {});
      for (const resource of resources) this.clientResources.delete(resource);
      throw reason;
    }
    const result = this.allocateIdentity();
    this.clientResults.set(result, {
      binding: bindingId,
      call,
      resources,
      final: reply.kind === DONE,
      ...(observed ? { observation: observed } : {}),
    });
    return {
      result,
      encoded,
      get values() {
        return encoded.values().map((value) =>
          value.data.kind === "wireResource"
            ? {
                type: value.type,
                data: { kind: "resource" as const, value: value.data.value.objectId },
              }
            : (value as RPCValue),
        );
      },
      metadata: reply.metadata,
      trailers: reply.trailers,
      requestBytes: wireCall.arguments.byteLength,
      responseBytes: reply.values.byteLength,
      ...(observed ? { metrics: observed.metrics() } : {}),
    };
  }

  async accept(result: number): Promise<CallMetrics | undefined> {
    const pending = this.clientResults.get(result);
    if (!pending) throw new RPCError("not_found", "RPC result is unavailable");
    this.clientResults.delete(result);
    const binding = this.outboundBindings.get(pending.binding);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    try {
      const stage = pending.observation?.start();
      if (!pending.final) await this.decide(binding.wire, pending.call, true, pending.observation);
      if (!pending.final) pending.observation?.end("decision", stage);
      for (const resource of pending.resources) {
        const entry = this.clientResources.get(resource);
        if (entry) entry.active = true;
      }
      await this.finalizeBinding(pending.binding);
      return pending.observation?.metrics();
    } catch (reason) {
      for (const resource of pending.resources) this.clientResources.delete(resource);
      throw reason;
    }
  }

  async discard(result: number): Promise<CallMetrics | undefined> {
    const pending = this.clientResults.get(result);
    if (!pending) throw new RPCError("not_found", "RPC result is unavailable");
    this.clientResults.delete(result);
    const binding = this.outboundBindings.get(pending.binding);
    for (const resource of pending.resources) this.clientResources.delete(resource);
    const stage = pending.observation?.start();
    if (binding && !pending.final)
      await this.decide(binding.wire, pending.call, false, pending.observation);
    if (!pending.final) pending.observation?.end("decision", stage);
    await this.finalizeBinding(pending.binding);
    return pending.observation?.metrics();
  }

  private async decide(
    binding: number,
    call: number,
    accept: boolean,
    observation?: CallObservation,
  ): Promise<void> {
    const request = frame(DECISION);
    request.binding = binding;
    request.targetId = call;
    request.accept = accept;
    if (observation) {
      observation.waitStarted = undefined;
      request.observation = observation;
    }
    await this.request(request);
  }

  async closeBinding(bindingId: number): Promise<void> {
    const binding = this.outboundBindings.get(bindingId);
    if (!binding) return;
    binding.draining = true;
    await this.finalizeBinding(bindingId);
  }

  async closeResource(operation: number, resourceId: number, timeoutMs?: number): Promise<void> {
    const resource = this.clientResources.get(resourceId);
    if (!resource || !resource.active) throw new RPCError("not_found", "RPC resource is closed");
    const binding = this.outboundBindings.get(resource.binding);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    const request = frame(DROP);
    request.binding = binding.wire;
    request.reference = resource.reference;
    await this.request(request, operation, timeoutMs);
    this.clientResources.delete(resourceId);
    await this.finalizeBinding(resource.binding);
  }

  publish(provider: number, contract: RPCContract, options: RPCPublishOptions): number {
    validateContract(contract);
    if (!provider) throw new RPCError("invalid_argument", "RPC provider identity must be nonzero");
    const id = this.allocateIdentity();
    this.publications.set(id, { provider, contract, options: { ...options }, leases: 0 });
    for (const notify of this.publicationWaiters) notify();
    this.publicationWaiters.clear();
    return id;
  }

  async closePublication(publication: number): Promise<void> {
    if (!this.publications.delete(publication))
      throw new RPCError("not_found", "RPC publication is closed");
    for (const [id, binding] of [...this.inboundBindings]) {
      if (binding.publication !== publication) continue;
      await this.releaseInboundBinding(id, binding);
    }
  }

  providerComplete(
    call: number,
    values: readonly RPCValue[] | EncodedValues,
    error?: RPCFailure,
    metadata: Readonly<Record<string, string>> = {},
    trailers: Readonly<Record<string, string>> = {},
    stages?: Partial<import("./types").RPCCallStages>,
  ): Promise<number[]> {
    const completion = this.providerCalls.get(call);
    if (!completion) return Promise.resolve([]);
    completion.observation?.merge(stages);
    completion.result.resolve(
      error ? { values, error, metadata, trailers } : { values, metadata, trailers },
    );
    return completion.retained.promise;
  }

  resourceComplete(close: number, error?: RPCFailure): void {
    const completion = this.resourceCloses.get(close);
    if (!completion) return;
    this.resourceCloses.delete(close);
    completion.result.resolve(error);
  }

  stats(): RPCWorkerStats {
    return {
      bindings: BigInt(this.outboundBindings.size),
      resources: BigInt(this.clientResources.size),
      pendingResults: BigInt(this.clientResults.size),
      publications: BigInt(this.publications.size),
      pendingCalls: BigInt(this.pending.size),
      inboundCalls: BigInt(this.providerCalls.size),
    };
  }

  decodeClientValues(bindingId: number, payload: Uint8Array): RPCValue[] {
    return this.decodeClientEncoded(bindingId, payload)
      .values()
      .map((value) =>
        value.data.kind === "wireResource"
          ? { type: value.type, data: { kind: "resource", value: value.data.value.objectId } }
          : (value as RPCValue),
      );
  }

  decodeClientEncoded(bindingId: number, payload: Uint8Array): EncodedValues {
    const binding = this.outboundBindings.get(bindingId);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    return binding.schema.parse(payload).mapResources((reference) => {
      const id = this.findClientResource(bindingId, reference);
      return { epoch: 1, objectId: id, typeHash: reference.typeHash };
    });
  }

  encodeClientEncoded(bindingId: number, values: EncodedValues): Uint8Array {
    const binding = this.outboundBindings.get(bindingId);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    return binding.schema
      .convert(
        values.mapResources((reference) => {
          const resource = this.clientResources.get(reference.objectId);
          if (
            !resource ||
            resource.binding !== bindingId ||
            resource.reference.typeHash !== reference.typeHash
          )
            throw new RPCError("invalid_argument", "RPC resource belongs to another binding");
          return resource.reference;
        }),
      )
      .bytes();
  }

  encodeClientValues(bindingId: number, values: readonly RPCValue[]): Uint8Array {
    const binding = this.outboundBindings.get(bindingId);
    if (!binding) throw new RPCError("unavailable", "RPC binding is closed");
    return encodeValues(
      values.map((value) => {
        if (value.data.kind !== "resource") return value as WireValue;
        if (typeof value.data.value !== "number")
          throw new RPCError("invalid_argument", "invalid RPC resource identity");
        const resource = this.clientResources.get(value.data.value);
        if (!resource || resource.binding !== bindingId)
          throw new RPCError("invalid_argument", "RPC resource belongs to another binding");
        return { type: value.type, data: { kind: "wireResource", value: resource.reference } };
      }),
      binding.schema,
    );
  }

  resolveClientReference(bindingId: number, reference: RPCResourceReference): number {
    return this.findClientResource(bindingId, reference);
  }

  async shutdown(): Promise<void> {
    if (this.closed) return;
    const failures: unknown[] = [];
    for (const id of [...this.outboundBindings.keys()])
      await this.closeBinding(id).catch((reason) => failures.push(reason));
    for (const [id, binding] of [...this.inboundBindings])
      await this.releaseInboundBinding(id, binding).catch((reason) => failures.push(reason));
    this.closed = true;
    clearInterval(this.maintenance);
    if (failures.length) throw failures[0];
  }

  async beginDrain(): Promise<void> {
    if (this.draining) return;
    this.draining = true;
    await this.ready;
    this.send(frame(DRAIN));
  }

  async drain(timeoutMs = this.admissionTimeoutMs): Promise<void> {
    await this.beginDrain();
    const deadline = performance.now() + timeoutMs;
    while (
      !this.drainSent ||
      this.activeDispatches ||
      this.providerCalls.size ||
      this.outgoingMessages.some((message) => !message.control) ||
      this.sending.size
    ) {
      if (this.closed) throw new RPCError("unavailable", "RPC endpoint closed while draining");
      if (performance.now() >= deadline) {
        const error = new RPCError("deadline_exceeded", "RPC drain deadline exceeded");
        this.fail(error);
        throw error;
      }
      await new Promise<void>((resolve) => setTimeout(resolve, 5));
    }
  }

  private clientResource(binding: number, id: number): ResourceReference {
    const resource = this.clientResources.get(id);
    if (!resource || resource.binding !== binding || !resource.active)
      throw new RPCError(
        "invalid_argument",
        "RPC resource is closed or belongs to another binding",
      );
    return resource.reference;
  }

  private findClientResource(binding: number, reference: ResourceReference): number {
    for (const [id, resource] of this.clientResources) {
      if (
        resource.binding === binding &&
        resource.active &&
        resource.reference.epoch === reference.epoch &&
        resource.reference.objectId === reference.objectId &&
        resource.reference.typeHash === reference.typeHash
      )
        return id;
    }
    throw new RPCError("invalid_argument", "RPC resource is closed or belongs to another binding");
  }

  private async finalizeBinding(bindingId: number): Promise<void> {
    const binding = this.outboundBindings.get(bindingId);
    if (
      !binding?.draining ||
      [...this.clientResources.values()].some((resource) => resource.binding === bindingId) ||
      [...this.clientResults.values()].some((result) => result.binding === bindingId)
    )
      return;
    const request = frame(CLOSE);
    request.binding = binding.wire;
    await this.request(request);
    if (this.outboundBindings.get(bindingId) === binding) this.outboundBindings.delete(bindingId);
  }

  private outboundValue(binding: number, value: RPCValue): WireValue {
    if (value.data.kind === "resource") {
      if (typeof value.data.value !== "number")
        throw new RPCError("invalid_argument", "invalid RPC resource identity");
      const reference = this.clientResource(binding, value.data.value);
      if (reference.typeHash !== value.type)
        throw new RPCError("invalid_argument", "RPC resource type does not match");
      return { type: value.type, data: { kind: "wireResource", value: reference } };
    }
    if (value.data.kind === "localResource")
      throw new RPCError("invalid_argument", "provider resource cannot be used by an RPC client");
    return value as WireValue;
  }

  private inboundValue(
    bindingId: number,
    binding: OutboundBinding,
    value: WireValue,
    created: number[],
  ): RPCValue {
    if (value.data.kind !== "wireResource") return value as RPCValue;
    const reference = value.data.value;
    if (reference.epoch !== binding.epoch || reference.typeHash !== value.type)
      throw new RPCError("protocol", "RPC reply contains invalid resource identity");
    for (const [id, resource] of this.clientResources) {
      if (
        resource.binding === bindingId &&
        resource.reference.objectId === reference.objectId &&
        resource.reference.epoch === reference.epoch
      )
        return { type: value.type, data: { kind: "resource", value: id } };
    }
    if (this.clientResources.size >= limits.maxResources)
      throw new RPCError("resource_exhausted", "RPC resource limit exceeded");
    const id = this.allocateIdentity();
    this.clientResources.set(id, { binding: bindingId, reference, active: false });
    created.push(id);
    return { type: value.type, data: { kind: "resource", value: id } };
  }

  private async renew(bindings: number[], operations: number[]): Promise<void> {
    if (!bindings.length && !operations.length) return;
    const request = frame(RENEW);
    request.values = encodeLeaseTargets(bindings, operations);
    const { reply } = await this.request(request, undefined, this.admissionTimeoutMs);
    const confirmed = decodeLeaseTargets(reply.values);
    const requestedBindings = new Set(bindings);
    const requestedOperations = new Set(operations);
    if (
      confirmed.bindings.some((id) => !requestedBindings.has(id)) ||
      confirmed.operations.some((id) => !requestedOperations.has(id))
    )
      throw new RPCError("protocol", "RPC peer renewed unexpected ownership");
    const activeBindings = new Set(
      [...this.outboundBindings.values()].map((binding) => binding.wire),
    );
    const activeOperations = new Set(
      [...this.clientResults.values()]
        .filter((result) => !result.final)
        .map((result) => result.call),
    );
    const confirmedBindings = new Set(confirmed.bindings);
    const confirmedOperations = new Set(confirmed.operations);
    if (
      bindings.some((id) => activeBindings.has(id) && !confirmedBindings.has(id)) ||
      operations.some((id) => activeOperations.has(id) && !confirmedOperations.has(id))
    )
      throw new RPCError("unavailable", "RPC peer did not renew active ownership");
  }

  private startMaintenance(): void {
    if (this.maintenance) return;
    this.maintenance = setInterval(
      () => {
        const bindings = [...this.outboundBindings.values()].map((binding) => binding.wire);
        const operations = [...this.clientResults.values()]
          .filter((result) => !result.final)
          .map((result) => result.call);
        void this.renew(bindings, operations).catch((reason) => this.fail(reason));
      },
      Math.max(100, Math.floor(this.leaseTtlMs / 3)),
    );
  }

  private async handle(incoming: Frame): Promise<void> {
    if (incoming.kind === HELLO) {
      if (incoming.protocol !== ENDPOINT_PROTOCOL || this.peer || incoming.origin === this.origin)
        throw new RPCError("protocol", "invalid or duplicate RPC hello");
      this.peer = incoming.origin;
      if (
        !incoming.limits ||
        incoming.limits.maxFrameBytes < 256 ||
        incoming.limits.maxInFlightBytes / 2 < incoming.limits.maxMessageBytes ||
        limitValues(incoming.limits).some((value) => !Number.isSafeInteger(value) || value <= 0)
      )
        throw new RPCError("protocol", "invalid RPC peer limits");
      for (const key of Object.keys(this.outboundLimits) as Array<keyof Limits>)
        this.outboundLimits[key] = Math.min(limits[key], incoming.limits[key]);
      this.peerCredit = this.outboundLimits.maxInFlightBytes / 2;
      const ready = frame(READY);
      this.send(ready);
      return;
    }
    if (!this.peer || incoming.origin !== this.peer)
      throw new RPCError("protocol", "RPC peer origin changed");
    if (incoming.kind === READY) {
      if (this.peerReady) throw new RPCError("protocol", "duplicate RPC ready");
      this.peerReady = true;
      this.readyState.resolve();
      this.startMaintenance();
      return;
    }
    if (incoming.reply) {
      const pending = this.pending.get(incoming.targetId);
      if (!pending) {
        if (incoming.kind === OFFER && !incoming.code)
          await this.decide(incoming.binding, incoming.targetId, false).catch((reason) => {
            if (status(reason).code !== "not_found") throw reason;
          });
        else if (incoming.kind === DONE && !incoming.code && incoming.epoch && incoming.binding) {
          const close = frame(CLOSE);
          close.binding = incoming.binding;
          await this.request(close);
        }
        return;
      }
      if (incoming.kind === ACCEPTED) return;
      this.takePending(incoming.targetId);
      const compatible =
        (pending.kind === RENEW && incoming.kind === RENEW_ACK) ||
        (pending.kind === CALL && (incoming.kind === OFFER || incoming.kind === DONE)) ||
        ([BIND, DROP, CLOSE, DECISION].includes(pending.kind) && incoming.kind === DONE);
      if (!compatible || (pending.kind !== BIND && pending.binding !== incoming.binding)) {
        pending.reject(new RPCError("protocol", "RPC response kind mismatch"));
        return;
      }
      if (incoming.code)
        pending.reject(
          new RPCError(incoming.code, incoming.message, incoming.metadata, incoming.trailers),
        );
      else pending.resolve(incoming);
      return;
    }
    if (incoming.kind === CANCEL) {
      if (this.inboundOperations.has(incoming.targetId)) {
        this.inboundOperations.delete(incoming.targetId);
        const completion = this.providerCalls.get(incoming.targetId);
        if (completion) {
          this.actionsQueue.push({ kind: "providerCancel", id: incoming.targetId });
          this.wake();
          completion.result.reject(new RPCError("canceled", "RPC call canceled"));
          const discard = frame(DECISION);
          discard.targetId = incoming.targetId;
          discard.binding = completion.binding;
          await this.handleDecision(discard, frame(DONE));
        }
      }
      return;
    }
    if (incoming.kind === DRAIN) {
      this.peerDraining = true;
      return;
    }
    if (incoming.kind === CREDIT) {
      if (
        incoming.reply ||
        incoming.id ||
        incoming.targetId ||
        !incoming.binding ||
        incoming.binding > this.outboundLimits.maxInFlightBytes / 2 - this.peerCredit
      )
        throw new RPCError("protocol", "invalid RPC credit");
      this.peerCredit += incoming.binding;
      this.wake();
      return;
    }
    if (this.draining && [CALL, BIND].includes(incoming.kind)) {
      const reply = frame(DONE);
      reply.reply = true;
      reply.targetId = incoming.id;
      reply.binding = incoming.binding;
      reply.code = "unavailable";
      reply.message = "RPC endpoint is draining";
      this.releaseIncoming(incoming);
      this.send(reply);
      return;
    }
    await this.dispatch(incoming);
  }

  private async dispatch(incoming: Frame): Promise<void> {
    this.activeDispatches++;
    const reply = frame(
      incoming.kind === CALL ? OFFER : incoming.kind === RENEW ? RENEW_ACK : DONE,
    );
    reply.reply = true;
    reply.targetId = incoming.id;
    reply.binding = incoming.binding;
    const observed =
      this.observe && [CALL, DECISION].includes(incoming.kind) ? new CallObservation() : undefined;
    if (observed) {
      observed.callId = incoming.kind === DECISION ? incoming.targetId : incoming.id;
      const method = incoming.call
        ? this.inboundBindings.get(incoming.binding)?.contract.methods[incoming.call.slot]?.id
        : this.providerCalls.get(incoming.targetId)?.observation?.event?.method;
      observed.event = {
        phase: incoming.kind === DECISION ? "decision" : "call",
        method: method ?? "",
        side: "server",
        code: "",
        requestBytes: incoming.call?.arguments.byteLength ?? 0,
        responseBytes: 0,
      };
      incoming.observation = observed;
      reply.observation = observed;
    }
    if ([BIND, CALL, DROP, CLOSE, DECISION].includes(incoming.kind)) {
      const accepted = frame(ACCEPTED);
      accepted.reply = true;
      accepted.targetId = incoming.id;
      accepted.binding = incoming.binding;
      this.send(accepted);
    }
    try {
      switch (incoming.kind) {
        case BIND:
          await this.handleBind(incoming, reply);
          break;
        case CALL:
          await this.handleCall(incoming, reply);
          break;
        case DECISION:
          await this.handleDecision(incoming, reply);
          break;
        case DROP:
          await this.handleDrop(incoming);
          break;
        case CLOSE:
          await this.handleClose(incoming);
          break;
        case RENEW:
          this.handleRenew(incoming, reply);
          break;
        default:
          throw new RPCError("protocol", "unexpected RPC request");
      }
    } catch (reason) {
      const failure = status(reason, "internal");
      if (incoming.kind === CALL) reply.kind = DONE;
      reply.values = new Uint8Array();
      reply.code = failure.code;
      reply.message = failure.message;
      if (Object.keys(failure.metadata).length) reply.metadata = { ...failure.metadata };
      if (Object.keys(failure.trailers).length) reply.trailers = { ...failure.trailers };
    }
    try {
      this.releaseIncoming(incoming);
      if (observed?.event) {
        observed.event = {
          ...observed.event,
          code: reply.code,
          responseBytes: reply.values.byteLength,
        };
      }
      try {
        this.send(reply);
      } catch (reason) {
        if (incoming.kind !== CALL && incoming.kind !== BIND) throw reason;
        if (incoming.kind === BIND && reply.epoch) {
          await this.handleClose(reply);
          reply.binding = 0;
          reply.epoch = 0;
        } else if (reply.kind === OFFER && this.providerCalls.has(incoming.id)) {
          await this.handleDecision(reply, reply);
        }
        reply.kind = DONE;
        reply.code = status(reason, "invalid_argument").code;
        reply.message = "RPC response could not be queued";
        reply.leaseTtl = 0n;
        reply.metadata = {};
        reply.trailers = {};
        reply.values = new Uint8Array();
        if (observed?.event)
          observed.event = { ...observed.event, code: reply.code, responseBytes: 0 };
        this.send(reply);
      }
    } finally {
      this.activeDispatches--;
    }
  }

  private async handleBind(incoming: Frame, reply: Frame): Promise<void> {
    if (this.inboundBindings.size >= limits.maxBindings)
      throw new RPCError("resource_exhausted", "RPC binding limit exceeded");
    if (!incoming.contract) throw new RPCError("protocol", "RPC bind has no contract");
    const contract = incoming.contract;
    validateContract(contract);
    const deadline = performance.now() + this.admissionTimeoutMs;
    let selected: [number, Publication] | undefined;
    do {
      selected = [...this.publications.entries()]
        .filter(([, publication]) => supports(publication.contract, contract))
        .filter(([, publication]) =>
          Object.entries(incoming.labels).every(
            ([key, value]) => publication.options.labels?.[key] === value,
          ),
        )
        .filter(
          ([, publication]) =>
            !publication.options.maxLeases || publication.leases < publication.options.maxLeases,
        )
        .sort(
          (left, right) => (right[1].options.priority ?? 0) - (left[1].options.priority ?? 0),
        )[0];
      if (selected) break;
      const remaining = deadline - performance.now();
      if (remaining <= 0) break;
      await new Promise<void>((resolve) => {
        const done = () => {
          clearTimeout(timer);
          this.publicationWaiters.delete(done);
          resolve();
        };
        const timer = setTimeout(done, remaining);
        this.publicationWaiters.add(done);
      });
    } while (!this.closed);
    if (!selected) throw new RPCError("unavailable", "no RPC provider satisfies the contract");
    const [publicationId, publication] = selected;
    const binding = this.nextBinding++;
    const epoch = this.nextEpoch++;
    publication.leases++;
    this.inboundBindings.set(binding, {
      publication: publicationId,
      provider: publication.provider,
      providerName: publication.options.name ?? "",
      contract,
      epoch,
      resources: new Map(),
      schema: new Schema(contract.valueTypes),
    });
    reply.binding = binding;
    reply.epoch = epoch;
    const delivery = new Encoder();
    delivery.uint(limits.maxMessageBytes);
    delivery.uint(0);
    reply.values = delivery.result();
    reply.leaseTtl = BigInt(this.leaseTtlMs) * 1_000_000n;
  }

  private async handleCall(incoming: Frame, reply: Frame): Promise<void> {
    if (this.providerCalls.size >= limits.maxPendingResults)
      throw new RPCError("resource_exhausted", "RPC pending result limit exceeded");
    const binding = this.inboundBindings.get(incoming.binding);
    if (!binding || !incoming.call) throw new RPCError("not_found", "RPC binding is closed");
    if (incoming.call.replyBytes)
      throw new RPCError("invalid_argument", "unexpected RPC reply grant");
    const method = binding.contract.methods[incoming.call.slot];
    if (!method) throw new RPCError("unimplemented", "RPC method is not bound");
    const resource = incoming.call.receiver
      ? this.providerResource(binding, incoming.call.receiver).local
      : undefined;
    const observed = incoming.observation,
      stage = observed?.start();
    const arguments_ = binding.schema.parse(incoming.call.arguments).mapResources((reference) => {
      const value = this.providerArgument(binding, {
        type: reference.typeHash,
        data: { kind: "wireResource", value: reference },
      });
      if (value.data.kind !== "localResource" || typeof value.data.value !== "number")
        throw new RPCError("protocol", "invalid RPC resource");
      return { epoch: 1, objectId: value.data.value, typeHash: reference.typeHash };
    });
    observed?.end("decode", stage);
    const call = incoming.id;
    const completion: ProviderCompletion = {
      binding: incoming.binding,
      result: deferred(),
      retained: deferred(),
      ...(observed ? { observation: observed } : {}),
    };
    this.providerCalls.set(call, completion);
    this.inboundOperations.add(call);
    const timeoutMs = durationMilliseconds(incoming.timeout, this.maxCallDurationMs);
    const action: Extract<RPCEndpointAction, { kind: "providerCall" }> = {
      kind: "providerCall",
      id: call,
      provider: binding.provider,
      method: resource === undefined ? method.id : method.name,
      encoded: arguments_.bytes(),
      valueTypes: binding.contract.valueTypes ?? [],
      get arguments() {
        return arguments_.values().map((value) =>
          value.data.kind === "wireResource"
            ? {
                type: value.type,
                data: { kind: "localResource" as const, value: value.data.value.objectId },
              }
            : (value as RPCValue),
        );
      },
      peer: { identity: "", attributes: {} },
      providerName: binding.providerName,
      metadata: { ...incoming.metadata },
      requestBytes: incoming.call.arguments.byteLength,
    };
    if (resource !== undefined) action.resource = resource;
    if (timeoutMs !== undefined) action.timeoutMs = timeoutMs;
    this.actionsQueue.push(action);
    this.wake();
    const completed = await completion.result.promise;
    if (
      this.inboundBindings.get(incoming.binding) !== binding ||
      this.providerCalls.get(call) !== completion
    )
      throw new RPCError("unavailable", "RPC binding closed during call");
    reply.metadata = { ...completed.metadata };
    reply.trailers = { ...completed.trailers };
    const delivered: number[] = [];
    try {
      const stage = observed?.start();
      if (completed.error)
        throw new RPCError(
          completed.error.code ?? "unknown",
          completed.error.message,
          completed.error.metadata,
          completed.error.trailers,
        );
      if (completed.values instanceof EncodedValues) {
        const aliases = new Map<number, ResourceReference>();
        reply.values = binding.schema
          .convert(
            completed.values.mapResources((reference) => {
              const known = aliases.get(reference.objectId);
              if (known) return known;
              const value = this.providerResult(
                binding,
                {
                  type: reference.typeHash,
                  data: { kind: "localResource", value: reference.objectId },
                },
                delivered,
              );
              if (value.data.kind !== "wireResource")
                throw new RPCError("protocol", "invalid RPC resource");
              aliases.set(reference.objectId, value.data.value);
              return value.data.value;
            }),
          )
          .bytes();
      } else {
        const values = completed.values.map((value) =>
          this.providerResult(binding, value, delivered),
        );
        reply.values = encodeValues(values, binding.schema);
      }
      observed?.end("encode", stage);
      if (method.final) {
        if (delivered.length)
          throw new RPCError(
            "failed_precondition",
            "RPC final delivery requires data-only results",
          );
        this.takeProviderCall(call);
        completion.retained.resolve([]);
        reply.kind = DONE;
        return;
      }
      reply.targetId = call;
      reply.leaseTtl = BigInt(this.leaseTtlMs) * 1_000_000n;
      completion.delivered = delivered;
      if (
        reply.values.byteLength >
        this.outboundLimits.maxInFlightBytes / 2 - this.outgoingBytes - this.retainedBytes
      )
        throw new RPCError("resource_exhausted", "RPC retained result byte limit exceeded");
      completion.bytes = reply.values.byteLength;
      this.retainedBytes += completion.bytes;
    } catch (reason) {
      this.takeProviderCall(call);
      completion.retained.resolve([]);
      for (const [id, resource] of binding.resources)
        if (delivered.includes(resource.local)) binding.resources.delete(id);
      throw reason;
    }
  }

  private takeProviderCall(id: number): ProviderCompletion | undefined {
    const completion = this.providerCalls.get(id);
    if (!completion) return;
    this.providerCalls.delete(id);
    this.inboundOperations.delete(id);
    this.retainedBytes -= completion.bytes ?? 0;
    return completion;
  }

  private async handleDecision(incoming: Frame, reply: Frame): Promise<void> {
    const stage = incoming.observation?.start();
    const completion = this.providerCalls.get(incoming.targetId);
    if (!completion || completion.binding !== incoming.binding)
      throw new RPCError("not_found", "RPC result decision is stale");
    this.takeProviderCall(incoming.targetId);
    const delivered = completion.delivered ?? [];
    const binding = this.inboundBindings.get(incoming.binding);
    if (binding) {
      for (const resource of delivered) {
        const entry = [...binding.resources.values()].find(
          (candidate) => candidate.local === resource,
        );
        if (entry && incoming.accept) entry.active = true;
        else if (entry) binding.resources.delete(entry.reference.objectId);
      }
    }
    completion.retained.resolve(incoming.accept ? delivered : []);
    incoming.observation?.end("decision", stage);
    reply.kind = DONE;
  }

  private async handleDrop(incoming: Frame): Promise<void> {
    const binding = this.inboundBindings.get(incoming.binding);
    if (!binding || !incoming.reference) throw new RPCError("not_found", "RPC binding is closed");
    const resource = this.providerResource(binding, incoming.reference);
    if (!resource.active) throw new RPCError("invalid_argument", "RPC resource is provisional");
    await this.closeProviderResource(resource.local);
    binding.resources.delete(resource.reference.objectId);
  }

  private async handleClose(incoming: Frame): Promise<void> {
    const binding = this.inboundBindings.get(incoming.binding);
    if (!binding) return;
    await this.releaseInboundBinding(incoming.binding, binding);
  }

  private handleRenew(incoming: Frame, reply: Frame): void {
    const requested = decodeLeaseTargets(incoming.values);
    reply.values = encodeLeaseTargets(
      requested.bindings.filter((id) => this.inboundBindings.has(id)),
      requested.operations.filter((id) => this.inboundOperations.has(id)),
    );
    reply.leaseTtl = BigInt(this.leaseTtlMs) * 1_000_000n;
  }

  private providerResource(
    binding: InboundBinding,
    reference: ResourceReference,
  ): ProviderResource {
    const resource = binding.resources.get(reference.objectId);
    if (
      !resource ||
      reference.epoch !== binding.epoch ||
      resource.reference.typeHash !== reference.typeHash
    )
      throw new RPCError(
        "invalid_argument",
        "RPC resource is closed or belongs to another binding",
      );
    return resource;
  }

  private providerArgument(binding: InboundBinding, value: WireValue): RPCValue {
    if (value.data.kind !== "wireResource") return value as RPCValue;
    const resource = this.providerResource(binding, value.data.value);
    if (!resource.active) throw new RPCError("invalid_argument", "RPC resource is provisional");
    return { type: value.type, data: { kind: "localResource", value: resource.local } };
  }

  private providerResult(binding: InboundBinding, value: RPCValue, delivered: number[]): WireValue {
    if (value.data.kind === "resource")
      throw new RPCError("invalid_argument", "remote resources cannot be returned by a provider");
    if (value.data.kind !== "localResource") return value as WireValue;
    if (typeof value.data.value !== "number" || !value.data.value)
      throw new RPCError("invalid_argument", "invalid provider resource identity");
    const reference = {
      epoch: binding.epoch,
      objectId: this.allocateIdentity(),
      typeHash: value.type,
    };
    binding.resources.set(reference.objectId, {
      local: value.data.value,
      reference,
      active: false,
    });
    delivered.push(value.data.value);
    return { type: value.type, data: { kind: "wireResource", value: reference } };
  }

  private async closeProviderResource(resource: number): Promise<void> {
    const close = this.allocateIdentity();
    const completion: ResourceCompletion = { result: deferred() };
    this.resourceCloses.set(close, completion);
    this.actionsQueue.push({ kind: "resourceClose", id: close, resource });
    this.wake();
    const failure = await completion.result.promise;
    if (failure) throw new RPCError(failure.code ?? "unknown", failure.message);
  }

  private async releaseInboundBinding(id: number, binding: InboundBinding): Promise<void> {
    this.inboundBindings.delete(id);
    for (const [call, completion] of this.providerCalls) {
      if (completion.binding !== id) continue;
      this.takeProviderCall(call);
      if (completion.bytes === undefined)
        this.actionsQueue.push({ kind: "providerCancel", id: call });
      completion.result.reject(new RPCError("unavailable", "RPC binding is closed"));
      completion.retained.resolve([]);
    }
    // Provisional exports are released by their provider completion. Active
    // resources have transferred to the binding and are closed here.
    for (const [object, resource] of binding.resources)
      if (!resource.active) binding.resources.delete(object);
    this.wake();
    const publication = this.publications.get(binding.publication);
    if (publication && publication.leases) publication.leases--;
    const failures: unknown[] = [];
    for (const resource of binding.resources.values())
      await this.closeProviderResource(resource.local).catch((reason) => failures.push(reason));
    binding.resources.clear();
    if (failures.length) throw failures[0];
  }

  private fail(reason: unknown): void {
    if (this.closed) return;
    this.closed = true;
    this.outgoingMessages.length = 0;
    this.assembly.clear();
    this.sending.clear();
    this.outgoingBytes = 0;
    this.controlBytes = 0;
    this.retainedBytes = 0;
    this.receivedBytes = 0;
    this.receiving.clear();
    clearInterval(this.maintenance);
    const failure = status(reason, "unavailable");
    this.readyState.reject(failure);
    for (const notify of this.publicationWaiters) notify();
    this.publicationWaiters.clear();
    for (const pending of this.pending.values()) {
      clearTimeout(pending.timer);
      pending.reject(failure);
    }
    this.pending.clear();
    this.pendingData = 0;
    this.pendingControls = 0;
    for (const [id, completion] of this.providerCalls) {
      this.actionsQueue.push({ kind: "providerCancel", id });
      completion.result.reject(failure);
      completion.retained.resolve([]);
    }
    this.providerCalls.clear();
    for (const completion of this.resourceCloses.values()) completion.result.reject(failure);
    this.resourceCloses.clear();
    this.wake();
    this.fatal(failure);
  }
}

export function validateContract(contract: RPCContract): void {
  if (contract?.protocol !== CONTRACT_PROTOCOL || !Array.isArray(contract.methods))
    throw new RPCError("invalid_argument", "invalid RPC contract");
  if (!contract.methods.length) throw new RPCError("invalid_argument", "RPC contract is empty");
  if (contract.methods.length > limits.maxMethods)
    throw new RPCError("resource_exhausted", "RPC contract limit exceeded");
  const ids = new Set<string>();
  for (const method of contract.methods) {
    if (
      !method?.id ||
      !method.service ||
      !method.name ||
      method.contractHash.length !== 64 ||
      (method.resourceTypeHash && method.resourceTypeHash.length !== 64) ||
      method.id !== method.service + "." + method.name ||
      ids.has(methodKey(method))
    )
      throw new RPCError("invalid_argument", "invalid RPC contract method");
    ids.add(methodKey(method));
  }
}

export function methodKey(method: RPCMethod): string {
  return JSON.stringify([
    method.id,
    method.service,
    method.name,
    method.contractHash,
    method.resourceTypeHash ?? "",
    Boolean(method.final),
  ]);
}

function supports(provider: RPCContract, requested: RPCContract): boolean {
  const available = new Set(provider.methods.map(methodKey));
  return requested.methods.every((method) => available.has(methodKey(method)));
}

function durationMilliseconds(timeout: bigint, maximum?: number): number | undefined {
  let value = timeout > 0n ? Number(timeout) / 1_000_000 : undefined;
  if (maximum !== undefined && (value === undefined || maximum < value)) value = maximum;
  return value;
}
