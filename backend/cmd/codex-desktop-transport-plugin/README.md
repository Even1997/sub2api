# even.sub2api.codex-desktop-transport

OpenAI OAuth outbound transport plugin that mimics **Codex Desktop** bundled engine TLS (not the Chromium `ChatGPT.exe` shell, and not the host TUI identity).

On Windows, Desktop-bundled `codex.exe` (`codex-cli` 0.163.0-alpha.10.2) sends a **Schannel TLS 1.2** ClientHello (no GREASE, no ALPN → HTTP/1.1). Runtime (`service.go` / `transport.go`) replays that hello with uTLS `HelloCustom` from `portrait/captures/P2.json` over a **per-request** connection. Headers pass through unchanged.

Install remains disabled until plugin config `"enabled": true`. Host `Enable` refuses `enabled=false` when binding the transport. An empty `plugins.openai_oauth_account_allowlist` lets the binding rollout apply to all OAuth accounts. This plugin is mutually exclusive with the CLI rustls plugin and the CPA Chrome plugin.

See `tools/capture/README.md` for inspector usage. `connection_reuse=pool` is rejected until a capture with `reuse=pool` exists. Packaging: `go run ./tools/release check-embed` from this directory. linux-amd64 `.s2plugin` uses a dedicated publisher `key_id` (do not reuse the CLI rustls or CPA Chrome keys).

## Responses WebSocket transport (0.2.0)

A compatible gateway with `PLUGINS_CODEX_DESKTOP_NATIVE_WS=true` can negotiate `openai.oauth.responses_ws_upgrade.v1` through GetInfo. The manifest keeps the existing HTTP binding. The plugin owns the upstream TLS socket, HTTP Upgrade and bidirectional byte transfer. The gateway verifies the WebSocket handshake and manages framing, compression, ping, pooling, tool proofs and billing. WS uses standard Go TLS with certificate verification. The HTTP profile applies only to ordinary HTTP traffic.

- An old host or HTTP-only plugin keeps the original HTTP bridge. The host flag defaults to false. The new path requires a trusted, enabled Desktop runtime, an ordinary OAuth account explicitly enabled for WS v2 in `ctx_pool`, and the existing gateway WS settings. Existing special account, session and pool restrictions still apply.
- HTTP clients retain SSE. Eligible streaming Responses requests additionally require `openai_oauth_ws_sse_acceleration=true`. Eligible pre-send handshake or local size failures can return to plugin HTTP. Authentication and rate-limit refusals or ambiguous writes do not authorize replay.
- The gateway sets `sub2api-forward-mode` in gRPC metadata only. The first Forward Start carries the GET for the fixed HTTPS Responses endpoint. A status other than 101 ends the exchange. On 101, ordered BodyChunk frames carry bytes in both directions until RPC cancellation or upstream EOF. No gRPC message boundary has WebSocket frame semantics.
- A client 101 alone does not identify upstream transport. Inspect the plugin's passive health status and active/totals counters during a completed WS or accelerated SSE request. To revert to the bridge, turn off the host flag and restart the gateway.
