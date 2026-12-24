# 使用 Codex OAuth 读取 MP4

适用于只会发送 Files 上传和 Responses 服务端视频引用的客户端。默认关闭。先在只有一个合格账号的试点分组验证模型权限、画面和原声。

## 选择通道

| 请求 | 行为 |
| --- | --- |
| 开启桥接的 OpenAI 专组，有合格 OAuth 账号且没有 API Key 和托管连接 | 上传 MP4 时自动使用网关暂存。可用 `X-Sub2API-Video-Backend: native` 保留原 Files 路径 |
| OpenAI 混合组 | 默认使用支持 Responses 的直连 API Key。上传 MP4 时显式传 `X-Sub2API-Video-Backend: codex` 才选择桥接 |
| 复合组 | 仅接受显式 `codex` 暂存。推理模型必须明确路由到 OpenAI，跨平台歧义会被拒绝 |
| 独立音频或客户端执行的 `video_read` | 原生 Responses 按账号能力转发。内联音频和客户端工具回执不需要开启 MP4 桥接 |

网关用单独的 `file-cvx-` ID 标识临时文件，并验证用户和 API Key 归属。找不到文件时不会将引用转发到其他提供方。显式请求桥接但桥接未开启时返回 404。

## 原生 Files（OpenAI API Key）

- `POST /v1/files` 接收 `multipart/form-data`，只接受一个非空 `file` 和 `purpose=user_data`。单文件最多 100 MiB，仍受入口请求体上限限制；每用户最多 100 个文件、总计 1 GiB。凭据与分组沿用当前 API Key 的调度约束。
- `GET /v1/files` 只列出当前用户经本网关上传的记录，可用 `limit`、`after`、`order` 和 `purpose=user_data`。详情、下载及删除沿用 `/v1/files/{id}` 与 `/v1/files/{id}/content`。列表不包含进程内暂存的 MP4。
- 原生文件由上传账号所在的上游保存，Redis 记录文件归属和配额。音视频引用和 `input_file`、`input_image` 中以 `file-` 或 `file_` 开头的 `file_id` 在调度和发送前校验用户、账号、上游地址和到期时间。多文件必须属于同一目标。未登记的原生 Files ID 无法使用。内联内容、URL 和其他格式的普通附件 ID 沿用原有处理。
- 上传遇到明确拒绝（408 以外的 4xx 或 501）时立即释放配额预占，即使错误正文过大或读取中断。只有上游明确不支持上传端点才允许另选账号。超时、失联或写入归属失败可能已经生成文件，保留配额预占并停止重发，需核对上游后再处理。
- 原生文件和暂存文件不可互换。若要客户端无额外请求头地使用 OAuth 读视频，请使用开启桥接的 OpenAI OAuth 专组，并让同一调用 Key 的上传和推理落在同一网关进程。

## 启用和回滚

1. 选择能调用目标模型的直连 OpenAI OAuth 账号，确认有 `chatgpt_account_id`，关闭账号透传。PAT、Agent Identity、影子账号、插件接管、托管连接、SIWC、Excel BPS、Prism、动态请求代理不适用。避免混用具备不同音频权限的账号。
2. 在管理后台账号创建、编辑或批量编辑中启用「Codex 视频读取桥接」。也可以在渠道里设置。优先级依次是账号 `extra.codex_video_read_bridge`、渠道 OpenAI 平台设置、全局 `gateway.codex_video_read_bridge_enabled`。未覆盖即继承，上层的明确配置优先。
3. 初次使用保持「读取视频原声」关闭。画面验证通过后再对单个测试账号开启 `extra.codex_video_read_audio`。这是实验性选项。须分别验证独立 WAV 和视频中只有声音才能回答的问题。
4. 停用时先关闭账号上的原声与桥接，取消渠道覆盖，确认全局关闭。已上传的临时文件仍可由原调用方删除。没有新增数据库迁移。

## 可选的读取时间回执

试点时请先确认该 OAuth 工作区能调用 `video_understanding.video_view`。能上传 MP4 或单独处理 WAV 都不足以证明这一点。若工具调用收到上游明确的 `-32001 Unknown tool`，网关返回 HTTP 422。上传后不会切换账号重放视频。

在已开启桥接的单个账号上，将 `extra.codex_video_read_coverage` 设为布尔值 `true`。缺省关闭，原声仍需单独开启 `extra.codex_video_read_audio`。此选项无需数据库迁移，不改变原生 Files 通道。撤回时先停止分配新的测试请求，等在途调用完成后移除该字段或设为 `false`。

- 开启后，`video_read_call` 带有 `sub2api_video_backend: "codex_mcp"`。工具标签与媒体数量、时间窗口及实际音频长度一致时，`sub2api_coverage` 为 `tool_timestamps`，并返回相同 `call_id` 的 `video_read_call_output`。
- 回执只含 `output.frames[].timestamp_seconds` 和可选的 `output.audio.start_seconds`、`end_seconds`，不含媒体、地址或工具原文。帧时间来自工具提供的标签，可能与窗口起点不同。标签缺失或冲突时标记为 `unknown`，省略该次时间回执。
- 这些字段表示 Codex 桥接实际读取的片段。不能据此推断整个视频已被逐秒读取，或上游已经执行了原生 Responses 托管工具。

若多个组共用 OAuth 账号，保持账号选项缺省，仅给目标组绑定独立渠道。在该渠道的 `features_config` 中将 `codex_video_read_bridge`、`codex_video_read_audio`、`codex_video_read_coverage` 各设为 `{"openai":true}`。原声和时间回执只从当前调用分组明确开启桥接的活动渠道继承。账号上的显式布尔设置优先，包括 `false`。关闭渠道或撤回授权后，后续轮次重新校验。

## 请求示例

用同一个网关 Key 上传、读取、删除。下面的示例要求 Bash、curl 和 jq。请预先将可信网关的地址（含 `/v1`）及专用 Key 放在环境变量 `BASE` 与 `KEY` 中。不要在终端开启命令跟踪。

```bash
set -euo pipefail
file_id=$(curl -fsS "$BASE/files" \
  -H "Authorization: Bearer $KEY" \
  -H "X-Sub2API-Video-Backend: codex" \
  -F purpose=user_data -F file=@clip.mp4 |
  jq -er '.id | select(test("^file-cvx-[0-9a-f]{32}$"))')
cleanup() {
  curl -fsS -X DELETE "$BASE/files/$file_id" -H "Authorization: Bearer $KEY" >/dev/null
}
trap cleanup EXIT
jq -n --arg id "$file_id" '{
  model: "gpt-6.3-astra", stream: false, store: false,
  tools: [{type: "video_read", execution: "server"}],
  input: [{role: "user", content: [
    {type: "input_video_reference", execution: "server", file_id: $id},
    {type: "input_text", text: "按时间顺序描述画面。"}
  ]}]
}' | curl -fsS "$BASE/responses" -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" --data-binary @-
```

仅支持非流式 HTTP、单个视频、一个服务端视频工具和用户文本。不要附加其他工具、前一响应 ID、后台执行或压缩请求。追问可在有效期内重新引用文件，会产生新的上传与推理开销。

## 数据流与边界

- 上传先暂存在当前网关进程，默认有效期 15 分钟。重启即丢失。多副本需按调用 Key 维持实例亲和。默认单文件 32 MiB，每用户 64 MiB，暂存总计 128 MiB。所有组共用 128 MiB 工作内存预算和 8 个并发读取循环上限。
- `GATEWAY_CODEX_VIDEO_LARGE_UPLOAD_GROUP_ID` 默认 0。设为一个 OpenAI 专属视频组的 ID 且该组渠道明确启用桥接后，使用独立暂存池。该池单文件 100 MiB（104857600 字节），每用户跨 Key 合计 128 MiB，每进程 512 MiB。请为 multipart 请求体预留额外 1 MiB。外部入口、连接超时和上游处理能力仍可能限制实际可用大小。
- 大文件专属池接收客户端文件的时限为 4 分钟。对超过 32 MiB 的原片，网关上传至上游的单次 PUT 最长 3 分钟，合计最多 4 分钟。客户端或外部网络的超时仍会提前结束请求。
- 开始推理时，网关验证目标、工作区和凭据，再把原片上传至官方文件服务。即使只读画面，原片也可能包含声音。删除临时文件只清理网关副本。不要记录授权头、视频、音轨或完整文件 ID。
- 模型通过普通函数选择窗口和帧率。网关向官方 `video_understanding.video_view` 请求画面或画面加原声，再通过文字回执和用户消息中的 `input_image`、可选 `input_audio.audio_url` 提交给下一轮。网关合成对外的 `video_read_call`。仅凭这个字段不能证明上游托管模型原生执行了公开的 `video_read`。
- 最多 4 次读取加最终回答，每次最多 12 帧。音轨每次最多 30 秒，接受单个符合要求的 PCM16 WAV。显式分页、缺音轨、全零静音或音频格式不合规会中止视听请求。检查 `audio.start_seconds`、`audio.end_seconds` 和实际答案。现有画面审核不覆盖语音内容。
- 上传原片字节后不再换账号重放。各轮独立计价，有正式用量的已执行轮次在后续失败或断线时仍可能计费。出现模型无权访问的错误时，先用同一账号完成纯文本预检，上传成功不能替代推理验收。
