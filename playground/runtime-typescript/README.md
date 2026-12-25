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
| `@d7z-team/mini-go/worker` | 在自定义 Worker 中装配库指令 |

各入口按 Node.js 或浏览器的 ESM 条件选择实现。`createRuntime` 默认启动包内的 Worker。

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

`execution.result` 在入口返回或失败时完成。`execution.settled` 等待该 scope 派生的任务、定时器和宿主调用结束。
`execution.cancel()` 取消整个 scope。`runtime.close()` 停止接纳新工作并等待 Worker 清理。
只有调用方无法继续等待时才使用 `runtime.terminate()`。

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
同目录的 `rpc.js`、`tools.js` 和 `worker.js` 分别提供 RPC、调试和自定义 Worker 的入口。
页面可用 import map 映射包名。自定义模块 Worker 内直接导入对应 URL。业务镜像和调试文件可独立部署。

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

初版与候选镜像均用 `-code-mode reloadable` 构建。`runtime.patch(nextImage)` 校验候选镜像并在安全点发布。
运行中的调用沿用原版本。命名结构的字段变化会返回 `type_shape_changed`，当前程序继续运行。
全局变量和闭包的复用规则见[热更新](../../USAGE.md#热更新)。

## 资源限制

`limits` 控制实例的内存、任务和步数预算。`maxSteps` 默认 1 亿，使用 `UNLIMITED_STEPS` 解除步数限制。
宿主控制调用取消和关闭期限，`stats()` 返回实例状态和累计执行统计。
加载默认接受至多 64 MiB 镜像和包体总长，以及 513 个包（含根包）。

## 扩展指令

在[自定义 Worker](tests/fixtures/package/worker.ts) 中用 `startRuntimeWorker` 注册[依赖库指令](../../USAGE.md#依赖库指令)。
将编译好的入口传给 `createRuntime(image, { workerUrl: new URL("./worker.js", import.meta.url) })`。

处理器用 `frame.input(i)` 读取值槽、`Uint8Array` 和元素布局，视图仅在同步回调中有效。
用 `frame.setBits(i, bits)` 写入 `bigint` 标量位值，或通过 `frame.result(i)` 写入完整结果槽。

`createRuntime(image, { supportedExtensions: ["vm/asm/ops#find_byte@1"] })` 将实例的可选指令限定为字节查找。
可用范围取本端绑定、`load.supportedExtensions` 和 `supportedExtensions` 的交集。省略某级策略时该级不设限，空数组禁用全部可选指令。热更新保留实例策略。

## 调试预编译程序

将[同一次构建的三个文件](../../USAGE.md#导出执行镜像)放在静态站点根目录。下例在内联函数 [`twice` 的返回语句](../../testdata/debug/source/lib/filter.mgo)处暂停。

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
    source: { path: "mini-go://sample/lib/lib/filter.mgo" },
    breakpoints: [{ line: 8 }],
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
借用已有实例，调用方负责最终关闭 runtime。源码路径取自映射的键。

## 实例时钟

`createRuntime` 默认从 Unix 纪元起按实例经过时间计时。用 `clock: "system"` 选择 Worker 的系统时间，或用
`clock: { seconds: 123n, nanoseconds: 0 }` 指定起点。两者都优先于远端授时。

远端授时需从 `@d7z-team/mini-go/rpc` 导入 `ClockContract`，并传入 `{ rpcUrl, fallbackContracts: [ClockContract] }`。
初始镜像含取时指令时，Worker 在模块初始化前采样一次，后续使用 `performance.now()` 推进。
热更新、服务缺失和失败处理见[实例时钟](../../USAGE.md#实例时钟)。

## MRPC

`createRuntime` 的 `rpcUrl` 在 VM Worker 内建立 MRPC 会话。指定 `fallbackContracts` 后，仅列出的方法可绑定，业务契约也需同时列出。
空列表禁用所有回退绑定。若远端开放[进程服务](../../USAGE.md#外部命令)，`os/exec` 发起的命令在服务端运行。

`maxFfiBytes` 同时约束在途路由、请求和回复，默认 8 MiB。`maxFfiResultBytes` 另外限制单次回复。
`rpcObserver` 接收分阶段的调用事件，耗时单位为毫秒。用 `sessionId` 与 `callId` 关联调用和结果决定。

独立连接、绑定生成与调用示例见 [RPC 指南](../../RPC.md#typescript--javascript)。

## 许可证

项目使用 [MIT License](LICENSE)。分发包附带的版权声明见 [Go License](LICENSE-Go)。
