# 40 号机：Responses 大请求扫描优化验证

基线为线上版本 `29b347ad6`。本地 Go 1.27.4、Windows/amd64、i5-13490F，单逻辑核基准。只用合成请求；未部署。

| 测量对象 | 基线 | 修改后 | 差异 |
| --- | ---: | ---: | ---: |
| 16 MiB 纯文本、无工具，HTTP API Key 的完整 Forward 函数 | 124.95 ms | 106.89 ms | −14.5% |
| 16 MiB 控制字段摘要，长 input 在字段前 | 34.98 ms | 5.74 ms | −83.6% |
| 97 MiB 同一摘要用例 | 232.92 ms | 40.26 ms | −82.7% |
| 混合工具调用与输出的合成历史，控制字段摘要 | 2.05 ms | 0.66 ms | −67.7% |

表中为三轮中位数。完整 Forward 使用本地模拟上游，无网络等待，不包含 HTTP 入口、中间件、数据库或恢复会话；新旧二进制交错运行（每轮 2 秒），旧版 123.25–125.35 ms，新版 105.72–107.66 ms。恢复摘要仅在相应路径执行，不能与普通转发节省的时间相加。改图片工具判断之前，同一转发基准仅从约 125 ms 变为 123 ms，两组有重叠。复用缓存键的局部结果也受数据布局影响，并非每组都变快。

在 `backend` 运行：

```sh
go test -tags unit ./internal/service -run 'Test(.*(ImageGeneration|ImageNormalization|ImageIntent|CompatMessagesBridge)|RequestViewBridgeMatchesBody|RecoveryControlsDigestMatchesReference|OpenAIRequestView|OpenAI409|Issue715|OpenAIGatewayService_Forward|OpenAIOAuthPassthrough)'
go test -tags unit ./internal/service -run '^$' -bench 'Benchmark(LargeResponsesScans|RecoveryControlsToolHistory)$' -cpu 1 -benchmem -count 3
go test -tags unit ./internal/service -run '^$' -bench '^BenchmarkForward16MiBHistory$' -cpu 1 -benchmem -benchtime 2s -count 3
```

完整 Forward 的旧版对照：使用同一个 `BenchmarkForward16MiBHistory` 测试函数、相同模拟上游和测试数据，生产代码取 `29b347ad6`。不要用 `BenchmarkOpenAIHotPath_2MB` 的名字推断尺寸，其工具历史 fixture 实际约 0.86 MB。

下一步：最终版本的纯文本 Forward 采样中，图片声明预判、工具 schema 清洗、namespace 处理的调用栈累计占比分别约 16%、15%、15%（不可简单相加）。先在包含普通工具、图片工具和历史恢复的样本上统计分支命中，优先验证是否可以共用顶层字段、只遍历相关的工具声明。任何跳过路径都需要保留字段转义、重复键、嵌套声明和非法输入的现有行为。灰度时按大小和请求类型分桶，在相近吞吐和请求字节率下，对照进程 CPU 秒/完成请求、P95、错误率和恢复拒绝率，再判断整机收益。

## 409 历史恢复：复用已验证正文的输入摘要

相对于已合并上述优化的 `134a839525`，重测 16 MiB 的 API Key 恢复重发：32 条含转义文本的历史消息及一个函数工具，恢复上下文已建立，模拟 HTTP 上游。从进入 Forward 测到成功返回，不计初次触发 409、构造恢复快照、数据库和网络等待。

| 每次转发，三轮中位数 | 改前 | 改后 |
|---|---:|---:|
| Forward 调用栈采样 CPU 时间 | 543.75 ms | 418.75 ms |
| 基准墙钟时间 | 574.31 ms | 436.24 ms |
| 累计内存分配（非峰值内存） | 219.34 MiB | 126.96 MiB |

固定单逻辑核，每轮 8 次，新旧交错各 3 轮。各轮 CPU 样本估计范围分别为 542.5–550.0 ms 和 410.0–422.5 ms，新旧六次出站正文探针的 SHA-256 均相同。这是本地 API Key 重发数据，不代表全部 409、OAuth 或整机降幅。

在 `backend` 下运行 `go test -tags unit ./internal/service -run '^TestOpenAI409ProjectedInputDigestAcrossBuilders$' -bench '^BenchmarkForward16MiB409Replay$' -benchmem -cpu 1 -benchtime 8x -count 3`，可复测相同请求的转发耗时与分配。若要复测采样 CPU，在两版使用同一基准，分别生成 `-cpuprofile`，只取计时循环内 Forward 调用行的累计样本并除以调用次数。发送前仍从实际请求正文独立计算并校验摘要。
