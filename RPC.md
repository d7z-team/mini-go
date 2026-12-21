# RPC 使用指南

MRPC 用 `.mrpc` 契约生成 Go、Mini-Go、Rust 和 TypeScript 的类型、客户端和 provider 适配代码。
同一契约支持进程内绑定，也支持通过 WebSocket Endpoint 和 Gateway 跨进程连接。

Go 侧导入 `github.com/d7z-team/mini-go/rpc`，Mini-Go 侧导入标准包 `"rpc"`。Engine、Instance
和宿主能力装配见[使用指南](USAGE.md)。组件分工见[架构说明](ARCHITECTURE.md#ffi-与-rpc)。

## 契约与生成

在项目根目录创建 `api/greeter.mrpc`。后续示例使用逻辑模块 `example.com/app`。

```text
syntax = "mrpc/v2";
namespace example.greeter.v1;

option mgo_package = "example.com/app/api";
option go_package = "example.com/app/api;greeter";
option ts_module = "./greeter";

message Request { Name string = 1; }
message Response { Message string = 1; }

service Greeter {
    Hello(request Request = 1) returns (response Response = 1);
}
```

在项目根目录生成 Go 和 Mini-Go 绑定。契约变化时，重新生成所有受影响语言的绑定。

```bash
mini-go rpc generate \
  -mgo-out api/greeter_mrpc_gen.mgo -mgo-package greeter \
  -go-out api/greeter_mrpc_gen.go \
  api/greeter.mrpc
```

同一条命令可用 `-rust-out` 和 `-ts-out` 同时生成其他语言的绑定，完整选项见 `mini-go rpc generate -h`。
`namespace` 标识契约，package 和 module 选项决定生成文件的归属。

契约支持 message、enum、service 和 resource，值支持固定宽度整数、浮点、复数、bool、string、
bytestring、slice、map 和 optional。固定宽度类型使用 `int8/16/32/64`、`uint8/16/32/64` 等名称，
不使用平台相关的 `int`、`uint` 或 `uintptr`。enum 保留 int32 范围内的未知值；nil、空集合和
optional 缺省保持可区分。

| 声明 | Go / Mini-Go | Rust / TypeScript | 传输语义 |
| --- | --- | --- | --- |
| `string` | `string` | `String` / `string` | 严格 UTF-8，保留开头的 U+FEFF |
| `bytestring` | `string` | `Vec<u8>` / `Uint8Array` | 任意字节，空串长度为零 |
| `[]uint8` | `[]uint8` | `Option<Vec<u8>>` / `Uint8Array \| null` | 区分 nil 和空切片 |

例如 `Echo(s bytestring = 1) returns(out bytestring = 1)` 可原样传递 `"\xff\x00\x80a"`。
动态 API 使用类型名 `bytestring` 和 bytes 数据。缺省值用 `optional[bytestring]` 表示。
在 Go 和 Mini-Go 中，`map[string][]bytestring` 对应 `map[string][]string`，`optional[map[string]bytestring]` 对应 `*map[string]string`。
map 键可用 `string`、`bool` 或固定宽度整数。需要二进制键时，可约定使用含 `bytestring` 键的消息列表，接收方按字节内容检查重复。

### 契约变更

用 `mini-go rpc diff OLD NEW` 比较两个版本。参数可以是单个文件、以逗号分隔的一组文件或同一命名空间的目录。
导入优先从对应版本的根文件目录解析，再从工作目录解析。输出包括方法变化、依赖传播、资源身份和需要重新生成的绑定。
契约标识按整个命名空间计算。即使只增加一个方法，旧标识也无法绑定新版本。
仅修改生成选项时，契约标识保持不变。`diff` 会列出这些选项及受影响的上层契约，重新生成绑定后新配置才生效。
独立发布的服务使用不同的版本化命名空间，先并行发布，再排空旧租约。
传输协议使用 Endpoint v14，实例与 Host 使用 FFI v7。部署时同步更新通信两端、Gateway 和标准库镜像。

### 二进制载荷

生成客户端和 provider 直接使用绑定的类型表读写字节。低层接口可用 `Schema` 校验载荷并取得
`EncodedValues`，需要逐项处理时再构造动态值。解析成功后调用方可以复用原输入缓冲区。
Go 和 Mini-Go 的 `Bytes()`、TypeScript 的 `bytes()` 返回独立副本，Rust 的 `bytes()` 返回只读借用。
资源引用仍由所属绑定管理。生成的 map 解码器会拒绝重复键。

## Mini-Go 调用 Go

将以下脚本保存为 `api/greeter.mgo`，与生成的客户端放在同一个包。

```go
package greeter

import "rpc"

func Greeting() string {
	client := NewGreeterClient(rpc.ClientOptions{TimeoutNanoseconds: 5_000_000_000})
	defer client.Close()
	response, err := client.Hello(Request{Name: "Mini-Go"})
	if err != nil {
		panic(err)
	}
	return response.Message
}
```

按 [Go 嵌入示例](USAGE.md#完整嵌入示例)编译 `example.com/app/api`，将 `Greeting` 注册为 `greeting` 命名入口。
Go 宿主导入 `greeter "example.com/app/api"`，注册生成的 provider 并把 RPC Host 注入 Instance。

```go
provider, err := greeter.NewGreeterProvider(greeterHandler{})
if err != nil {
	return err
}
host, err := rpc.NewHost(rpc.HostOptions{Providers: []rpc.Provider{provider}})
if err != nil {
	return err
}
defer host.Close()

instance, err := program.Instantiate(ctx, runtime.InstanceOptions{FFI: host})
if err != nil {
	return err
}
defer instance.Close()
result, err := instance.Call(ctx, "greeting")
if err != nil {
	return err
}
message, ok := result.Values[0].StringValue()
if !ok {
	return fmt.Errorf("unexpected greeting type %s", result.Values[0].Type())
}
fmt.Println(message)
return nil
```

宿主实现的 handler 应检查调用 context。

```go
type greeterHandler struct{}

func (greeterHandler) Hello(ctx context.Context, request greeter.Request) (greeter.Response, error) {
	if err := ctx.Err(); err != nil {
		return greeter.Response{}, err
	}
	return greeter.Response{Message: "Hello, " + request.Name + "!"}, nil
}
```

## Go 客户端与 Mini-Go 服务

同一个 Go provider 也可通过 `NewLocalBinder` 在本地调用，以下片段使用上例的 `ctx` 和 `provider`。

```go
binder, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, provider)
if err != nil {
	return err
}
client, err := greeter.BindGreeterClient(ctx, binder, rpc.BindOptions{})
if err != nil {
	return err
}
defer client.Close()
response, err := client.Hello(ctx, greeter.Request{Name: "Go"})
if err != nil {
	return err
}
fmt.Println(response.Message)
return nil
```

Go 调用使用 `context.Context` 控制取消和期限。需要按 labels、affinity 或权重选择多个实例时，
使用 Router。

要由 Mini-Go 提供服务，在同一个 `greeter` 包中实现生成的接口并调用 `ServeGreeter`。

```go
type greeterHandler struct{}

func (greeterHandler) Hello(ctx *rpc.Context, request Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	return Response{Message: "Hello, " + request.Name + "!"}, nil
}

func Serve() error {
	return ServeGreeter(greeterHandler{}, rpc.ServerOptions{Name: "worker-1"})
}
```

Go 宿主在 `rpc.HostOptions.PublishProvider` 回调中向应用的注册表发布服务，返回撤销发布的清理函数。
将 `Serve` 注册为 `serve` 命名入口。
用 `instance.Call(ctx, "serve")` 运行它。需要显式管理执行时，用 `instance.Start("serve")` 取得句柄，
调用 `execution.Wait(ctx)` 推进执行。取消后用独立的清理 context 调用 `execution.WaitScope`，再关闭实例和 Host。

**长驻服务**在同一入口内处理的请求共享 scope 的墙钟期限和累计步数。
按[实例限额](USAGE.md#program-与-instance)配置服务周期，同时保留逐请求期限和宿主关闭机制。

## 调用期限、错误与资源

Go handler 返回 `rpc.StatusError`，Mini-Go handler 使用 `rpc.NewError`；调用方用 `rpc.CodeOf`
判断状态。常见状态包括 `invalid_argument`、`not_found`、`canceled`、`deadline_exceeded`、
`unimplemented`、`failed_precondition`、`unavailable`、`resource_exhausted` 和 `protocol`。

Mini-Go 的 `ClientOptions.TimeoutNanoseconds`、Go 的 `context`、TypeScript 的 `timeoutMs` 或
`AbortSignal` 约束调用方发起的操作。Mini-Go 超时逐次应用于绑定、调用和决定。已有总期限时，每跳只传递剩余时间。
超时或断线后业务可能已生效，框架不会自动重试有副作用的调用。

资源属于创建它的绑定和服务实例。使用后显式关闭资源客户端，断线重连后重新绑定和创建资源。
Go handler 在返回前调用 `rpc.Export` 导出资源。同一回复中的多个引用经过 Router 转发后仍指向同一资源。

生成器按返回类型确定交付方式。纯数据方法使用 Final，服务端完成决策后交付终态。
含资源的方法使用 Provisional，调用方解码成功后执行 `Accept`，放弃结果时执行 `Discard`。
使用低层 `RouteSet.Call` 时应及时决定待决结果，以释放名额和字节额度。
各端用 Go `Method.Final`、Rust `Method.final_result` 和 TypeScript `RPCMethod.final` 声明交付方式。

## 元数据与观测

metadata 由调用方提供，不能用作身份凭据。每组最多 64 项、16 KiB，键可用小写字母、数字、`.`、`_`、`-`。

| 语言 | 请求与响应 |
| --- | --- |
| Go | `WithMetadata`、`RequestMetadata` 和 `SetResponseMetadata`，响应头和 trailers 见 `Result` 或 `StatusError` |
| Rust | `CallContext.metadata`、`response_metadata` 及结果或状态字段 |
| TypeScript 独立连接 | 调用选项 `metadata` 和 `onMetadata`，服务端使用 `setResponseMetadata` |

用 Endpoint 或 FFI Host 的 `Observer`（Rust 和 TypeScript 为 `observer`，TypeScript VM 为 `rpcObserver`）
记录调用状态、载荷大小和阶段耗时。Endpoint 的发送字节数包含 MRPC 帧头，不含 WebSocket 和 TLS 开销。
用会话号与调用号关联调用和结果决策。回调应快速返回。

## 容量与大文件传输

| 范围 | 默认值 |
| --- | --- |
| Go 和 Rust Host | 1024 个会话，共享 128 MiB 和 256 个工作名额 |
| 每个 Host 会话 | 跨绑定累计 16 MiB，在途调用和待决结果各 1024 个 |
| 每个 Endpoint | 物理帧 1 MiB，单条逻辑消息 8 MiB，在途数据 16 MiB，待处理调用和结果各 1024 个 |
| Go Gateway | 512 个连接，共享 128 MiB 缓冲和 256 个 handler 名额 |
| Go Gateway 期限 | 读取 HTTP 头和协议握手各 5 秒，handler 和关停各 30 秒 |
| Rust Gateway | 共享 512 MiB 缓冲和 1024 个 handler 名额 |

Endpoint 的 `MaxInFlightBytes` 一半用于接收，另一半用于发送和保留结果，因此至少要设为 `MaxMessageBytes` 的两倍。
接收方消费消息后归还额度，待确认结果占用额度直到决策或清理。传输层分帧仍受单条逻辑消息上限约束，
消息大小包含协议字段。
Mini-Go 的文件和控制台按最多 256 KiB 一块读写，实际大小受绑定、消息封装和 [VM 边界限制](USAGE.md#program-与-instance) 约束。
标准 provider 在读取前预留回复空间。容量不足时缩短读取或返回 `resource_exhausted`。
传输 1 GiB 文件可用 `io.Copy` 或循环处理每次 `Read` 的 `buf[:n]`，先消费数据再处理错误。
`ReadFile` 仍需容纳完整文件。Mini-Go 的 `ReadAt`、`Write` 和 `WriteAt` 自动分块，错误时返回已确认的长度。
同一句柄上的逻辑写入按顺序进行，跨句柄写入可能交错。
目录句柄按正数分页，短页后仍可能有数据。Mini-Go 的 `File.ReadDir(n)` 在 n ≤ 0 时汇集到 EOF，`os.ReadDir` 按名称排序。
目录每个句柄最多暂存一项及其错误。同一会话的暂存上限为一条消息，另计入共享预算。读取、重定位或关闭时释放。
无法暂存单项时，先交付已有条目，后续读取返回 `resource_exhausted`，可重新打开目录或重置游标。

自定义 Go 和 Rust provider 可在契约中用 `option reserve_reply = "fileHandle.Read fileHandle.ReadAt";`
为纯数据返回的 Final 方法预留回复空间，见[标准库契约](stdlib/host/os/types.mrpc)。
用空格分隔 `服务名.方法名` 或 `资源名.方法名`，每项只写一次。处理函数应按实际额度限制读取量并留出编码开销。
Go 用 `rpc.ReplyLimits(ctx)` 获取额度，预留调用通过 `SetResponseMetadata` 设置非空响应头或 trailers 会返回 `resource_exhausted`。

Go 使用 `gateway.ServerOptions.Budget`，Rust 使用 `EndpointOptions.budget` 配置跨连接共享预算。
共享预算为控制消息保留八分之一的字节额度。独立创建 Go Endpoint 时，`MaxCallDuration` 零值表示
本端不额外限制 handler 时长，调用方设置的期限仍然有效。

## 远程连接与路由

Go 的 `router.New(options)` 返回 `(*Router, error)`，默认配置可用 `router.NewDefault()`。
Endpoint 在握手后按双方较小的 `MaxMethods` 分别限制方法、类型和标签数量。绑定超限返回
`resource_exhausted`，调用方可以在同一连接上调整参数后重新绑定。
`rpc/router.Router` 按标签、亲和键和权重选择 provider。绑定完成后固定所选实例，重新选择
需要建立新客户端。Endpoint 支持 `ws://`、`wss://` 和 `ws+unix:///绝对路径`。

在本地启动 Gateway。

```bash
mini-go gateway -listen ws://127.0.0.1:8080/rpc
```

脚本应用通过 Gateway 连接已发布的服务。

```bash
mini-go -C ./consumer run -rpc ws://127.0.0.1:8080/rpc .
```

Go 应用可用 `gateway.Dial` 创建 Endpoint，并将其作为客户端 Binder 或 Mini-Go Host 的 fallback。
Endpoint 由创建方关闭；`wss://` 监听还需要 `-tls-cert` 和 `-tls-key`。

Go 应用通过 `gateway.ServerOptions` 配置[会话和共享预算](#容量与大文件传输)，CLI 选项见 `mini-go gateway -h`。

## TypeScript / JavaScript

生成 TypeScript 绑定，将下例保存为 `src/client.ts`。使用 NodeNext 构建 ESM 时，相对导入写编译后的 `.js` 扩展名。

```bash
mini-go rpc generate -ts-out src/greeter.ts api/greeter.mrpc
```

```ts
import { connectRPC } from "@d7z-team/mini-go/rpc";
import { GreeterClient } from "./greeter.js";

const connection = await connectRPC("wss://example.test/rpc");
try {
  const client = await GreeterClient.bind(connection, {
    labels: { zone: "local" },
  });
  try {
    console.log(
      await client.hello({ name: "TypeScript" }, { timeoutMs: 5_000 }),
    );
  } finally {
    await client.close();
  }
} finally {
  await connection.close();
}
```

生成的 `createGreeterProvider` 可通过 `connection.publish` 发布 handler。64 位整数映射为 `bigint`，
`bytestring` 映射为 `Uint8Array`，`[]uint8` 映射为 `Uint8Array | null`。map 使用 `Map` 或 `null`，
缺省的 optional 值使用 `undefined`。浏览器部署见
[TypeScript README](playground/runtime-typescript/README.md#浏览器部署)。

## Rust

启用 `rpc` 使用本地绑定、Router、Endpoint 和 FFI Host。需要远程传输时再启用 `rpc-gateway`。

```bash
mini-go rpc generate \
  -rust-out src/greeter.rs -rust-module crate::greeter api/greeter.mrpc
```

生成的 handler trait、provider、`LocalBinder`、客户端 `bind` 和 `gateway::dial` 构成 Rust 侧主要
入口。`Router::new` 返回 `Result`，显式配置的各项 `Limits` 必须为正数。
应用应在关闭 Tokio runtime 前等待 Host、Endpoint 和 Router 完成 shutdown，详细 API 见
[Rust 使用指南](playground/runtime-rust/USAGE.md)。

## 服务替换与关闭

代码热更新不会自动替换 provider 或迁移 resource。更新服务时准备新 provider，通过 Router 原子
替换 publication；新 binding 使用新实现，旧 binding 和 resource 继续由原 owner 清理。

Go Endpoint 的 `BeginDrain` 和 `Drain`、Rust 的 `begin_drain` 和 `drain`、TypeScript 连接的 `drain`
停止接纳新绑定和调用，等待在途调用与结果决策。决策、释放和续租仍可继续。期限到达后关闭连接。
Go Gateway 在连接清理完成后归还连接名额。

停止新请求后，先关闭 Instance，再关闭 Host、客户端、连接和 Router，最后释放业务后端。
关闭等待的 context 只控制本次等待，已经开始的清理会继续。
