# Streaming first-response mode

In System Settings > Gateway Services > Gateway Forwarding, enable the
"Use first response for first-token timing" switch. The stored setting is
`stream_first_response_enabled` and defaults to `false`. No schema migration
is required. Saving updates the runtime settings cache; each stream uses the
setting captured when it starts.

When enabled, a real upstream JSON event can start downstream output without
waiting for generated text. Metadata such as `response.created`, an assistant
role chunk, or `message_start` is forwarded using the requested protocol.

For OpenAI Responses, regular HTTP streams record `first_token_ms` when
the gateway receives upstream response headers. WebSocket sessions (including
the HTTP bridge) and WS-accelerated HTTP streams use the first valid
non-terminal upstream event of each turn. WS heartbeats, `codex.*` control
frames, SSE comments, and `[DONE]` do not start first-response timing.
SIWC passthrough can still hold metadata until output arrives
to allow a retry if the subscription is exhausted.

The usage table prefers `queue_timing.server_first_token_ms` when measured.
This includes time spent waiting at the gateway, including earlier attempts
where applicable. Older records fall back to `first_token_ms`. Neither value
measures when the client displays text. Disabling the switch restores the
saved OpenAI TTFT setting.

The switch applies to HTTP SSE and Responses WebSocket forwarding, including
Chat Completions, Messages, Gemini, Antigravity, and their protocol bridges.
It does not switch the account's upstream transport, generate placeholder
answer text, or change token usage. Bridges wait for an upstream event before
emitting their initial protocol metadata in this mode.

Downstream clients that measure the first response event can observe this
earlier event. Clients that explicitly ignore metadata and wait for nonempty
answer text will still measure content arrival. The gateway cannot override
that client-side rule.

Once metadata has been sent, the request cannot be silently replayed against
another account. Subsequent failures end the current stream. An empty Responses
completion after metadata is emitted as `response.failed`, not successful empty
output. Disabling the switch restores the previous buffering and timing rules.

Regression tests cover settings persistence and cache reload, enabled/disabled
HTTP flush ordering, usage-only Chat timing, protocol metadata conversion,
post-metadata failure and empty completion, and WebSocket per-turn timing.
These tests use simulated upstreams; they are not live-provider latency results.

## OpenAI Responses timing in usage details

In Admin > Usage, select the latency cell to inspect a request. Collection
works independently of the first-response switch. The four content fields
come from the final attempt. An earlier failed attempt or a different trace
cannot fill a missing field.

- For an HTTP client, `sse_event_first_ms` measures the first complete
  non-heartbeat SSE data event flushed by the gateway since application
  entry. This also applies to HTTP streams accelerated via upstream WS.
- For a WS client, `upstream_event_first_ms` measures receipt by the gateway
  since this turn began, including when the upstream uses HTTP.
  The scope is `final_attempt_offsets_from_ws_turn_start`. The observation
  can include a terminal event even when no first token was observed.
- Semantic activity can include reasoning and tool input. Reasoning and
  visible answer text are recorded separately from typed events. A tool-only
  response can have no answer text. Empty measurements appear as a dash.

`GET /api/v1/admin/usage/:id/timing` returns up to 20 traces for an existing
usage row. It requires administrator access. The separate observer endpoint
retains its own-record restriction. The usage summary stays empty if more
than one trace matches. Individual traces remain selectable in the dialog.

The existing bounded writer saves details asynchronously and targets 30 days
of retention. A newly created record can take a moment to populate. A full
queue can drop a diagnostic detail without retrying the model call or billing.
Older unmeasured events cannot be reconstructed from aggregate latency.
Timing details contain metadata only. They cannot establish when a client
received or rendered the answer.

Validated on 2026-10-15: 351 selected Go test cases (including subtests), 67
frontend settings/locale tests, Vue type checking, and ESLint on changed frontend
files passed. Desktop (1440px) and mobile (390px) browser checks confirmed default
off, save/reload on and off, keyboard control, accessible labels, and no overlap.
The unrestricted service test suite exceeded its 120-second timeout. The `unit`
build remains blocked by existing duplicate `routingTestAccount` declarations and
outdated `handleCCStreamingFromAnthropic` calls in unrelated tests.
