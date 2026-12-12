Sub2API 2.27.6

新增 GPT-6.3 Astra 与 Persistent 持续推理支持，保留 [v2.27.5-r1](https://github.com/Even1997/sub2api/releases/tag/v2.27.5-r1) 的 Go 1.27.5 和 x/net v0.64.0 安全修复。

- 账号白名单、Codex 模型目录和 OpenCode 配置新增 `gpt-6.3-astra`，支持独立定价、长上下文及 Fast 计费。
- Responses 支持原生持续推理参数和 `reasoning.effort: "persistent"` 简写。网关会补齐缺少的 `clock` 工具，并按分组策略放行、降档或拒绝。
- 需要支持该模型的原生 Responses 上游。24 小时是任务期限，不保证连接持续时间。详见[启用说明](https://github.com/Even1997/sub2api/blob/v2.27.6/docs/openai-persistent-reasoning.md)。

本次升级无需新增数据库迁移。提供网关程序与容器镜像，不附带独立自动重登运行包。
