# Go 语言差分语料

在仓库根执行 `make test-language-oracle`。用 `ORACLE=valid/generic_names.mgo` 等参数按相对路径前缀或用例名片段筛选。
[对照脚本](../../../scripts/language-oracle.sh)让 Mini-Go 直接读取 `.mgo`，脚本选定的 Go 工具链读取仅更改后缀的 `.go` 副本。
可运行用例需有确定的输出，分别对照 O0、O1、O2 的结果。增加语料目录时，按单文件或独立项目同步[编辑器设置](../../../.vscode/settings.json)。

| 目录 | 新增用例 |
| --- | --- |
| [valid](valid/) | 单文件 `package main` 程序 |
| [invalid](invalid/) | 单个错误，在报错行末标注 `// ERROR 错误码`。[编译器测试](../../../compiler/syntax_oracle_test.go)核对行号和错误码 |
| [projects](projects/) | 每个子目录是模块 `example`，用于跨文件、跨包测试 |
| [vm](vm/) | 每个子目录是模块 `runtime/oracle`。差分执行 `main`，三端镜像调用 `Main`。同步更新[执行预期](../../runtime/execution_expected.json)和[镜像](../../../DEVELOPMENT.md#生成与派生物) |

## Go 发行版语料

上游用例按目录名选择工具链，保留原版权声明与发行版许可证。文件名沿用上游，仅将后缀改为 `.mgo`。

- [Go 1.26.6](upstream-go1.26.6/) 来自 [test/](https://github.com/golang/go/tree/go1.26.6/test)，随附 [LICENSE](upstream-go1.26.6/LICENSE)。
- [Go 1.27.5](upstream-go1.27.5/) 来自 [test/](https://github.com/golang/go/tree/go1.27.5/test)。其中 `dictionaryCapture`、`eface`、`settable`、`slices`、`typeswitch*` 来自 `test/typeparam/`，`issue*` 来自 `test/fixedbugs/`。随附 [LICENSE](upstream-go1.27.5/LICENSE)。
