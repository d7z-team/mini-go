# Mini-Go

适用于全仓。修改前检查 `git status --short` 和目标路径上更近的 `AGENTS.md`，保留已有工作。
按任务查阅[架构](ARCHITECTURE.md)、[开发指南](DEVELOPMENT.md)和[仓库技能](.agents/skills/)。
区分审阅与实施。计划、实验和原始日志放在 `/tmp`，大型实施计划用 `/tmp/todo-mi.md`。
手工编辑用 `apply_patch`，格式化和生成用仓库命令。仅在明确要求时提交或推送。

## 变更边界

- 先读所属实现和测试，行为修复先复现。公开 API 的消费者包括仓库外用户。
- 根包负责 Go 嵌入入口，命令集中在 `cmd/`。compiler 负责源码语义，runtime 消费字节码，宿主调用经 `ffi.Bridge`。
- 按稳定职责组织包，遵循[依赖边界](scripts/check-boundaries.sh)，沿用现有库包布局，不新增 `internal/` 层级。
- 源码用 `.mgo`，测试用 `_test.mgo`，`.mrpc` 独立生成绑定。类型语义用 `compiler/types`。
- 标准库源码和声明归 `stdlib`，provider 归 `stdlib/host`。保留上游版权和许可证。
- 状态与资源有明确所有者。核对失败与取消时的释放，区分入口完成、scope 结束与实例关闭。
- 异步回调通过所属实例的事件交付，避免同步重入。转交或复用缓冲区前明确存储所有权。
- 从源模型和生成器修改派生物。生成入口见 [generate.go](generate.go)，标准库参考由 `make doc` 单独生成。
- 修改格式或契约时核对版本域、缓存身份、独立调试符号和各端加载行为。

## 验证与交付

- 在所属包验证可观察行为、诊断和资源终态。跨组件用 [integrations](integrations/)，共享多端输入用 [testdata](testdata/README.md)。
- 先跑目标测试，再完成[验证矩阵](DEVELOPMENT.md#日常工作流)中对应范围的检查。生成完成后再跑消费端。
- 日常复用缓存，冷启动和故障注入用隔离缓存。保留失败证据与原有断言、预算和期限。
- 用户可见变化同步对应使用指南。根 README 英中一致，其余手写说明用中文，仓库引用用相对路径。
- 交付前检查 `git diff --check`，报告实际修改、验证结果和未完成项。
