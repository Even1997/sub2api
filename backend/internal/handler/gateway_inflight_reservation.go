package handler

import (
	"bytes"
	"context"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// inflightReservationEstimator 估算单请求在途预留金额（USD）；false 表示无法定价。
type inflightReservationEstimator interface {
	EstimateInflightReservation(ctx context.Context, apiKey *service.APIKey, req service.InflightEstimateRequest) (float64, bool)
}

var inflightOutputLimitPaths = [...]string{
	"max_tokens",
	"max_completion_tokens",
	"max_output_tokens",
	"generationConfig.maxOutputTokens",
	"generation_config.max_output_tokens",
}

func parsePositiveJSONInt(raw []byte) int {
	if len(raw) == 0 || raw[0] < '0' || raw[0] > '9' {
		return 0
	}
	var n int64
	simple := true
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			simple = false
			break
		}
		if n > (math.MaxInt64-int64(c-'0'))/10 {
			simple = false
			break
		}
		n = n*10 + int64(c-'0')
	}
	if simple {
		if n > 0 {
			return int(n)
		}
		return 0
	}
	if v := gjson.ParseBytes(raw); v.Type == gjson.Number && v.Int() > 0 {
		return int(v.Int())
	}
	return 0
}

// requestMaxOutputTokens 从请求体中提取输出 token 上限（兼容 Anthropic / OpenAI Chat / Responses / Gemini）。
func requestMaxOutputTokens(body []byte) int {
	// Every supported field contains "max". Escaped ASCII identifier keys
	// still need scanning, while ordinary \u003c / CJK escapes cannot spell "max".
	if !bytes.Contains(body, []byte("max")) && !jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return 0
	}
	var vals [5]int
	var seen [5]bool
	if jsonfast.ScanObjectFields(body, func(key, quoted []byte, needsDecode bool, valStart, valEnd int) bool {
		switch {
		case !seen[0] && jsonfast.KeyEquals(key, quoted, needsDecode, "max_tokens"):
			seen[0] = true
			vals[0] = parsePositiveJSONInt(body[valStart:valEnd])
			return vals[0] <= 0
		case !seen[1] && jsonfast.KeyEquals(key, quoted, needsDecode, "max_completion_tokens"):
			seen[1] = true
			vals[1] = parsePositiveJSONInt(body[valStart:valEnd])
		case !seen[2] && jsonfast.KeyEquals(key, quoted, needsDecode, "max_output_tokens"):
			seen[2] = true
			vals[2] = parsePositiveJSONInt(body[valStart:valEnd])
		case !seen[3] && jsonfast.KeyEquals(key, quoted, needsDecode, "generationConfig"):
			seen[3] = true
			if valStart < valEnd && body[valStart] == '{' {
				sub := body[valStart:valEnd]
				jsonfast.ScanObjectFields(sub, func(sk, sq []byte, sNeeds bool, svs, sve int) bool {
					if jsonfast.KeyEquals(sk, sq, sNeeds, "maxOutputTokens") {
						vals[3] = parsePositiveJSONInt(sub[svs:sve])
						return false
					}
					return true
				})
			}
		case !seen[4] && jsonfast.KeyEquals(key, quoted, needsDecode, "generation_config"):
			seen[4] = true
			if valStart < valEnd && body[valStart] == '{' {
				sub := body[valStart:valEnd]
				jsonfast.ScanObjectFields(sub, func(sk, sq []byte, sNeeds bool, svs, sve int) bool {
					if jsonfast.KeyEquals(sk, sq, sNeeds, "max_output_tokens") {
						vals[4] = parsePositiveJSONInt(sub[svs:sve])
						return false
					}
					return true
				})
			}
		}
		return true
	}) {
		for _, v := range vals {
			if v > 0 {
				return v
			}
		}
		return 0
	}
	for _, path := range inflightOutputLimitPaths {
		if v := gjson.GetBytes(body, path); v.Exists() && v.Type == gjson.Number && v.Int() > 0 {
			return int(v.Int())
		}
	}
	return 0
}

// tokenInflightEstimate 文本类请求的估算输入。
func tokenInflightEstimate(model string, body []byte) service.InflightEstimateRequest {
	return service.InflightEstimateRequest{
		Model:     model,
		BodyBytes: len(body),
		MaxTokens: requestMaxOutputTokens(body),
		Kind:      service.InflightEstimateToken,
	}
}

// videoReadInflightEstimate 为服务端多轮 video_read 循环估算在途预留输入（最多 5 轮 + 16 MiB 抽帧预算）。
// Codex OAuth 转换在每轮转发前都会剥离客户端传入的 max_output_tokens，因此忽略客户端输出上限，统一按配置的默认输出估算。
func videoReadInflightEstimate(model string, body []byte) service.InflightEstimateRequest {
	var serviceTier, reasoningEffort string
	if len(body) > 0 {
		serviceTier = gjson.GetBytes(body, "service_tier").String()
		if effort := service.CanonicalRequestedReasoningEffort(body, model); effort != nil {
			reasoningEffort = *effort
		}
	}
	return service.InflightEstimateRequest{
		Model:              model,
		BodyBytes:          len(body),
		MaxTokens:          0,
		Kind:               service.InflightEstimateToken,
		Turns:              openaivideo.MaxInferenceTurns,
		ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		ServiceTier:        serviceTier,
		ReasoningEffort:    reasoningEffort,
	}
}

func inflightNoop() {}

// reserveInflightBalance 在 CheckBillingEligibility 之后为余额模式请求登记在途预留。
//
// 成功时把预留句柄挂到 c.Request 的 context 上：之后通过 submit*UsageRecordTask 提交的
// 计费任务会接管一个引用，直到余额缓存实际扣减后才释放。返回的 done 必须 defer 调用
// （停止续期并归还 handler 引用；没有提交计费任务时即刻释放）。
// 开关关闭、订阅模式、Redis 故障时返回 no-op（fail-open）；无法定价时默认 fail-open，
// 配置 fail_closed_on_unpriced=true 时返回 ErrInsufficientBalance。
func reserveInflightBalance(
	c *gin.Context,
	billing *service.BillingCacheService,
	estimator inflightReservationEstimator,
	apiKey *service.APIKey,
	subscription *service.UserSubscription,
	req service.InflightEstimateRequest,
) (func(), error) {
	if c == nil || c.Request == nil {
		return inflightNoop, nil
	}
	ctx, done, err := reserveInflightBalanceCtx(c.Request.Context(), billing, estimator, apiKey, subscription, req)
	if err != nil {
		return inflightNoop, err
	}
	c.Request = c.Request.WithContext(ctx)
	return done, nil
}

// reserveInflightBalanceCtx 同 reserveInflightBalance，但返回携带预留句柄的新 context
// （供 WebSocket 等自管 context 的路径）。
func reserveInflightBalanceCtx(
	ctx context.Context,
	billing *service.BillingCacheService,
	estimator inflightReservationEstimator,
	apiKey *service.APIKey,
	subscription *service.UserSubscription,
	req service.InflightEstimateRequest,
) (context.Context, func(), error) {
	if provider, ok := estimator.(interface {
		RegionalFundsReadiness() *service.RegionalMetering
	}); ok {
		if funds := provider.RegionalFundsReadiness(); funds != nil {
			return ctx, inflightNoop, funds.Check(ctx)
		}
	}
	if billing == nil || estimator == nil || apiKey == nil || apiKey.User == nil || !billing.InflightReservationEnabled() {
		return ctx, inflightNoop, nil
	}
	if apiKey.Group != nil && apiKey.Group.IsSubscriptionType() && subscription != nil {
		return ctx, inflightNoop, nil
	}
	estimate, priced := estimator.EstimateInflightReservation(ctx, apiKey, req)
	if !priced && billing.InflightReservationFailClosedOnUnpriced() {
		return ctx, inflightNoop, service.ErrInsufficientBalance
	}
	if estimate <= 0 {
		return ctx, inflightNoop, nil
	}
	res, err := billing.ReserveInflight(ctx, apiKey.User, apiKey.Group, subscription, estimate)
	if err != nil {
		return ctx, inflightNoop, err
	}
	if res == nil {
		return ctx, inflightNoop, nil
	}
	return service.WithInflightReservation(ctx, res), res.HandlerDone, nil
}

// grokMediaInflightEstimate 媒体生成请求的估算输入；状态/内容查询返回空模型（不预留：
// 查询会为已生成的媒体计费，不能因余额预留而拦截用户取回已付费结果）。
func grokMediaInflightEstimate(endpoint service.GrokMediaEndpoint, model string, info service.GrokMediaRequestInfo, body []byte) service.InflightEstimateRequest {
	if !endpoint.IsGenerationRequest() {
		return service.InflightEstimateRequest{}
	}
	switch endpoint {
	case service.GrokMediaEndpointImagesGenerations, service.GrokMediaEndpointImagesEdits:
		return service.InflightEstimateRequest{Model: model, BodyBytes: len(body), Kind: service.InflightEstimateImage, Units: info.N}
	default:
		return service.InflightEstimateRequest{
			Model:                model,
			BodyBytes:            len(body),
			Kind:                 service.InflightEstimateVideo,
			Units:                1,
			VideoResolution:      info.Resolution,
			VideoDurationSeconds: info.DurationSeconds,
		}
	}
}

// grokVoiceSTTBytesPerSecond STT 时长粗估（~128kbps 压缩音频）。
const grokVoiceSTTBytesPerSecond = 16000

// grokVoiceInflightEstimate 语音 HTTP 接口估算：TTS 按输入字符数（百万字符），STT 按音频字节粗估时长（小时）。
// 其他接口（custom-voices）无音频计量，返回的估算为 0（不预留）。
func grokVoiceInflightEstimate(endpoint string, body []byte) service.InflightEstimateRequest {
	req := service.InflightEstimateRequest{Model: endpoint, Kind: service.InflightEstimateAudio, AudioMode: endpoint}
	switch endpoint {
	case "tts":
		req.AudioUnits = float64(len([]rune(extractGrokTTSInputText(body)))) / 1e6
	case "stt":
		req.AudioUnits = float64(len(body)) / grokVoiceSTTBytesPerSecond / 3600
	}
	return req
}
