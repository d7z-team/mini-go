# RPC 使用指南

MRPC 用 `.mrpc` 契约生成 Go、Mini-Go、Rust 和 TypeScript 的类型、客户端和 provider 适配代码。
同一契约支持进程内绑定，也支持通过 WebSocket Endpoint 和 Gateway 跨进程连接。

Go 侧导入 `github.com/d7z-team/mini-go/rpc`，Mini-Go 侧导入标准包 `"rpc"`。Engine、Instance
和宿主能力装配见[使用指南](USAGE.md)。组件分工见[架构说明](ARCHITECTURE.md#ffi-与-rpc)。

## 契约与生成

在项目根目录创建 `api/greeter.mrpc`。后续示例使用逻辑模块 `example.com/app`。

```text
syntax = "mrpc/v1";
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

用 `-rust-out` 和 `-ts-out` 可同时生成其他语言的绑定。package 和 module 选项决定生成文件的归属，完整选项见 `mini-go rpc generate -h`。

同一 `namespace` 的声明可分在多个文件中。可按顺序列出所有根文件，或用 `-siblings` 指定其中一个文件，按文件名顺序选取同目录、同命名空间的 `.mrpc`。
`import model "api/model.mrpc"` 从命令工作目录读取单个文件，别名只在声明它的文件内有效。

契约支持 message、enum、service 和 resource，值支持固定宽度整数、浮点、复数、bool、string、
bytestring、slice、map 和 optional。固定宽度类型使用 `int8/16/32/64`、`uint8/16/32/64` 等名称，
整数位宽与运行平台无关。enum 保留 int32 范围内的未知值。nil、空集合和 optional 缺省保持可区分。

| 声明 | Go / Mini-Go | Rust / TypeScript | 传输语义 |
| --- | --- | --- | --- |
| `string` | `string` | `String` / `string` | 严格 UTF-8，保留开头的 U+FEFF |
| `bytestring` | `string` | `Vec<u8>` / `Uint8Array` | 任意字节，空串长度为零 |
| `[]uint8` | `[]uint8` | `Option<Vec<u8>>` / `Uint8Array \| null` | 区分 nil 和空切片 |

动态 API 用 `bytestring` 和 bytes 数据传递任意字节。Go 和 Mini-Go 用指针表示 optional，例如 `optional[bytestring]` 对应 `*string`。
map 键可用 `string`、`bool` 或固定宽度整数。需要二进制键时，可约定使用含 `bytestring` 键的消息列表，接收方按字节内容检查重复。

### 契约变更

用 `mini-go rpc diff OLD NEW` 比较两组契约。每个参数可以是单个文件、以逗号分隔的一组文件或同一命名空间的目录。
每组导入先从该组首个根文件的目录解析，文件不存在时再从工作目录解析。

`diff` 列出声明、资源标识、生成选项和依赖的变化，并指出需要重新生成绑定的命名空间。
契约标识按命名空间计算。生成选项不参与计算，但会影响生成的代码。

### 二进制载荷

生成客户端和 provider 直接使用绑定的类型表读写字节。低层接口可用 `Schema` 校验载荷并取得
`EncodedValues`，需要逐项处理时再构造动态值。解析成功后调用方可以复用原输入缓冲区。
Go 和 Mini-Go 的 `Bytes()`、TypeScript 的 `bytes()` 返回独立副本，Rust 的 `bytes()` 返回只读借用。

类型表与内联类型名均使用非空、无空白字符的 UTF-8 原文。容器元素须匹配声明类型，命名枚举使用有符号 32 位整数。
生成的 map 解码器会拒绝重复键。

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

### 发布为 Go 扩展

在生成绑定的目录添加 `api/extension.go`，随 Go 模块发布。源码声明的必需能力与 provider 的 `Capability` 使用同一个名称。

```go
package greeter

import (
	"embed"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/extension"
	"github.com/d7z-team/mini-go/stdlib/host"
)

//go:embed greeter.mgo greeter_mrpc_gen.mgo
var sources embed.FS

// Extension 将 Greeter 脚本和宿主服务一起提供给嵌入方。
func Extension(handler GreeterHandler) extension.Extension {
	const (
		path       = "example.com/app/api"
		capability = "greeter"
	)
	return extension.Extension{
		Library: func() (minigo.Library, error) {
			lib, err := minigo.NewModuleLibrary("greeter", path, sources)
			if err != nil {
				return minigo.Library{}, err
			}
			return lib.WithRequirements(map[string][]minigo.HostCapability{path: {capability}})
		},
		NewProvider: func() (host.Provider, error) {
			provider, err := NewGreeterProvider(handler)
			return host.Provider{Capability: capability, RPC: provider}, err
		},
	}
}
```

在[嵌入示例](USAGE.md#标准库与第三方扩展)中调用
`runApp(ctx, sources, extension.Set{greeter.Extension(greeterHandler{})})`。
`sources` 只提供应用源码。主包导入 `"example.com/app/api"` 和 `"fmt"` 后，
运行 `fmt.Println(greeter.Greeting())` 会打印 `Hello, Mini-Go!`。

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

需要按标签、亲和键或权重选择服务实例时，改用 [Router](#远程连接与路由)。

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

Go 宿主在 `rpc.HostOptions.PublishProvider` 回调中发布服务并返回撤销发布的清理函数。
将 `Serve` 注册为 `serve` 入口，用 `instance.Call(ctx, "serve")` 运行。
需要等待取消后的清理时，用 [`Start` 和 `Wait`](USAGE.md#program-与-instance) 驱动入口，再用独立的 context 调用 `WaitScope`。

**长驻服务**在同一入口内处理的请求共享 scope 的墙钟期限和累计步数。
按[实例限额](USAGE.md#program-与-instance)配置服务周期，同时保留逐请求期限和宿主关闭机制。

## 调用期限、错误与资源

Go handler 返回 `rpc.StatusError`，Mini-Go handler 使用 `rpc.NewError`。调用方用 `rpc.CodeOf` 判断[状态码](rpc/status.go)。

Mini-Go 的 `ClientOptions.TimeoutNanoseconds`、Go 的 `context`、TypeScript 的 `timeoutMs` 或
`AbortSignal` 约束调用方发起的操作。Mini-Go 对绑定、调用、确认结果、释放资源和关闭绑定分别计时，丢弃待决结果时不使用该超时。
已有总期限时，每跳只传递剩余时间。
超时或断线后业务可能已生效，框架不会自动重试有副作用的调用。

资源属于创建它的绑定和服务实例。使用后显式关闭资源客户端，断线重连后重新绑定和创建资源。
同一回复中的多个引用经过 Router 转发后仍指向同一资源。

生成客户端和 Mini-Go 的 `Client.Call` 按绑定方法交付结果。纯数据方法直接返回终态结果（Final），不占待决名额。
可返回资源的方法产生待决结果（Provisional），客户端在解码成功后确认，失败时丢弃。

- Mini-Go 需要自行接收待决资源时，用 `CallOwned(method, receiver, arguments)`。取得结果后用 `defer result.Discard()` 处理提前返回，解码成功后调用 `Accept`。
- Go 的生成绑定负责导出 handler 返回的资源。使用低层接口时，handler 用 `rpc.Export` 导出资源，`RouteSet.Call` 的调用方用 `Accept` 或 `Discard` 结算待决结果。

## 元数据与观测

metadata 由调用方提供，不能用作身份凭据。每组最多 64 项、16 KiB，键可用小写字母、数字、`.`、`_`、`-`。

| 语言 | 请求与响应 |
| --- | --- |
| Go | `WithMetadata`、`RequestMetadata` 和 `SetResponseMetadata`，响应头和 trailers 见 `Result` 或 `StatusError` |
| Rust | `CallContext.metadata`、`response_metadata` 及结果或状态字段 |
| TypeScript 独立连接 | 调用选项 `metadata` 和 `onMetadata`，服务端使用 `setResponseMetadata`，错误响应见 `RPCStatus.metadata` 与 `trailers` |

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

Endpoint 的 `MaxInFlightBytes` 一半用于接收，另一半用于发送和保留结果，至少设为 `MaxMessageBytes` 的两倍。
分帧后的逻辑消息仍有上限，协议字段计入大小。待决结果在确认、丢弃或清理前占用额度。

[标准库文件](USAGE.md#标准库)、控制台和[进程管道](USAGE.md#外部命令)每块最多 256 KiB，实际大小还受绑定和 [VM 限额](USAGE.md#program-与-instance)约束。管道的每个读端另有累计限额。

Go 和 Rust provider 可用 [`reserve_reply`](stdlib/host/os/types.mrpc) 为 Final 方法预留回复空间。
处理函数应按可用额度限制读取量并留出编码开销。Go 用 `rpc.ReplyLimits(ctx)` 查询额度。
预留调用设置非空响应头或 trailers 会返回 `resource_exhausted`。

跨连接共享预算用 Go 的 `gateway.ServerOptions.Budget` 或 Rust 的 `EndpointOptions.budget` 配置。
独立 Go Endpoint 的 `MaxCallDuration` 为零时只受调用方设置的期限约束。

## 远程连接与路由

三端均支持 `ws://` 和 `wss://`。Unix 上的 Go 和 Rust 客户端还可用 `ws+unix:///绝对路径` 连接 Gateway。
Router 按标签、亲和键和权重选择 provider。绑定后固定使用所选实例，需要重新选择时创建新客户端。

在本地启动 Gateway。

```bash
mini-go gateway -listen ws://127.0.0.1:8080/rpc
```

脚本应用通过 Gateway 连接已发布的服务。

```bash
mini-go -C ./consumer run -rpc ws://127.0.0.1:8080/rpc .
```

CLI 用 `-rpc` 绑定本地未提供的业务服务。[进程服务](USAGE.md#外部命令)和[实例时钟](USAGE.md#实例时钟)由本地宿主提供。
启用 `wss://` 监听时传入 `-tls-cert` 和 `-tls-key`。其他选项见 `mini-go gateway -h`。

Go 应用用 `gateway.Dial` 创建 Endpoint，作为客户端 Binder 或 [Host 的回退服务](USAGE.md#宿主能力)，由创建方关闭。
自建路由用 `router.NewDefault()` 或 `router.New(options)`。Gateway 的[会话和共享预算](#容量与大文件传输)由 `gateway.ServerOptions` 配置。

绑定时，方法标识相同但契约不匹配会返回 `failed_precondition`。双方协商的 `MaxMethods` 分别限制方法、类型和标签数量。超限返回 `resource_exhausted`，可调整参数后在同一连接上重新绑定。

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

`connectRPC` 在单独的 Worker 中建立连接。用 `connection.publish` 发布 `createGreeterProvider` 创建的服务。
使用完毕后显式关闭资源和客户端，`connection.close()` 等待本地清理完成。
自定义 RPC Worker 发送 [`providerCall`](playground/runtime-typescript/src/rpc/protocol.ts) 时，`encoded` 传入完整的 `Uint8Array` 参数载荷，`valueTypes` 按绑定槽位排列。内联类型用空数组，零参数载荷为 `Uint8Array.of(0)`。

64 位整数映射为 `bigint`，map 使用 `Map` 或 `null`，缺省的 optional 值使用 `undefined`。
见[字节类型映射](#契约与生成)与[浏览器部署](playground/runtime-typescript/README.md#浏览器部署)。

## Rust

启用 `rpc` 使用本地绑定、Router、Endpoint 和 FFI Host。需要远程传输时再启用 `rpc-gateway`。

```bash
mini-go rpc generate \
  -rust-out src/greeter.rs -rust-module crate::greeter api/greeter.mrpc
```

[本地绑定示例](playground/runtime-rust/tests/rpc_generated.rs)用生成的 provider 创建 `LocalBinder` 并绑定客户端。远程连接用 `gateway::dial`。
`Router::new` 返回 `Result`，显式配置的各项 `Limits` 必须为正数。关闭 Tokio runtime 前，等待 Host、Endpoint 和 Router 完成清理。

## 服务替换与关闭

[代码热更新](USAGE.md#热更新)和服务替换彼此独立。通过 Router 原子替换已发布的服务后，新绑定使用新实现，原服务继续处理已有绑定及其资源，直至清理完成。

Go Endpoint 的 `BeginDrain` 和 `Drain`、Rust 的 `begin_drain` 和 `drain`、TypeScript 连接的 `drain`
停止接纳新绑定和调用，等待在途调用与结果决策。决策、释放和续租仍可继续。期限到达后关闭连接。
Go Gateway 在连接清理完成后归还连接名额。

停止新请求后，先关闭 Instance，再关闭 Host、客户端、连接和 Router，最后释放业务后端。
关闭等待的 context 只控制本次等待，已经开始的清理会继续。
