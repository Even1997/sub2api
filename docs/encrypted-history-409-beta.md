# 409 省略加密内容（Beta）

入口：系统设置 → 网关设置 → 网关转发行为 → **409 省略加密内容（Beta）**。
默认关闭。管理员保存后，对后续触发条件匹配的请求生效，无需重启。

本分支默认允许完整加密历史在合格账号之间原样续接，优先已知生产账号；不因它不可用就删除密文。只有 HTTP `/v1/responses` 在初次选号、尚未发送上游时仍因历史归属或路线校验返回兼容性 409，开启本功能才允许尝试省略旧密文、再按正常账号池规则选号一次。支持 JSON 和 SSE 响应。该开关不会改变完整历史的默认可移植策略。
HTTP `/v1/responses` 支持 JSON/SSE 有损续接。WebSocket 的 `http_bridge`、`ctx_pool`、`shared`、`dedicated`、`passthrough` 路径可在确认当前轮尚未发送、原账号失去资格时，保持原客户端连接和 session 标识，按正常准入重新选择合格账号。重选受现有账号切换预算限制，无需点击确认、重开会话或重新输入。

这是有损恢复。只要现存最新用户请求、原始指令或可信同任务摘要足够，网关就可以省略不可读的旧 agent 历史。重建会保留可读消息、已完成工具的调用参数、结果、ID 和顺序，同时解除 `previous_response_id`、`conversation` 及旧账号会话绑定。新上游会话可能缺少部分背景，供应商也可能拒绝续接。

客户端每轮带回同一段缺少归属记录的加密代理历史时，即使上游账号没变，网关也可能在选号前再次重建。历史推理只保留可读摘要和正文，用 `phase: commentary` 标明这是助手的进度消息。只有密文的推理项直接省略。排查时查找 `openai.encrypted_history_409_omitted` 事件。该事件表示网关已重建请求，不能当作客户端收到的 HTTP 409 来计数。已经写入客户端的旧消息不会被改动。

HTTP 当前轮尚未发送时，原账号的本地 `owner_rate_limited`（429）和 `owner_overloaded`（503）也进入上述续接流程。重新选择的账号仍须通过正常准入。原账号的限流和过载截止时间保持不变。开关关闭时仍返回原错误及 `Retry-After`。实际发到上游后收到的 429/503 不属于这个恢复入口。

从 2.28.5 起，受保护的子任务和已通过回执检查的工具续接也可以在 HTTP 选号或 WebSocket 首帧选号时换号。每次切换占用一次账号切换预算，仍按原组、模型和权限选取可用账号。

- 启用 `GATEWAY_OPENAI_AGENT_DISPATCH_MODE=enforce` 时，当前加密派发须有已交付的归属记录和明确的可读任务。网关保留原生 `agent_message` 的发送方、接收方和可读文本，将账号专属密文替换为省略提示。只有密文、无法验证的派发或不完整的工具记录不能用旧任务代替。
- 已恢复的工具结果继续使用原账号的回执和原子提交检查。新账号不会收到原来的 `previous_response_id`。没有可用备用账号时保留原限流或过载提示，客户端可按 `Retry-After` 继续原任务。

从 2.28.6 起，网关还会区分发送前的本地拒绝与上游明确的额度拒绝。原生 HTTP 的受保护子任务和 WebSocket 首帧或后续轮次，在上游明确表示额度耗尽且本轮尚未输出时，可按各自的恢复条件尝试换号。普通 429、503、网络中断或结果不明，均不足以证明本轮可重试。

- HTTP 发现旧工具历史与交付记录冲突时，仅在当前归属、完整有序的调用与结果、后续已确认交付的历史前缀及摘要都匹配时才可继续。发送前会再次核验。此规则不放宽 WebSocket 的交付校验。
- 恢复时会区分当前批次和已完成的历史。当前批次中的并行工具结果不会因混有搜索记录而被当作旧日志裁剪。体积过大的历史参数和输出会分别截取，已在旧记录中丢失的正文无法补回。

以下条件继续返回原错误：

- 最新请求完全不透明且无可读任务线索，也无匹配的未来 shadow 记录。
- 只有服务端指针而没有可读当前意图，或当前轮工具调用与结果无法通过可信回执配对、交付状态未确认。
- 交付未确认、owner 冲突、共享存储错误。
- 压缩端点、发送结果不明，或已发送且不符合上述额度拒绝恢复条件。已经输出的生成和已完成工具不自动重放。前一轮成功完成不阻止新的未发送轮次恢复。

本功能不针对任意供应商 409 进行删改重试。省略后的实际发送仍检查用户、Key、分组、模型、余额、额度、账号状态和并发；没有可用账号仍会失败。除上述明确额度拒绝外，网关不会因上游拒绝自动重发。交付状态不确定时不自动重发。既有 owner 缓存不清空、不改归属；新输出仍通过现有交付屏障登记。

管理 API 字段：`openai_409_omit_encrypted_history_enabled`，沿用管理员系统设置 GET/PUT。旧客户端不发送该字段时保留已保存值。普通用户不能逐请求启用。读取失败按关闭处理；日志仅记录省略与上下文损失，不记录密文、正文或摘要。

启用后可为未来请求保存已成功交付、工具关系完整的可读上下文。共享 shadow 按用户/API Key、分组、模型、客户端会话及精确 opaque 任务标识隔离，最长 30 分钟，每个用户/API Key 最多八条、合计 512 KiB。当前首个恢复形态是一个精确 opaque agent 项且没有新意图或未配对工具；已有可读意图优先。原始 owner 不改归属，独立 epoch/CAS 和最终发送前的记录复读防止复用、延迟发布及失效关联。恢复文本仍接受审核，带不保留正文的来源标记。不存在的历史不能回填成 shadow。

关闭后，后续请求禁用有损省略，完整历史仍按本分支默认规则续接。无需数据库迁移或清 Redis；回退旧二进制会忽略此设置。切换不会取消在途请求，已省略的信息无法由关闭开关恢复。

回归用虚构历史、隔离 Redis 和 localhost 上游验证，不代表真实供应商兼容或生产验收。参考 #812 中的 BPS 历史省略机制，本功能在项目自己的原生 Responses 路径实现，没有加载第三方插件或复制未知二进制代码。

### WebSocket 重连后补齐工具调用

当 Codex 客户端已收到工具调用、重连后首帧只带执行结果时，网关可用同一会话中已确认交付的原始调用补齐记录。新请求须提供可读的当前任务，可放在用户消息或明确的 `instructions` 中。仅有“继续”或通用身份提示时，网关不会猜测任务。

服务端需开启 `gateway.openai_ws.client_history_recovery_enabled`，后台需开启 409 省略和 `openai_ws_continuity` 中的 `turn_recovery`、`history_recovery`。沿用原有 WebSocket 恢复范围，要求可调度账号池全部兼容原生 OAuth `ctx_pool`、明确的会话标识和 `store: false`。混合路由、SIWC 和受保护的子代理派发不使用此机制。

- 网关只为符合条件、完成交付的 `function_call` 和 `custom_tool_call` 在 Redis 原有回执中附加一份加密副本，含调用参数、响应 ID 和路由指纹。副本不含用户提示、工具结果或上游登录凭据。调用参数可能包含敏感信息，请限制 Redis 和应用密钥的访问权限。
- 每批最多 64 个调用，含密文的单条回执上限 32 KiB，最长保留 30 分钟。超过大小限制时仍保留原有指纹校验。网关从现有 JWT 服务端密钥（至少 32 字节）经 HKDF-SHA256 单独派生 AES-256-GCM 缓存密钥。多节点须共享同一服务端密钥和 Redis。轮换密钥后旧回执无法恢复。
- 网关逐项核对用户、API Key、分组、会话、模型、响应归属和原账号路由。完整批次允许乱序返回。缺失、重复、类型不符或已失效的记录不能授权补齐。恢复记录会再次经过内容审核、权限和计费校验。
- 上游只接收已完成的调用和结果作为历史数据。网关在发送前通过 Redis 原子校验并占用整批回执，重复或并发提交最多有一次获得发送许可。发送后失联时按结果未知处理，不自动重放。可在 `openai.ws_continuity` 日志中按 `repair_kind=reconnect` 查找获准的恢复。

此功能不能补建上线前缺失的原始调用，也不提供上游密文解密或跨账号迁移能力。

## 省略后发送校验与回放元数据（#823）

省略后的完整 `input` 仍受到发送前摘要保护。网关在固定摘要前清理不合规的条目 ID 和非配对 call_id。转换为可读历史的推理项会去掉旧供应商的 ID、status 和密文，无论 `store` 是否开启。

这一步只在 Beta 确实省略旧历史时执行。后续请求仍须与固定快照一致；不会在发送前重新计算并覆盖可信快照。工具参数/结果、调用关联、数组顺序、数字精度和可读 reasoning 内容的改写仍拒绝；普通请求、Beta 默认值和 owner/交付保护不变。

如果后续一般兼容逻辑会删除整个 reasoning 或可读 reasoning.content，仍会拒绝该输入，而不是静默丢弃。此时服务器记录 `openai.encrypted_history_409_refused`、`stage=input_integrity`，不含正文、凭据或密文摘要，客户端错误码保持 `encrypted_agent_recovery_wire_changed`。并非所有历史形态都保证可恢复，未知供应商接受度需另行验证。

回归使用真实 handler、隔离 Redis 和 localhost HTTP 假上游，验证完整历史与回放元数据原样续接、精确一次发送、真实上游拒绝透传及完整性负例。Beta 实际发生省略时，另有服务层测试验证受限规范化和摘要保护。已删除依赖上游严格默认策略的历史 RED 对照步骤；这些证据不等于真实供应商兼容或生产验收。
CI 使用真实 handler、隔离 Redis 和 localhost HTTP/WebSocket 假上游。五适配器回归保留同一客户端，执行 A 工具请求、管理员停用 A、B 复用已完成结果、后续工具验证和正常 terminal；另有关闭开关、无意图、B 不可用、交付未确认及 B 发送后断线的边界。远程 RED/GREEN 必须逐叶核验且不能含编译、panic、race、skip 污染；当前源码本身不代表这些检查已通过。真实供应商验收需要另行授权的隔离环境、两个受控账号和预算，不能用合成 CI 冒充。

## 重建后的发送表示

HTTP 重建请求会在原始可读快照验证通过后，按目标账号执行有限的 namespace、工具 schema、Lite 和手动时区转换，并在独立请求上下文中固定结果。OAuth 输出专用消息元数据在 OAuth 快照生成前移除；后续兼容处理不得再改变冻结的任务、工具参数或结果。完整性检查失败时，日志记录固定的 `http_projection_source`、`apikey_projection_source`、`oauth_projection_source`、`input_integrity` 或 `controls_integrity` 阶段，不记录内容或摘要。

API Key 账号开启普通透传时，重建请求使用原生 Responses 构造与交付流程；普通请求仍使用透传。其他尚不支持重建的账号路线在选号时排除，避免先选中再本地拒绝。WS 新连接首帧没有会话指针、但已有可读任务和原 owner 时，初次选号发现 owner 不可用也会进入一次有界重建。

HTTP 投影也在冻结前执行目标 OAuth 的搜索字段清理，以及当前权限和账号策略允许的生图工具参数规范化、桥接或剥离。后续原生构造重复执行这些转换时应保持幂等；可读任务、工具参数与已完成结果仍受保护。源快照不匹配时，拒绝日志增加 `input_changed` / `controls_changed` 布尔值，以区分内容和工具控制字段，不记录内容或摘要。该修复不会自动放开 owner 冲突或不确定交付。

重建或显式完整历史保护请求的正文在物理发送前不再按自动出口时区改写，以免验证后更改用户任务；HTTP 时区请求头仍可按出口更新，普通请求的自动时区行为不变。手动时区在 HTTP 重建投影中处理。缺少可读任务、未完成工具或交付不确定时继续停止，不以重新计算最终摘要掩盖变化。


### Issue854 integrated continuation checks

PR855 incorporates the fixed PR860 source (`591bb9b9b917c0df2ae8c59abed672c0cddf5c1c`) by an ordinary source merge. This does not imply a GitHub PR merge or a deployment. It retains the typed WS initial-owner availability check, fresh permission/billing/prompt checks, and terminal error persistence from PR855.

Native HTTP projection also applies the existing empty-base64-image sanitizer before freezing the projected representation. Readable text, tool declarations, completed results, their order, and exact JSON numbers remain protected. Final dispatch does not overwrite the source snapshot or waive integrity checks.

The synthetic acceptance matrix distinguishes configured manual timezone projection, automatic normalization on ordinary requests, and automatic egress headers with unchanged protected recovery bodies. API Key passthrough is a supported native recovery route; genuinely unsupported adapters are checked separately for refusal or selection of an eligible native account. The pre-coordination oracle and raw results are retained as historical evidence; they are not silently relabeled as current acceptance.
