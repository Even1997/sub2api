# Sub2API v2.27.2 (Even)

本版在 Even v2.27.1 基础上继续深度优化高并发 CPU、Redis 带宽、PostgreSQL 查询与写放大，并修复内容审核全部 API Key 暂停后仍持续报错的问题，已在生产环境双站蓝绿灰度验证通过。

- **OpenAI 热路径、批处理计费与监控聚合优化**：扩展 `internal/pkg/jsonfast` 零分配解析覆盖范围（`Responses` 顶层字段、工具参数、会话与路由元信息），进一步压降高并发 JSON 解析与内存分配；改进 `usage_billing_events` 分阶段批处理提交与重试链路，消除账单积压与余额缓存失效风暴；修正 `channel_monitor_v2` 聚合查询条件，彻底消除四张 rollup 表的全表顺序扫描（`seq_scan` 归零）。
- **修复内容审核全部 Key 暂停仍持续报错**：`ContentModerationService` 新增 `hasUnpausedAPIKey()` 判定，当当前审核引擎（如 `typesafe`）所有 API Key 均已写入 `paused_key_hashes` 暂停时，保留本地 `blocked_keywords` 与 `pre_hash_check` 拦截生效，优雅跳过远程审核调用，不再刷出 `no moderation api key available` / `content_moderation.audit_api_failed` 告警。
- **Redis `sched:acc:<id>` 缓存瘦身**：序列化账号缓存内嵌的 `AccountGroups[].Group` 与 `Groups[]` 时仅保留调度与运维必需的 7 个核心字段，替代原先每条账号重复序列化 2 次的 82 字段完整分组对象，单条分组字段体积下降约 88%，显著降低 Redis 入站带宽与内存占用。
- **OpenAI 账号汇总查询缓存与 `usage_logs` 索引治理**：`AccountUsageService.GetOpenAIQuotaCostSummary` 按 `(accountID, StartAt, SampledAt, RateMultiplier)` 缓存定格配额窗口统计，`AccountHandler.GetOpenAIAccountSummary` 增加 10s TTL + `singleflight` 合并请求，大幅降低后台轮询耗时与 `usage_logs` 扫描行次；新增非事务并发迁移 `401_drop_redundant_usage_logs_indexes_notx.sql`，通过 `DROP INDEX CONCURRENTLY IF EXISTS` 在线移除 5 个已被现有复合索引严格左前缀覆盖的单列冗余索引，降低写入放大并兼容旧版回滚。
- 此版发布 sub2api 主程序与容器镜像，不附带独立自动重登运行包。
