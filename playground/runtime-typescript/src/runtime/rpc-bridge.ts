import type { HostInvocation } from "../vm/vm";
import type { HostReply, RPCOptions } from "./types";
import {
  Decoder,
  RPCEndpoint,
  limits,
  methodKey,
  validateContract,
  rawCapacity,
  rawSize,
  RPCError,
  Schema,
  decodeRPCFfiRequest,
  encodeRPCFfiResponse,
  type RPCEndpointAction,
  type RPCFfiResponse,
  type RPCFfiRequest,
  type RPCResourceReference,
} from "../rpc/endpoint";
import { attachRPCSocket, connectRPCSocket, flushRPCSocket } from "../rpc/transport";
import { CONTRACT_PROTOCOL, FFI_PROTOCOL, FFI_ROUTE } from "../rpc/protocol.generated";
import { rpcCodecs, type RPCContract, type RPCMethod } from "../rpc/types";
import { ClockContract } from "./clock.generated";
import { emptyStages, type CallMetrics } from "../rpc/observation";

const routeBytes = new TextEncoder().encode(FFI_ROUTE).byteLength;

interface ClientLease {
  kind: "client";
  binding: number;
}

interface ProviderEvent {
  response: RPCFfiResponse;
  consumed?(): void;
}

interface ProviderLease {
  kind: "provider";
  provider: number;
  publication: number;
  contract: { methods: readonly RPCMethod[]; valueTypes?: readonly string[] };
  events: ProviderEvent[];
  waiters: Set<() => void>;
  resources: Map<number, RPCResourceReference>;
  handling?: Map<number, { queued: number; started?: number; encode: number }>;
}

type Lease = ClientLease | ProviderLease;

interface OwnedResult {
  callId: number;
  bytes: number;
  lease: number;
  endpointResult: number;
  method: RPCMethod;
  metrics?: CallMetrics;
}

function errorStatus(reason: unknown): { code: string; message: string } {
  if (reason && typeof reason === "object") {
    const value = reason as { code?: unknown; message?: unknown };
    return {
      code: typeof value.code === "string" ? value.code : "unknown",
      message: String(value.message ?? reason),
    };
  }
  return { code: "unknown", message: String(reason) };
}

function hostReply(
  payload: Uint8Array,
  consumed?: () => void | Promise<void>,
  discard?: () => void | Promise<void>,
): HostReply {
  const reply: HostReply = { payload };
  if (consumed) reply.consumed = consumed;
  if (discard) reply.discard = discard;
  return reply;
}

/** Adapts the VM's binary MRPC FFI session to the shared TypeScript endpoint. */
export class RuntimeRPCBridge {
  private readonly endpoint: RPCEndpoint;
  private readonly outgoing: { id: number; payload: Uint8Array }[] = [];
  private readonly leases = new Map<number, Lease>();
  private readonly results = new Map<number, OwnedResult>();
  private nextIdentity = 1;
  private readonly sessionId = crypto.getRandomValues(new Uint32Array(1))[0] || 1;
  private active = 0;
  private controls = 0;
  private accepts = 0;
  private workBytes = 0;
  private controlBytes = 0;
  private deciding = 0;
  private closed = false;
  private clockSetup: "idle" | "sampling" | "finished" = "idle";

  static async connect(
    url: string,
    options: RPCOptions,
    schedule: (delay?: number) => void,
    fatal: (reason: unknown) => void,
    observer?: (event: import("../rpc/types").RPCCallEvent) => void,
    fallbackContracts?: readonly RPCContract[],
  ): Promise<RuntimeRPCBridge> {
    let scope: Map<string, Set<string>> | undefined;
    if (fallbackContracts !== undefined) {
      scope = new Map();
      for (const contract of fallbackContracts) {
        validateContract(contract);
        for (const method of contract.methods) {
          const versions = scope.get(method.id) ?? new Set<string>();
          versions.add(methodKey(method));
          scope.set(method.id, versions);
        }
      }
    }
    const socket = await connectRPCSocket(url);
    const failed = (reason: unknown) => {
      // During setup the pending request reports failure to create(). A lost
      // idle connection after a successful sample has no live guest work.
      if (rpc.clockSetup === "sampling") return;
      if (
        rpc.clockSetup === "finished" &&
        !rpc.leases.size &&
        !rpc.active &&
        !rpc.results.size &&
        errorStatus(reason).code === "unavailable"
      )
        return;
      fatal(reason);
    };
    const endpoint = new RPCEndpoint(
      { ...options, observe: observer !== undefined },
      schedule,
      failed,
    );
    const rpc = new RuntimeRPCBridge(socket, endpoint, schedule, scope, observer);
    attachRPCSocket(socket, endpoint, schedule, fatal);
    rpc.pump();
    await endpoint.ready;
    return rpc;
  }

  private constructor(
    private readonly socket: WebSocket,
    endpoint: RPCEndpoint,
    private readonly schedule: (delay?: number) => void,
    private readonly scope: ReadonlyMap<string, ReadonlySet<string>> | undefined,
    private readonly observer?: (event: import("../rpc/types").RPCCallEvent) => void,
  ) {
    this.endpoint = endpoint;
  }

  pump(): void {
    if (this.closed) return;
    for (const action of this.endpoint.actions()) this.handleEndpointAction(action);
    if (flushRPCSocket(this.socket, this.endpoint, this.outgoing)) this.schedule(10);
  }

  private checkScope(contract: RPCContract): void {
    if (!this.scope) return;
    let missing: string | undefined;
    for (const method of contract.methods) {
      const versions = this.scope.get(method.id);
      if (!versions) missing ??= method.id;
      else if (!versions.has(methodKey(method)))
        throw new RPCError(
          "failed_precondition",
          `RPC method contract does not match: ${method.id}`,
        );
    }
    if (missing !== undefined)
      throw new RPCError("unimplemented", `RPC method is not implemented: ${missing}`);
  }

  async sampleClock(cancel: AbortSignal, maxBytes: number, maxResultBytes: number) {
    const method = ClockContract.methods[0]!;
    if (!this.scope?.has(method.id)) return undefined;
    this.checkScope(ClockContract);
    const signal = AbortSignal.any([cancel, AbortSignal.timeout(10_000)]);
    const args = new Schema(ClockContract.valueTypes).encoder(0).finish();
    const requestBytes = args.bytes().byteLength;
    if (requestBytes + routeBytes > maxBytes)
      throw new RPCError("resource_exhausted", "clock request exceeds FFI budget");
    const deadline = performance.now() + 10_000;
    const abort = () => {
      // The setup session has no other users. Interrupt even an outstanding
      // CLOSE control frame, which has no guest operation to cancel.
      this.endpoint.disconnect();
      this.socket.close();
    };
    signal.throwIfAborted();
    this.clockSetup = "sampling";
    signal.addEventListener("abort", abort, { once: true });
    let binding: number | undefined;
    try {
      try {
        binding = await this.endpoint.bind(this.allocateIdentity(), ClockContract, {
          timeoutMs: 10_000,
        });
      } catch (reason) {
        signal.throwIfAborted();
        if (errorStatus(reason).code === "unimplemented") return undefined;
        throw reason;
      }
      signal.throwIfAborted();
      const operation = this.allocateIdentity();
      const started = performance.now();
      let code = "",
        responseBytes = 0,
        pending: number | undefined,
        metrics: CallMetrics | undefined;
      try {
        const result = await this.endpoint.invoke(
          operation,
          binding,
          method,
          undefined,
          args,
          Math.ceil(deadline - started),
        );
        pending = result.result;
        const received = performance.now();
        responseBytes = result.responseBytes;
        metrics = result.metrics;
        if (
          result.requestBytes + responseBytes + routeBytes > maxBytes ||
          responseBytes > maxResultBytes
        )
          throw new RPCError("resource_exhausted", "clock sample exceeds FFI budget");
        const decoder = result.encoded.decoder(2);
        const seconds = rpcCodecs.int64.read(decoder);
        const nanoseconds = rpcCodecs.int32.read(decoder);
        decoder.done();
        if (nanoseconds < 0 || nanoseconds >= 1_000_000_000)
          throw new RPCError("protocol", "invalid clock sample");
        signal.throwIfAborted();
        pending = undefined;
        await this.endpoint.accept(result.result);
        return { seconds, nanoseconds, received };
      } catch (reason) {
        code = errorStatus(reason).code;
        if (pending !== undefined) await this.endpoint.discard(pending);
        throw reason;
      } finally {
        this.observeCall(operation, method.id, started, code, requestBytes, responseBytes, metrics);
      }
    } finally {
      try {
        if (binding !== undefined && !signal.aborted) await this.endpoint.closeBinding(binding);
      } finally {
        this.clockSetup = "finished";
        signal.removeEventListener("abort", abort);
        signal.throwIfAborted();
      }
    }
  }

  private observeCall(
    operation: number,
    method: string,
    started: number,
    code: string,
    requestBytes: number,
    responseBytes: number,
    metrics?: CallMetrics,
    resultId?: number,
  ) {
    this.observer?.({
      phase: "call",
      callId: operation,
      sessionId: this.sessionId,
      ...(resultId !== undefined ? { resultId } : {}),
      method,
      side: "client",
      durationMs: performance.now() - started,
      code,
      requestBytes,
      responseBytes,
      sentBytes: metrics?.sentBytes ?? 0,
      stages: metrics?.stages ?? emptyStages(),
    });
  }

  async call(
    payload: Uint8Array,
    signal: AbortSignal,
    invocation?: HostInvocation,
    reserveReply?: (want: number) => number,
  ): Promise<HostReply> {
    let operation = invocation ? "call_" + invocation.ownership : "";
    if (!invocation && payload.byteLength <= limits.maxMessageBytes) {
      const prefix = new Decoder(payload, limits.maxMessageBytes);
      prefix.rawView();
      const raw = prefix.rawView();
      if (raw.length <= 64) operation = new TextDecoder().decode(raw);
    }
    const control = [
      "close",
      "close_provider",
      "release",
      "accept_result",
      "discard_result",
      "respond",
    ].includes(operation);
    const pool = control ? "controls" : operation === "accept" ? "accepts" : "active";
    const bytes = control ? "controlBytes" : "workBytes";
    const max = control
      ? limits.maxPendingControls
      : pool === "accepts"
        ? limits.maxBindings
        : Math.min(256, limits.maxPendingCalls);
    let size = payload.byteLength + routeBytes;
    if (
      payload.byteLength > limits.maxMessageBytes ||
      this[pool] >= max ||
      size > limits.maxInFlightBytes - this[bytes]
    )
      return hostReply(
        encodeRPCFfiResponse({
          code: "resource_exhausted",
          message: "RPC admission limit exceeded",
        }),
      );

    let request: RPCFfiRequest;
    if (invocation) {
      const index = invocation.name.lastIndexOf(".");
      const handle = (n: bigint) => {
        if (n < 0n || n > BigInt(Number.MAX_SAFE_INTEGER)) throw new Error("invalid MRPC handle");
        return Number(n);
      };
      if (
        (invocation.ownership !== "data" && invocation.ownership !== "owned") ||
        (!invocation.receiverHash && (invocation.epoch !== 0n || invocation.object !== 0n)) ||
        (invocation.receiverHash && (invocation.epoch === 0n || invocation.object === 0n))
      )
        throw new Error("invalid import ownership or receiver");
      if (index <= 0 || index === invocation.name.length - 1)
        throw new Error("invalid import method");
      request = {
        version: FFI_PROTOCOL,
        operation,
        target: "",
        lease: handle(invocation.lease),
        contract: { protocol: CONTRACT_PROTOCOL, methods: [] },
        affinityKey: "",
        labels: {},
        method: {
          id: invocation.name,
          name: invocation.name.slice(index + 1),
          service: invocation.name.slice(0, index),
          contractHash: invocation.contractHash,
          resourceTypeHash: invocation.receiverHash,
          final: invocation.ownership === "data",
        },
        payload,
        requestId: 0,
        code: "",
        message: "",
        timeoutNanos: invocation.timeoutNanos,
      };
      if (invocation.receiverHash)
        request.receiver = {
          epoch: handle(invocation.epoch),
          objectId: handle(invocation.object),
          typeHash: invocation.receiverHash,
        };
    } else {
      request = decodeRPCFfiRequest(payload);
    }

    if (request.version !== FFI_PROTOCOL || request.timeoutNanos < 0n)
      throw new Error("invalid MRPC FFI version or timeout");
    this[pool]++;
    this[bytes] += size;
    try {
      if (signal.aborted) throw new RPCError("canceled", "RPC call canceled");
      return await this.handle(request, signal, (want) => {
        const header = encodeRPCFfiResponse({}).byteLength - 1;
        const n = Math.min(
          header + rawSize(want),
          limits.maxMessageBytes,
          limits.maxInFlightBytes - this.workBytes,
        );
        const grant = reserveReply ? reserveReply(n) : n;
        this.workBytes += grant;
        size += grant;
        return rawCapacity(grant - header);
      });
    } catch (reason) {
      const failure = errorStatus(reason);
      return hostReply(encodeRPCFfiResponse({ code: failure.code, message: failure.message }));
    } finally {
      this[pool]--;
      this[bytes] -= size;
      this.schedule();
    }
  }

  async close(): Promise<void> {
    if (this.closed) return;
    const cleanups: Promise<unknown>[] = [];
    for (const [id, lease] of this.leases) {
      if (lease.kind === "client") cleanups.push(this.endpoint.closeBinding(lease.binding));
      else cleanups.push(this.endpoint.closePublication(lease.publication));
      this.leases.delete(id);
    }
    for (const result of this.results.values())
      cleanups.push(this.endpoint.discard(result.endpointResult));
    this.results.clear();
    const settled = await Promise.allSettled(cleanups);
    await this.endpoint.shutdown();
    this.pump();
    this.closed = true;
    this.socket.close();
    const failure = settled.find(
      (result): result is PromiseRejectedResult => result.status === "rejected",
    );
    if (failure) throw failure.reason;
  }

  private allocateIdentity(): number {
    if (this.nextIdentity >= Number.MAX_SAFE_INTEGER)
      throw Object.assign(new Error("RPC FFI identity exhausted"), { code: "resource_exhausted" });
    return this.nextIdentity++;
  }

  private timeoutMilliseconds(timeout: bigint): number | undefined {
    if (timeout === 0n) return;
    return Math.max(1, Math.ceil(Number(timeout) / 1_000_000));
  }

  private async handle(
    request: ReturnType<typeof decodeRPCFfiRequest>,
    signal: AbortSignal,
    reserve: (want: number) => number,
  ): Promise<HostReply> {
    const timeoutMs = this.timeoutMilliseconds(request.timeoutNanos);
    switch (request.operation) {
      case "open": {
        if (
          request.contract.methods.some(
            (m) => m.id.startsWith("std.time.v1::") || m.service.startsWith("std.time.v1::"),
          )
        )
          throw new RPCError("unimplemented", "clock sampling is restricted to instance creation");
        this.checkScope(request.contract);
        const operation = this.allocateIdentity();
        const abort = () => this.endpoint.cancel(operation);
        signal.addEventListener("abort", abort, { once: true });
        try {
          const options = {
            affinityKey: request.affinityKey,
            labels: request.labels,
          };
          if (timeoutMs !== undefined) Object.assign(options, { timeoutMs });
          const binding = await this.endpoint.bind(operation, request.contract, options);
          const lease = this.allocateIdentity();
          this.leases.set(lease, { kind: "client", binding });
          return hostReply(
            encodeRPCFfiResponse({ lease, payload: this.endpoint.argumentCapacity(binding) }),
            undefined,
            () => this.closeLease(lease),
          );
        } finally {
          signal.removeEventListener("abort", abort);
        }
      }
      case "call_data":
      case "call_owned": {
        if ((request.operation === "call_data") !== Boolean(request.method.final))
          throw new RPCError("invalid_argument", "MRPC delivery does not match method");
        const operation = this.allocateIdentity();
        const started = this.observer ? performance.now() : 0;
        let metrics: CallMetrics | undefined,
          responseBytes = 0,
          code = "";
        const abort = () => this.endpoint.cancel(operation);
        signal.addEventListener("abort", abort, { once: true });
        let resultId: number | undefined;
        let pending: number | undefined;
        try {
          const lease = this.clientLease(request.lease);
          const receiver = request.receiver
            ? this.endpoint.resolveClientReference(lease.binding, request.receiver)
            : undefined;
          const decoding = this.observer ? performance.now() : 0;
          const arguments_ = this.endpoint.decodeClientEncoded(lease.binding, request.payload);
          const decodeDuration = this.observer ? performance.now() - decoding : 0;
          const result = await this.endpoint.invoke(
            operation,
            lease.binding,
            request.method,
            receiver,
            arguments_,
            timeoutMs,
            {},
            reserve,
          );
          pending = result.result;
          metrics = result.metrics;
          if (metrics) metrics.stages.decode += decodeDuration;
          if (request.method.final && result.encoded.resources().length !== 0) {
            throw Object.assign(new Error("data method returned a resource"), { code: "protocol" });
          }
          const encoding = this.observer ? performance.now() : 0;
          const response: RPCFfiResponse = {
            payload: this.endpoint.encodeClientEncoded(lease.binding, result.encoded),
          };
          responseBytes = response.payload?.byteLength ?? 0;
          if (metrics) metrics.stages.encode += performance.now() - encoding;
          if (!request.method.final) {
            const id = this.allocateIdentity();
            if (
              this.results.size + this.deciding >= limits.maxPendingResults ||
              responseBytes > limits.maxInFlightBytes - this.workBytes
            ) {
              throw new RPCError("resource_exhausted", "RPC pending result limit exceeded");
            }
            const payload = encodeRPCFfiResponse({ ...response, requestId: id });
            this.workBytes += responseBytes;
            this.results.set(id, {
              callId: operation,
              bytes: responseBytes,
              lease: request.lease,
              endpointResult: result.result,
              method: request.method,
              ...(metrics ? { metrics } : {}),
            });
            resultId = id;
            return hostReply(payload, undefined, () => this.discardResult(id));
          }
          let decided = false;
          const decide = (accepted: boolean) => {
            if (decided) return;
            decided = true;
            return accepted
              ? this.endpoint.accept(result.result).then(() => {})
              : this.endpoint.discard(result.result).then(() => {});
          };
          return hostReply(
            encodeRPCFfiResponse(response),
            () => decide(true),
            () => decide(false),
          );
        } catch (reason) {
          code = errorStatus(reason).code;
          if (pending !== undefined) await this.endpoint.discard(pending);
          throw reason;
        } finally {
          signal.removeEventListener("abort", abort);
          this.observeCall(
            operation,
            request.method.id,
            started,
            code,
            request.payload.byteLength,
            responseBytes,
            metrics,
            resultId,
          );
        }
      }
      case "accept_result":
      case "discard_result": {
        const result = this.results.get(request.requestId);
        if (!result || result.lease !== request.lease)
          throw Object.assign(new Error("RPC result is unavailable"), { code: "not_found" });
        await this.finishResult(request.requestId, request.operation === "accept_result");
        return hostReply(encodeRPCFfiResponse({}));
      }
      case "release": {
        const lease = this.clientLease(request.lease);
        if (!request.resource)
          throw Object.assign(new Error("release requires a resource"), {
            code: "invalid_argument",
          });
        const resource = this.endpoint.resolveClientReference(lease.binding, request.resource);
        const operation = this.allocateIdentity();
        const abort = () => this.endpoint.cancel(operation);
        signal.addEventListener("abort", abort, { once: true });
        try {
          await this.endpoint.closeResource(operation, resource, timeoutMs);
        } finally {
          signal.removeEventListener("abort", abort);
        }
        return hostReply(encodeRPCFfiResponse({}));
      }
      case "close":
        await this.closeLease(request.lease);
        return hostReply(encodeRPCFfiResponse({}));
      case "open_provider": {
        const provider = this.allocateIdentity();
        const publication = this.endpoint.publish(provider, request.contract, {
          name: request.target,
        });
        const lease = this.allocateIdentity();
        this.leases.set(lease, {
          kind: "provider",
          provider,
          publication,
          contract: request.contract,
          events: [],
          waiters: new Set(),
          resources: new Map(),
          ...(this.observer ? { handling: new Map() } : {}),
        });
        return hostReply(encodeRPCFfiResponse({ lease }), undefined, () => this.closeLease(lease));
      }
      case "accept": {
        const lease = this.providerLease(request.lease);
        const event = await this.nextProviderEvent(lease, signal);
        let completed = false;
        const consume = () => {
          if (completed) return;
          completed = true;
          if (event.response.operation === "call") {
            const observed = lease.handling?.get(event.response.requestId ?? 0);
            if (observed) observed.started = performance.now();
          }
          event.consumed?.();
        };
        return hostReply(encodeRPCFfiResponse(event.response), consume, () => {
          if (completed) return;
          completed = true;
          lease.events.unshift(event);
          this.notifyProvider(lease);
        });
      }
      case "respond": {
        const lease = this.providerLease(request.lease);
        const decoding = this.observer ? performance.now() : 0,
          observed = lease.handling?.get(request.requestId);
        lease.handling?.delete(request.requestId);
        const stages = observed
          ? {
              queue: (observed.started ?? decoding) - observed.queued,
              handler: observed.started === undefined ? 0 : decoding - observed.started,
              encode: observed.encode,
              decode: 0,
            }
          : undefined;
        const delivered: number[] = [],
          aliases = new Map<string, RPCResourceReference>();
        const values = request.code
          ? []
          : new Schema(lease.contract.valueTypes)
              .parse(request.payload)
              .mapResources((reference) => {
                const key = `${reference.epoch}:${reference.objectId}:${reference.typeHash}`,
                  known = aliases.get(key);
                if (known) return known;
                const resource = this.allocateIdentity();
                lease.resources.set(resource, reference);
                delivered.push(resource);
                const mapped = { epoch: 1, objectId: resource, typeHash: reference.typeHash };
                aliases.set(key, mapped);
                return mapped;
              });
        if (stages) stages.decode = performance.now() - decoding;
        void this.endpoint
          .providerComplete(
            request.requestId,
            values,
            request.code ? { code: request.code, message: request.message } : undefined,
            undefined,
            undefined,
            stages,
          )
          .then((retained) => {
            const keep = new Set(retained);
            for (const resource of delivered)
              if (!keep.has(resource)) this.queueResourceRelease(lease, resource);
          })
          .catch(() => {});
        return hostReply(encodeRPCFfiResponse({}));
      }
      case "close_provider":
        await this.closeLease(request.lease);
        return hostReply(encodeRPCFfiResponse({}));
      default:
        throw Object.assign(new Error("unknown MRPC FFI operation"), {
          code: "invalid_argument",
        });
    }
  }

  private clientLease(id: number): ClientLease {
    const lease = this.leases.get(id);
    if (lease?.kind !== "client")
      throw Object.assign(new Error("RPC lease is closed or is not a client"), {
        code: "unavailable",
      });
    return lease;
  }

  private providerLease(id: number): ProviderLease {
    const lease = this.leases.get(id);
    if (lease?.kind !== "provider")
      throw Object.assign(new Error("RPC provider lease is closed"), { code: "unavailable" });
    return lease;
  }

  private async closeLease(id: number): Promise<void> {
    const lease = this.leases.get(id);
    if (!lease) return;
    this.leases.delete(id);
    for (const [result, entry] of [...this.results]) {
      if (entry.lease !== id) continue;
      await this.finishResult(result, false).catch(() => {});
    }
    if (lease.kind === "client") {
      await this.endpoint.closeBinding(lease.binding);
    } else await this.endpoint.closePublication(lease.publication);
  }

  private async discardResult(id: number): Promise<void> {
    await this.finishResult(id, false);
  }

  private async finishResult(id: number, accept: boolean): Promise<void> {
    const result = this.results.get(id);
    if (!result) return;
    this.results.delete(id);
    this.deciding++;
    const started = this.observer ? performance.now() : 0;
    let metrics: CallMetrics | undefined,
      code = "";
    try {
      metrics = accept
        ? await this.endpoint.accept(result.endpointResult)
        : await this.endpoint.discard(result.endpointResult);
    } catch (reason) {
      code = errorStatus(reason).code;
      throw reason;
    } finally {
      this.workBytes -= result.bytes;
      this.deciding--;
      if (this.observer) {
        const stages = emptyStages();
        if (metrics)
          for (const key of Object.keys(stages) as (keyof typeof stages)[])
            stages[key] = Math.max(0, metrics.stages[key] - (result.metrics?.stages[key] ?? 0));
        this.observer({
          phase: "decision",
          callId: result.callId,
          sessionId: this.sessionId,
          resultId: id,
          method: result.method.id,
          side: "client",
          durationMs: performance.now() - started,
          code,
          requestBytes: 0,
          responseBytes: 0,
          sentBytes: Math.max(0, (metrics?.sentBytes ?? 0) - (result.metrics?.sentBytes ?? 0)),
          stages,
        });
      }
    }
  }

  private handleEndpointAction(action: RPCEndpointAction): void {
    if (action.kind === "callObserved") {
      this.observer?.(action.event);
      return;
    }
    if (action.kind === "providerCall") {
      const lease = [...this.leases.values()].find(
        (candidate): candidate is ProviderLease =>
          candidate.kind === "provider" && candidate.provider === action.provider,
      );
      if (!lease) {
        void this.endpoint.providerComplete(action.id, [], {
          code: "unavailable",
          message: "RPC guest provider is closed",
        });
        return;
      }
      try {
        const receiver =
          action.resource === undefined
            ? undefined
            : this.providerReference(lease, action.resource);
        const method = lease.contract.methods.find((candidate) =>
          receiver ? candidate.name === action.method : candidate.id === action.method,
        );
        if (!method) throw new Error(`unknown RPC provider method ${action.method}`);
        const encoding = this.observer ? performance.now() : 0;
        const values = new Schema(action.valueTypes)
          .parse(action.encoded)
          .mapResources((reference) => this.providerReference(lease, reference.objectId))
          .convert(new Schema(lease.contract.valueTypes));
        const response: RPCFfiResponse = {
          operation: "call",
          requestId: action.id,
          method,
          payload: values.bytes(),
        };
        if (receiver) response.receiver = receiver;
        if (lease.handling)
          lease.handling.set(action.id, {
            queued: performance.now(),
            encode: performance.now() - encoding,
          });
        this.queueProviderEvent(lease, { response });
      } catch (reason) {
        const failure = errorStatus(reason);
        void this.endpoint.providerComplete(action.id, [], failure);
      }
      return;
    }
    if (action.kind === "providerCancel") {
      for (const lease of this.leases.values())
        if (lease.kind === "provider") {
          lease.handling?.delete(action.id);
          this.queueProviderEvent(lease, {
            response: { operation: "cancel", requestId: action.id },
          });
        }
      return;
    }
    const lease = [...this.leases.values()].find(
      (candidate): candidate is ProviderLease =>
        candidate.kind === "provider" && candidate.resources.has(action.resource),
    );
    if (!lease) {
      this.endpoint.resourceComplete(action.id);
      return;
    }
    this.queueResourceRelease(lease, action.resource, () =>
      this.endpoint.resourceComplete(action.id),
    );
  }

  private providerReference(lease: ProviderLease, resource: number): RPCResourceReference {
    const reference = lease.resources.get(resource);
    if (!reference)
      throw Object.assign(new Error("RPC guest resource is closed"), { code: "not_found" });
    return reference;
  }

  private queueResourceRelease(
    lease: ProviderLease,
    resource: number,
    completed?: () => void,
  ): void {
    const reference = lease.resources.get(resource);
    if (!reference) {
      completed?.();
      return;
    }
    this.queueProviderEvent(lease, {
      response: { operation: "release", receiver: reference },
      consumed: () => {
        lease.resources.delete(resource);
        completed?.();
      },
    });
  }

  private queueProviderEvent(lease: ProviderLease, event: ProviderEvent): void {
    lease.events.push(event);
    this.notifyProvider(lease);
  }

  private notifyProvider(lease: ProviderLease): void {
    for (const notify of lease.waiters) notify();
    lease.waiters.clear();
    this.schedule();
  }

  private async nextProviderEvent(
    lease: ProviderLease,
    signal: AbortSignal,
  ): Promise<ProviderEvent> {
    while (!lease.events.length) {
      if (signal.aborted) throw signal.reason;
      if (lease.waiters.size >= limits.maxPendingCalls)
        throw new RPCError("resource_exhausted", "RPC provider accept limit exceeded");
      await new Promise<void>((resolve, reject) => {
        const ready = () => {
          signal.removeEventListener("abort", abort);
          resolve();
        };
        const abort = () => {
          lease.waiters.delete(ready);
          reject(signal.reason);
        };
        lease.waiters.add(ready);
        signal.addEventListener("abort", abort, { once: true });
      });
    }
    return lease.events.shift()!;
  }
}
