本版改进了 Codex 多轮工具调用，减少因历史记录缺失或配对错误导致的 409。网关仍会核验会话归属并防止工具结果重复提交。

- **工具续接**　普通 Codex OAuth 支持在原生 HTTP、SSE 和 WebSocket 请求中续接已交付的工具调用。修复桌面端工具历史配对问题，避免推理摘要重复显示网关省略提示。
- **Desktop 传输**　网关可与 Codex Desktop 传输插件 0.2.0 协商原生 WebSocket，符合条件的 HTTP 流式请求也能使用上游 WS 连接池。旧插件仍走 HTTP 桥接。详见 [WS 配置与排障](https://github.com/Even1997/sub2api/blob/v2.28.3/docs/openai-ws-mode.md)。
- **媒体输入**　新增 Astra 音视频输入、OpenAI Files 上传与文件引用。可按需启用 Codex OAuth 的 MP4 读取功能，详见[媒体接入说明](https://github.com/Even1997/sub2api/blob/v2.28.3/docs/codex-video-read.md)。

**从 2.28.2 升级**　无需数据库迁移。三个工具续接开关默认关闭，每项开启后对所有分组和 API Key 的合格请求生效。若此前使用过白名单，升级前请检查已开启的选项，原名单不再限制生效范围。Desktop 原生 WS 和 MP4 桥接默认关闭，HTTP 流式加速还需在账号上单独启用。

Docker 镜像为 `ghcr.io/even1997/sub2api:2.28.3`。手动安装请用 `checksums.txt` 校验压缩包。本次发布网关，插件安装包和独立自动重登运行包不随附。
