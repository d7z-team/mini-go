# Mini-Go TypeScript Runtime

这个包在浏览器和 Node.js 中执行 Go 预编译的 Mini-Go bytecode，提供 Worker 隔离、调试和 MRPC。

Node.js 入口要求 Node.js 24.11 或更高版本。浏览器入口使用 ESM 和模块 Worker，支持静态站点与 Vite 应用。

## 安装与入口

在应用目录安装 `git` 标签指向的快照并锁定版本。版本中 `.g` 后的七位是 Git 提交短哈希，
可据此安装同一次提交构建的 Go CLI。

```bash
npm install --save-exact @d7z-team/mini-go@git
version=$(node -p "require('./package.json').dependencies['@d7z-team/mini-go']")
go install "github.com/d7z-team/mini-go/cmd/mini-go@${version##*.g}"
```

| 入口 | 用途 |
| --- | --- |
| `@d7z-team/mini-go` | 加载 bytecode、运行实例、宿主调用和热更新 |
| `@d7z-team/mini-go/tools` | 对预编译程序创建或连接调试会话 |
| `@d7z-team/mini-go/rpc` | 连接 WebSocket MRPC 服务 |

同一个公开入口会根据 Node.js 或浏览器的 ESM 条件选择对应实现。应用不需要直接导入 Worker 文件。

## 运行 bytecode

按[导出执行镜像](../../USAGE.md#导出执行镜像)生成 `image.json`、`symbols.json` 和 `sources.json`。
示例入口 `default` 无参数，返回整数 42。在镜像目录运行以下 Node.js ESM 脚本。
`createRuntime` 为每个实例创建独立 Worker。

```ts
import { readFile } from "node:fs/promises";
import { createRuntime } from "@d7z-team/mini-go";

const image = await readFile("image.json");
const runtime = await createRuntime(image, {
  limits: { maxSteps: 1_000_000 },
});

try {
  const execution = runtime.start("default");
  const snapshot = await execution.result;
  await execution.settled;
  console.log(snapshot.roots);
} finally {
  await runtime.close();
}
```

`execution.result` 在入口返回或失败时完成；`execution.settled` 等待该 scope 派生的 task、timer 和宿主调用
完成。`execution.cancel()` 取消整个 scope。`runtime.close()` 停止接纳新工作并等待 Worker 清理；只有调用方
无法继续等待时才使用 `runtime.terminate()`。

带参数的入口可用包导出的 `values.int(10n)` 等构造实参并传入 `runtime.start(name, args)`。
`values.string("中文")` 编码 UTF-8 文本，遇到未配对的代理项会报错。
`values.string(Uint8Array.of(255, 0, 128, 97))` 将视图中的字节复制为 Mini-Go 字符串。
`values.bytes` 构造 `[]byte`。

64 位 guest 整数使用 `bigint`，字节使用 `Uint8Array`。返回的 `Snapshot` 独立拥有数据，并用 `objects` 和
`HostAddress` 保留对象别名与循环。执行镜像、调用参数和补丁输入在 Worker 边界复制，调用方保留原始
buffer 的所有权。调用参数中的宿主值可以共享子对象，但不能包含循环引用或已 detach 的 `ArrayBuffer`。

## 浏览器部署

将上述 `image.json` 放在静态站点根目录。Vite 应用可以按 npm 包名导入公开入口。

```ts
import { createRuntime } from "@d7z-team/mini-go";

const response = await fetch("/image.json");
if (!response.ok) throw new Error(`image: HTTP ${response.status}`);
const runtime = await createRuntime(await response.arrayBuffer());
try {
  const execution = runtime.start("default");
  const snapshot = await execution.result;
  console.log(snapshot.roots);
  await execution.settled;
} finally {
  await runtime.close();
}
```

直接使用静态服务器时，将包内 `dist/browser/`、`dist/chunks/` 和 `dist/assets/` 按原相对位置一起部署。
例如部署到 `/sdk/` 时，可以在模块脚本中从 `/sdk/browser/index.js` 导入 `createRuntime`。
RPC 和调试入口分别为 `/sdk/browser/rpc.js`、`/sdk/browser/tools.js`。也可用 import map 将包名及两个子路径映射到这些 URL。
入口会按相对路径加载代码块和 Worker。`createRuntime` 的 `workerUrl` 可指定自托管的 VM Worker 地址。
业务镜像和调试文件可独立部署。

## 宿主能力

在上面的 `createRuntime` 选项中加入 `provider`，由调用方线程处理路由、二进制载荷和取消信号。

```ts
import type { Options } from "@d7z-team/mini-go";

const options: Options = {
  capabilities: ["example.echo"],
  async provider({ route, payload, signal }) {
    signal.throwIfAborted();
    if (route !== "example.echo") throw new Error(`unknown route: ${route}`);
    return Uint8Array.from(payload);
  },
};
```

用 `createRuntime(image, options)` 创建实例，并像运行示例一样在 `finally` 中关闭。
使用 `providerModule` 时，VM Worker 加载模块的 `call` 和可选 `close`。该入口也可返回 `HostReply`，
通过 `consumed` 或 `discard` 收到一次结果交付决定。两个入口都应响应 `AbortSignal`，Worker 模块的
`close` 负责回收尚未释放的资源。

## 热更新

初版与候选镜像均使用 Go CLI 的 `-code-mode reloadable` 构建。
`runtime.patch(nextImage)` 会先校验候选镜像，再在安全点原子发布。已有命名结构的字段变更会返回
`type_shape_changed`，当前程序继续运行。执行版本在启动时确定，运行中的调用帧、闭包和 defer 继续使用原版本。
新启动的执行使用新版本。标识和类型均相同的全局变量保留原值。

## 资源限制与计算指令

`limits` 的默认值包括 64 MiB guest 存储、128 MiB 已计费驻留容量、256 个 task、512 层调用、
1024 个待处理事件、8 个 revision 和 1024 个动态类型（合计至多 4 MiB）。
`maxSteps` 默认 1 亿，使用 `UNLIMITED_STEPS` 解除步数限制。可从宿主管理调用取消和关闭期限。
`stats()` 返回实例状态和累计执行统计。加载默认接受至多 64 MiB 镜像和包体总长，以及 513 个包（含根包）。

`createRuntime(image, { load: { supportedExtensions: ["find_byte"] } })` 将实例的可选计算操作限定为字节查找。
可用集合取本端实际实现与配置集合的交集，其他计算路径使用源码回退。空数组选择源码回退，省略选项使用本端实际实现的操作。
热补丁保留实例策略。参见[手写 VM 汇编](../../USAGE.md#手写-vm-汇编)。

## 调试预编译程序

将同一次构建的三个文件放在静态站点根目录。下例在 `Answer` 的返回语句处暂停。

```ts
import { createDebugSession } from "@d7z-team/mini-go/tools";

const [image, symbols, sources] = await Promise.all([
  fetch("/image.json").then((r) => r.arrayBuffer()),
  fetch("/symbols.json").then((r) => r.arrayBuffer()),
  fetch("/sources.json").then((r) => r.json()),
]);
const debug = await createDebugSession(image, { symbols: new Uint8Array(symbols), sources });
try {
  await debug.request("setBreakpoints", {
    source: { path: "mini-go://sample/main.mgo" },
    breakpoints: [{ line: 3 }],
  });
  await debug.request("configurationDone");
  for await (const event of debug.watch()) {
    if (event.event === "stopped") break;
    if (event.event === "terminated") break;
  }
} finally {
  await debug.dispose();
}
```

`createDebugSession` 拥有新实例，`dispose()` 会关闭它。`attachDebugSession(runtime, { sources })`
借用已有实例，调用方负责最终关闭 runtime。源码路径取自映射的键。构建命令见[导出执行镜像](../../USAGE.md#导出执行镜像)。

## 实例时钟

`createRuntime` 默认从 Unix 纪元起按实例经过时间计时。用 `clock: "system"` 选择 Worker 的系统时间，或用
`clock: { seconds: 123n, nanoseconds: 0 }` 指定起点。两者都优先于远端授时。

远端授时需从 `@d7z-team/mini-go/rpc` 导入 `ClockContract`，并传入 `{ rpcUrl, fallbackContracts: [ClockContract] }`。
初始镜像含取时指令时，Worker 在模块初始化前采样一次，后续使用 `performance.now()` 推进。
热更新、服务缺失和失败处理见[实例时钟](../../USAGE.md#实例时钟)。

## MRPC

`createRuntime` 的 `rpcUrl` 在 VM 实例的 Worker 内建立 MRPC 会话，支持 Mini-Go 生成客户端的具名调用。
指定 `fallbackContracts` 后，仅列出的方法可绑定，业务契约也需同时列出。
空列表禁用所有回退绑定。若远端开放[进程服务](../../USAGE.md#外部命令)，`os/exec` 发起的命令在服务端运行。
独立使用 `@d7z-team/mini-go/rpc` 时，`connectRPC(url, options)` 在单独的 RPC Worker 中建立连接。生成的 TypeScript
binding 可以通过 `RPCConnection.bind` 使用远端服务，也可以通过 `publish` 提供服务。

VM 的 `maxFfiBytes` 同时约束在途路由、请求和回复，默认 8 MiB。`maxFfiResultBytes` 另外限制单次回复。
Worker 持有独立的请求字节，调用方可以继续使用自己的输入缓冲区。Host 观测使用 `sessionId` 与 `callId` 关联调用和决定。

`Schema.parse` 复制输入视图范围内的字节，支持 Node 的 `Buffer` 子视图。
`EncodedValues.bytes()` 与 `ValueDecoder.bytes()` 返回独立副本。

`close()` 等待本地 binding、publication 和 resource 清理；使用过程中创建的
resource 应显式关闭。操作可以通过 `timeoutMs` 或 `AbortSignal` 取消，连接关闭等待只影响调用方的等待，不会
跳过已经开始的资源清理。

独立 RPC 连接通过调用选项 `metadata` 传递请求上下文，`onMetadata` 接收响应头和 trailers；错误状态使用
`RPCStatus.metadata` 与 `trailers`。`drain()` 等待已接纳调用和结果决策完成。
`connectRPC` 的 `observer` 和 `createRuntime` 的 `rpcObserver` 接收分阶段调用观测，耗时单位为毫秒。

类型映射、契约生成与完整调用示例见 [RPC 指南](../../RPC.md#typescript--javascript)。

## 许可证

项目使用 [MIT License](LICENSE)。分发包附带的版权声明见 [Go License](LICENSE-Go)。
