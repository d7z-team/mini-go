# Mini-Go

先区分审阅与实施。修改前检查 `git status --short` 和目标路径上更近的 `AGENTS.md`，保留已有工作。仅在明确要求时提交或推送。
计划、实验和原始日志放在 `/tmp`，大型实施计划用 `/tmp/todo-mi.md`。手工编辑用 `apply_patch`，格式化和生成用仓库命令。

## 修改

- 先读所属实现、测试和相关[技能](.agents/skills/)，行为修复先复现。公开 API 要考虑仓库外用户。
- 遵循[架构分工](ARCHITECTURE.md)和[依赖边界](scripts/check-boundaries.sh)，沿用现有库包布局，不新增 `internal/` 层级。
- 源码用 `.mgo`，测试用 `_test.mgo`，`.mrpc` 独立生成绑定。保留上游版权和许可证。
- 明确状态、缓冲区和资源的所有者，核对失败与取消时的释放。异步回调通过所属实例的事件交付，避免同步重入。
- 从源模型和生成器修改[派生物](DEVELOPMENT.md#生成与派生物)。格式或契约变更需核对版本域、缓存身份、独立调试符号和各端加载行为。

## 交付

- 在所属包验证行为、诊断和资源终态。跨组件用 [integrations](integrations/)，多端共享输入用 [testdata](testdata/README.md)。
- 先跑目标测试，再按[验证矩阵](DEVELOPMENT.md#日常工作流)检查。保留失败证据与原有断言、预算和期限。
- 用户可见变化同步使用指南。根 README 英中一致，其余手写说明用中文，仓库引用用相对路径。
- 检查 `git diff --check`，报告实际修改、验证结果和未完成项。
