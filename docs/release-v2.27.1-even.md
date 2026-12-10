# Sub2API v2.27.1 (Even)

本版在 Even v2.27.0 基础上聚焦 OpenAI 网关高并发热路径 CPU 降耗与 PostgreSQL HOT 更新优化，并在生产环境蓝绿灰度验证通过。

- **大请求体零拷贝与热路径优化**：新增 `internal/pkg/jsonfast` 零分配 JSON 校验/扫描与 ASCII 转义识别，合并 tool schema 清理与请求视图解析，消除 `Responses()` / `Forward()` 热路径 20 余处整包 `gjson` 拷贝及 SSE 终态重复校验；延迟构建 409 readable shadow（>64 KB 数学下界早退），并克隆请求级短字符串避免长期持有大请求体内存。
- **配置与分组轻缓存**：`IsOpenAI409OmitEncryptedHistoryEnabled` 新增 15s 进程内缓存（带代际号防并发写竞争、singleflight 取消隔离与设置更新即时失效，同时有损重建等关键门控仍直读数据库）；`SchedulerSnapshotService.GetGroupByIDLite` 新增 5s 短缓存 + outbox 分组事件即时失效；移除 `loadAccountGroups` 冗余 `allowed_models` 二次查询。
- **PostgreSQL 写放大治理**：新增非事务并发迁移 `400_optimize_accounts_hot_update_indexes_notx.sql`，通过 `DROP INDEX CONCURRENTLY IF EXISTS` 删除 `idx_accounts_extra_gin` 与 `idx_accounts_last_used_at`，使 `accounts` 表 `last_used_at` / `extra` 更新走 PostgreSQL HOT 路径，不阻塞在线读写并兼容旧版回滚。
- 此版发布 sub2api 主程序与容器镜像，不附带独立自动重登运行包。
