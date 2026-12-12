# 在 Sub2API 启用 GPT-6.3 Astra 持续推理

1. 部署更新后的前后端。选择有 `gpt-6.3-astra` 权限、支持原生 Responses 的 OpenAI 上游。账号模型映射使用同名目标，不要指向 `gpt-6-astra`。原有 `gpt-6` 别名不变。
2. 使用模型白名单或自定义 Codex 模型列表时，将 `gpt-6.3-astra` 加入相应列表。分组的最高思考强度留空或选 `persistent`，API Key 的固定强度留空。已有较低上限会按分组策略降档或拒绝请求。
3. 更新支持 Persistent 的 Codex 客户端并刷新模型列表。若客户端指定本地 `model_catalog_json` 或限制可选档位，还需在本地目录和档位列表中放行 `persistent`。选择 GPT-6.3 Astra，再选 Persistent。

## API 调用

向 `POST /v1/responses` 发送以下请求，使用常规 Bearer API Key：

```json
{
  "model": "gpt-6.3-astra",
  "input": "检查排班表是否满足所有约束，并逐项验证。",
  "tools": [{"type": "clock"}],
  "reasoning": {"experimental": {"persistent": {"deadline": "24h"}}}
}
```

也可将上述 `reasoning` 替换为 `{"effort":"persistent"}`。Sub2API 会转换为原生结构并补齐缺少的 `clock`。原生模式不能同时指定固定强度。分组可将该模式映射到固定强度或拒绝，但不能自动将普通请求升级为持续推理。

验证时检查用量记录中请求强度和实际强度是否均为 `persistent`。如实际为其他值，检查分组上限、映射和 API Key 固定强度。若 HTTP 返回 400，检查模型映射、上游协议及请求字段。

`24h` 是上游目前支持的任务期限，不能保证连接持续 24 小时。本次支持请求转发，不增加后台任务托管、轮询或断线续跑功能。上游授权、客户端和代理超时仍然生效。

参考：[持续推理协议](https://developers.openai.com/api/docs/guides/persistent-reasoning/) · [模型与价格](https://developers.openai.com/api/docs/models/gpt-6.3-astra/)
