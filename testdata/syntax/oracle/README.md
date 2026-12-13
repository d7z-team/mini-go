# Go 语言差分语料

在仓库根执行全量或筛选单项。

```bash
make test-language-oracle
make test-language-oracle ORACLE=valid/generic_names.mgo
make test-language-oracle ORACLE=invalid/
make test-language-oracle ORACLE=projects/generic_assignments
make test-language-oracle ORACLE=upstream-go1.27.5/issue
```

[对照脚本](../../../scripts/language-oracle.sh)按相对路径前缀或用例名片段筛选。Mini-Go 直接读取
`.mgo`，官方 Go 读取临时目录中仅改为 `.go` 后缀的副本。多文件项目保留目录结构，脚本按表中的
模块路径写入临时 `go.mod`。本地用例使用 Go 1.27.5，上游语料使用目录名指定的工具链。
脚本先用 `go build` 编译对照程序，再运行它。比较时合并程序的标准输出和标准错误，工具链下载和构建日志单独显示。
若本机设置了 `GOSUMDB=off` 且需由 Go 下载工具链，可用 `GOSUMDB=sum.golang.org make test-language-oracle` 临时启用校验。

| 目录 | 输入与验证 |
| --- | --- |
| [valid](valid/) | 每个文件是独立的 `package main` 程序。Mini-Go 先执行 `check`，再逐一比较 O0、O1、O2 与官方 Go 的输出。 |
| [invalid](invalid/) | 每个文件聚焦一个错误。官方 Go 编译、Mini-Go `check` 及三档 `build` 均须报告带文件名、行和列的诊断。 |
| [projects](projects/) | 每个子目录是模块 `example`，用于跨文件、跨包和泛型实例化的运行对照。 |
| [vm](vm/) | 每个子目录是模块 `runtime/oracle`。差分测试执行 `main`，三种 VM 的执行镜像调用同一程序的 `Main`。 |

新增用例直接保存源码。运行程序应输出确定的结果，或在结果错误时触发 panic。
诊断用例在 Mini-Go 报错行的行尾写 `// ERROR 错误码`，例如[重复短声明](invalid/short_duplicate.mgo)。
[编译器测试](../../../compiler/syntax_oracle_test.go)自动发现文件并核对每处标记的错误码和行号。
修改 `vm/` 时同步核对[执行预期](../../runtime/execution_expected.json)，按[开发指南](../../../DEVELOPMENT.md#生成与派生物)生成镜像。

## Go 发行版语料

`upstream-go1.26.6/` 原样保存 Go 源码发行版的
[`test/for.go`](https://github.com/golang/go/blob/go1.26.6/test/for.go)、
[`test/append.go`](https://github.com/golang/go/blob/go1.26.6/test/append.go) 和
[`test/newexpr.go`](https://github.com/golang/go/blob/go1.26.6/test/newexpr.go)。
保留原版权声明与发行版的 [LICENSE](upstream-go1.26.6/LICENSE)。

[`upstream-go1.27.5/`](upstream-go1.27.5/) 保存发行版的 `test/{const,ddd,defer,method}.go` 和
`test/typeparam/{dictionaryCapture,eface,settable,slices,typeswitch3,typeswitch4,typeswitch7}.go`。
覆盖常量、变参、defer、提升方法、递归泛型调用、部分指针实参推断和泛型接口。
另收录 `test/fixedbugs/` 中的[结构体可比性](upstream-go1.27.5/issue81990.mgo)、
[移位与位宽比较](upstream-go1.27.5/issue82825.mgo)和[循环布尔值传递](upstream-go1.27.5/issue83036.mgo)回归用例。
随附发行版的 [LICENSE](upstream-go1.27.5/LICENSE)。
