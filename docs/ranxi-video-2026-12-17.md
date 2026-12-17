# Even 视频任务与网关更新（2026-12-17）

基线 `main` 的 `65c1f96cf1`。上次选择性审查到 Ranxi `v2.28.4`，本次对照至 [v2.29.6](https://github.com/ranxi2001/sub2api/releases/tag/v2.29.6)（`bad1edee86`）。没有将上游发布标签设为已合并祖先，没有修改 Even 的发布号或更新源。

## 视频接入

- OpenAI 分组使用有 `videos` 能力的 API Key 账号。`POST /v1/videos`、`POST /v1/videos/generations` 和两者去掉 `/v1` 的写法都可用。账号的 `credentials.openai_video_create_path` 决定实际创建地址；缺省为 `/v1/videos`，也可设为 `/v1/videos/generations`。填完整 URL 或其他路径会在发往供应商前失败。更新账号时应保留已有模型映射及能力配置。原生 Grok、Qwen、MiniMax、火山方舟仍走原协议。
- 请求示例：`{"model":"seedance-2","prompt":"海浪拍打沙滩","size":"1280x720","seconds":6}`。为每次新任务生成独立的 `Idempotency-Key`，同一次提交重试必须复用它；没有该头时使用 `X-Client-Request-ID`。不要在超时后换 Key 或换上游再次提交。用原 Key 查询 `GET /v1/videos/operations/{原幂等键}`，未确认时保持待核对。没有稳定幂等键时，无法识别两个独立 POST 是否是同一次提交。
- 沿用 Even 的任务号和持久化回执。`GET /v1/videos/{任务号}` 查询；`GET /v1/videos/{任务号}/content` 获取视频。明确冲突的 `id` / `task_id` 不返回内容，也不触发计费。独立的 `request_id` 可作为追踪号。上游创建路径的变化不影响查询路径。
- OpenAI 兼容 Seedance 未显式指定分辨率时使用模型名档位，否则默认 720p。`resolution`、`resolution_name`、`size` 需一致。4K 需要明确的 1–15 秒时长和正值 `4k` 档价，按次收一份或按视频秒数计算。创建时记录基础费用，沿用当前视频倍率和完成时结算，不回落到 480p。原生 xAI 价卡不增加 4K 档。

## 用户视频任务页

新迁移 `413_video_task_history.sql`、`414_video_task_observations.sql` 新增独立的历史和观察记录；旧 `239_video_task_records.sql` 继续负责幂等和回执。部署时应先让支持这两条迁移的版本完成迁移。不回填历史账单，不把原始媒体、签名 URL 或完整生成请求写入历史表。任务页写入失败不应导致再次生成。

用户端 `/video-tasks` 支持筛选、分页、刷新、逐输出预览与下载，单个媒体最大 64 MiB。页面显示的是关联用量记录费用，不能据此判断钱包是否退款。可见页面每 10 秒刷新未完成任务，每批最多 4 个，自动刷新约 10 分钟后暂停。面板使用内部 GET 重查原用户、Key、分组、任务与账号绑定；读取到完成结果时可能触发原有的去重结算。生成耗时未知时不拿轮询间隔代替。

## 取舍与验证

- 视频来源：[创建别名 #1275](https://github.com/ranxi2001/sub2api/pull/1275)、[任务历史 #1286](https://github.com/ranxi2001/sub2api/pull/1286)、[任务号 #1320](https://github.com/ranxi2001/sub2api/pull/1320) 的身份检查思路、[分辨率 #1249](https://github.com/ranxi2001/sub2api/pull/1249) 和 [4K 价卡 #1254](https://github.com/ranxi2001/sub2api/pull/1254)。没有将上游代理任务号替换进旧的任务系统。
- [预扣 #1344](https://github.com/ranxi2001/sub2api/pull/1344) 的团队钱包、订阅窗口和待扣账务与 Even 不同。此分支没有新增资金冻结、自动退款或后台轮询。无客户端或面板查询时，不能假定已自动结算。后续应在独立账本中验证余额、套餐、退款、失联、重放和多进程竞争，再迁移资金路径。
- Responses 音视频（#1336、#1347）：支持 Chat 内联 WAV/MP3、WebSocket 音频缓冲、原生视频工具回执与重放顺序。明确的能力拒绝按账号、授权连接、出站模型和媒体类型短期避让，不影响文本账号健康；有文件 ID、会话续接、密文、工具结果或已产生输出/用量时不授权跨账号重放。后续增补 #1362 已接入原生 Files 归属、OAuth 暂存视频及可选原声，详见[使用说明](codex-video-read.md)。详见[本轮完整清单](ranxi-integration-2026-12-17.md)。
- 其他来源：#1280 状态页可用率排序、#1292 New API 同站授权复用；#1283/#1290 HTTP/2 失联和读体反馈、#1294 重试响应头去重并保留网关 Vary、#1301 独立搜索错误隔离。
- 验证：后端定向 `unit`、一次性 PostgreSQL 18 的 `video_contract`（并发抢占、回执恢复、授权隔离、终态保护）、前端 Vitest、类型检查、Vite 生产构建与 `go build -tags embed`。Windows 的 esbuild 大文件临时文件被占用，构建进程使用 esbuild 自带的管道回退。两种视口用真实构建产物和模拟接口、合成视频检查页面。没有调用付费上游、改动生产数据库或部署。
