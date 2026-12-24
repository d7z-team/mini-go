# Mini-Go VS Code 扩展

在受信任的工作区打开 `.mgo` 或 `.mrpc`。默认每个工作区文件夹使用独立的语言服务。

## 安装

需要 VS Code 1.91 或更高版本。按[快速开始](../README_zh.md#快速开始)安装 `mini-go`，然后在仓库根目录执行以下命令。

```bash
make deps-vscode test-vscode
code --install-extension /tmp/mini-go.vsix
```

## 使用

- 在 `main` 上方选择运行或调试。F5 调试当前包，Ctrl+F5 直接运行。工作区外的脚本按单文件运行。需要交互输入时，用 **Mini-Go: Run Package** 在终端启动。
- 在测试资源管理器中运行工作区的测试，或在 `Test…` 上方运行单个用例。用 **Mini-Go: Check Package** 检查当前包，结果见“输出”面板的 Mini-Go 通道。
- F12 跳转到声明，在标准库和外部依赖的只读源码中也能继续跳转、悬停和查找引用。重命名会检查受影响的包，包含未打开的文件。
- 快速修复可添加缺失的导入。用 `editor.inlayHints.enabled` 控制类型和参数提示。
- [手写 VM 汇编](../USAGE.md#手写-vm-汇编)按操作数类型筛选内置指令。[库指令](../USAGE.md#依赖库指令)支持补全、悬停和跨包跳转。
- 在 `.mrpc` 中可格式化、补全导入并跳转到类型。检查和[生成绑定](../RPC.md#契约与生成)会合并同目录、同命名空间的契约。运行 **Mini-Go: Generate Mini-Go Bindings** 选择输出文件和包名。

## 工作区设置

默认按包加载。设置 `"mini-go.scriptDirectories": ["examples"]` 后，该目录及子目录中的独立脚本按当前文件编辑、检查、运行和调试。`_test.mgo` 仍按包发现和执行。

用 `"mini-go.projectDirectories": {"cases": "example"}` 将 `cases` 下的每个直接子目录作为独立项目，模块名均为 `example`。
例如 `cases/a/main.mgo` 以 `cases/a` 为项目根，`cases/local.mgo` 仍归当前项目。用 `"."` 表示工作区根目录。

默认从 `PATH` 查找 `mini-go`，也可用 `mini-go.path` 指定绝对路径。编辑、构建和调试共用以下工作区设置。`mini-go.sources` 的相对路径以工作区文件夹为基准，子项目继承同一映射。

```json
{
  "mini-go.module": "app",
  "mini-go.sources": [{ "module": "rules", "directory": "../rules" }],
  "mini-go.tags": ["dev"]
}
```

修改设置后语言服务自动重启，也可运行 **Mini-Go: Restart Language Server**。

## 调试

运行和调试前会保存入口所在项目的源码及映射的额外源码。单文件入口只保存该文件和额外源码。要固定入口，可在 `.vscode/launch.json` 的 `configurations` 中添加以下配置。

```json
{
  "type": "mini-go",
  "request": "launch",
  "name": "服务",
  "root": "./cmd/server",
  "stopOnEntry": true
}
```

`cwd` 默认为当前项目根。`root` 可以指定包或单个 `.mgo`，相对路径从 `cwd` 解析。调试配置可覆盖 `module`、`sources` 和 `tags`。在 `launch.json` 中显式填写的 `sources` 也相对 `cwd` 解析。

依赖源码与暂停帧的摘要一致时可继续导航。磁盘内容变更后，调试器仍显示编译时的源码。

监视表达式支持变量、字段和下标。条件断点可写 `items[0] == 42`，日志点可写 `value={items[0]}`。
选中 **Uncaught panic** 后可在退出前检查异常和调用栈。调试输出进入调试控制台。
