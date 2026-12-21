# Mini-Go VS Code 扩展

扩展为 Mini-Go 源码提供文件识别、语法高亮和语言服务器连接。打开 `.mgo` 文件后，它会启动
`mini-go lsp`，提供诊断、补全、跳转、重命名和格式化。工作区中的 `.mgo` 与 `.mrpc` 文件变化会同步给语言
服务器。编写汇编内核时，补全列表按操作数类型筛选指令，悬浮提示显示指令签名和输入约束，示例见[手写 VM 汇编](../USAGE.md#手写-vm-汇编)。

## 安装

扩展要求 VS Code 1.91 或更高版本。先按[快速开始](../README_zh.md#快速开始)安装 `mini-go`，
然后在仓库根目录构建并安装扩展。

```bash
make deps-vscode test-vscode
code --install-extension /tmp/mini-go.vsix
```

## 工作区设置

在 VS Code 设置中搜索 `@ext:go-mini.mini-go`。语言服务器使用工作区根目录作为项目根。

| 设置 | 默认值 | 说明 |
| --- | --- | --- |
| `mini-go.module` | `"app"` | 工作区源码的逻辑导入前缀 |
| `mini-go.sources` | `[]` | 额外源码的导入前缀和相对于工作区根目录的路径 |
| `mini-go.lsp.path` | `""` | `mini-go` 可执行文件的绝对路径，留空时从 `PATH` 查找 |

例如，下面的 `settings.json` 让当前项目通过 `rules` 导入相邻目录中的源码。

```json
{
  "mini-go.module": "example/app",
  "mini-go.sources": [
    { "module": "rules", "directory": "../rules" }
  ],
  "mini-go.lsp.path": "/path/to/mini-go"
}
```

修改这些设置会重启语言服务器。也可以执行命令面板中的 `Mini-Go: Restart Language Server` 手动重启。
扩展会在启动失败时显示错误，修正可执行文件路径后重新启动即可。

扩展负责语言服务器客户端和语法高亮。DAP 调试使用 `mini-go dap` 的 stdio 接口，接入方式见
[使用指南](../USAGE.md#编辑器与调试)。

更多构建和验证流程见[开发指南](../DEVELOPMENT.md#日常工作流)。
