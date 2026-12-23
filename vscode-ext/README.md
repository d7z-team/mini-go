# Mini-Go VS Code 扩展

在受信任的工作区打开 `.mgo` 或 `.mrpc`。每个工作区文件夹使用独立的语言服务。

## 安装

需要 VS Code 1.91 或更高版本。按[快速开始](../README_zh.md#快速开始)安装 `mini-go`，然后在仓库根目录执行以下命令。

```bash
make deps-vscode test-vscode
code --install-extension /tmp/mini-go.vsix
```

## 使用

- 在 `main` 上方选择运行或调试。F5 调试当前包，Ctrl+F5 直接运行。工作区外的脚本按单文件运行。需要交互输入时，用 **Mini-Go: Run Package** 在终端启动。
- 在测试资源管理器中运行工作区的测试，或在 `Test…` 上方运行单个用例。用 **Mini-Go: Check Package** 检查当前包，结果见“输出”面板的 Mini-Go 通道。
- F12 跳转到声明，包括只读标准库源码。快速修复可添加缺失的导入。用 `editor.inlayHints.enabled` 控制类型和参数提示。[手写 VM 汇编](../USAGE.md#手写-vm-汇编)支持按操作数类型补全。
- 在 `.mrpc` 中可格式化、补全导入并跳转到类型。检查和[生成绑定](../RPC.md#契约与生成)会合并同目录、同命名空间的契约。运行 **Mini-Go: Generate Mini-Go Bindings** 选择输出文件和包名。

## 工作区设置

默认从 `PATH` 查找 `mini-go`，也可用 `mini-go.path` 指定绝对路径。编辑、构建和调试共用项目配置。例如在 `.vscode/settings.json` 中添加额外源码和构建标签。

```json
{
  "mini-go.module": "app",
  "mini-go.sources": [{ "module": "rules", "directory": "../rules" }],
  "mini-go.tags": ["dev"]
}
```

修改设置后语言服务自动重启，也可运行 **Mini-Go: Restart Language Server**。

## 调试

运行和调试前会保存项目源码及配置的额外源码。单文件入口只保存该文件和额外源码。要固定入口，可在 `.vscode/launch.json` 的 `configurations` 中添加以下配置。

```json
{
  "type": "mini-go",
  "request": "launch",
  "name": "服务",
  "root": "./cmd/server",
  "stopOnEntry": true
}
```

`cwd` 默认为项目根，`root` 可填相对包路径或单个 `.mgo`。调试配置可覆盖 `module`、`sources`、`tags`。单文件使用独立包身份。

监视表达式支持变量、字段和下标。条件断点可写 `items[0] == 42`，日志点可写 `value={items[0]}`。
选中 **Uncaught panic** 后可在退出前检查异常和调用栈。调试输出进入调试控制台。
