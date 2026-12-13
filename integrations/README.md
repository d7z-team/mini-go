# 集成测试

这里验证编译、加载、执行、宿主接入和跨进程通信等跨组件行为。
本目录专用的源码放在 [testdata](testdata/)，共享构造器放在 [test_helpers_test.go](test_helpers_test.go)。
多端共用的输入和预期由根 [testdata](../testdata/README.md#目录分工) 维护。
与官方 Go 对照的跨包测试直接读取[语言差分项目](../testdata/syntax/oracle/projects/)。

## 运行

```bash
make test TEST_PACKAGES='./integrations'
```

涉及 Rust peer 或 Go provider 的跨进程测试使用 `make test-interop`。
生成入口与验证范围见[开发指南](../DEVELOPMENT.md#日常工作流)。
