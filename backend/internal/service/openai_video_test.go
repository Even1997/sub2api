//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func openAIVideoTestAccount() *Account {
	return &Account{
		ID:          91,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "upstream-key",
			"base_url": "https://video-upstream.example/v1",
			"model_mapping": map[string]any{
				"3.0": "upstream-video-3",
			},
		},
	}
}

func openAIVideoResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}, "X-Request-Id": []string{"upstream-request"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenAIVideoCapabilityAllowsOnlyOpenAIAPIKeyAccounts(t *testing.T) {
	require.True(t, (&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}).SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityVideos))
	require.False(t, (&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}).SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityVideos))
	require.False(t, (&Account{Platform: PlatformGrok, Type: AccountTypeAPIKey}).SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityVideos))
}

func TestParseGrokMediaRequestRecognizesOpenAIVideoAliases(t *testing.T) {
	info := ParseGrokMediaRequest("application/json", []byte(`{"model":"3.0","seconds":6,"resolution_name":"720p"}`))

	require.Equal(t, 6, info.DurationSeconds)
	require.Equal(t, VideoBillingResolution720P, info.Resolution)
}

func TestBuildOpenAIVideoURLHandlesVersionedBaseURL(t *testing.T) {
	require.Equal(t, "https://video-upstream.example/v1/videos", buildOpenAIVideoURL("https://video-upstream.example/v1", GrokMediaEndpointVideosGenerations, ""))
	require.Equal(t, "https://video-upstream.example/v1/videos/task%2Fone", buildOpenAIVideoURL("https://video-upstream.example/v1", GrokMediaEndpointVideoStatus, "task/one"))
	require.Equal(t, "https://video-upstream.example/v1/videos/task%2Fone/content", buildOpenAIVideoURL("https://video-upstream.example/v1", GrokMediaEndpointVideoContent, "task/one"))
}

func TestBuildOpenAIVideoRequestDoesNotForwardClientUserAgent(t *testing.T) {
	svc := &OpenAIGatewayService{}
	c, _ := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)
	c.Request.Header.Set("User-Agent", "Python-urllib/3.12")

	req, err := svc.buildOpenAIVideoRequest(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideosGenerations, "https://video-upstream.example/v1/videos", []byte(`{}`), "application/json", "upstream-key")

	require.NoError(t, err)
	require.NotEqual(t, "Python-urllib/3.12", req.Header.Get("User-Agent"))
	require.NotContains(t, req.Header.Get("User-Agent"), "Python-urllib")
	require.NotEmpty(t, req.Header.Get("User-Agent"), "empty UA lets net/http send Go-http-client/1.1")
}

func TestBuildOpenAIVideoRequestUsesAccountUserAgent(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := openAIVideoTestAccount()
	account.Credentials["user_agent"] = "video-proxy/1.0"
	c, _ := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)
	c.Request.Header.Set("User-Agent", "Python-urllib/3.12")

	req, err := svc.buildOpenAIVideoRequest(context.Background(), c, account, GrokMediaEndpointVideosGenerations, "https://video-upstream.example/v1/videos", []byte(`{}`), "application/json", "upstream-key")

	require.NoError(t, err)
	require.Equal(t, "video-proxy/1.0", req.Header.Get("User-Agent"))
}

func TestForwardOpenAIVideoCreateAppliesChannelAndAccountModelMappings(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusOK, "application/json", `{"data":{"task_id":"task-1","status":"queued"}}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)
	body := []byte(`{"model":"video3.0","prompt":"waves","seconds":6,"resolution_name":"720p"}`)

	result, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideosGenerations, "", body, "application/json", "3.0")

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "task-1", result.ResponseID)
	require.Equal(t, "3.0", result.Model)
	require.Equal(t, "upstream-video-3", result.UpstreamModel)
	require.Equal(t, 6, result.VideoDurationSeconds)
	require.Equal(t, VideoBillingResolution720P, result.VideoResolution)
	require.Equal(t, http.MethodPost, upstream.request.Method)
	require.Equal(t, "https://video-upstream.example/v1/videos", upstream.request.URL.String())
	require.Equal(t, "Bearer upstream-key", upstream.request.Header.Get("Authorization"))
	forwarded, readErr := io.ReadAll(upstream.request.Body)
	require.NoError(t, readErr)
	require.Equal(t, "upstream-video-3", gjson.GetBytes(forwarded, "model").String())
	require.Equal(t, "waves", gjson.GetBytes(forwarded, "prompt").String())
	require.Equal(t, int64(6), gjson.GetBytes(forwarded, "seconds").Int())
	require.Equal(t, "720p", gjson.GetBytes(forwarded, "resolution_name").String())
}

func TestForwardOpenAIVideoCreateOmitsConfiguredDurationFields(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusOK, "application/json", `{"data":{"task_id":"task-fixed","status":"queued"}}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, _ := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)
	account := openAIVideoTestAccount()
	account.Extra = map[string]any{openAIVideoOmitDurationExtraKey: true}

	result, err := svc.ForwardOpenAIVideo(context.Background(), c, account, GrokMediaEndpointVideosGenerations, "", []byte(`{"model":"video3.0","prompt":"waves","duration":30,"seconds":30,"resolution":"720p"}`), "application/json", "3.0")

	require.NoError(t, err)
	require.Equal(t, VideoBillingMaxDurationSeconds, result.VideoDurationSeconds)
	forwarded, readErr := io.ReadAll(upstream.request.Body)
	require.NoError(t, readErr)
	require.False(t, gjson.GetBytes(forwarded, "duration").Exists())
	require.False(t, gjson.GetBytes(forwarded, "seconds").Exists())
	require.Equal(t, "upstream-video-3", gjson.GetBytes(forwarded, "model").String())
	require.Equal(t, "720p", gjson.GetBytes(forwarded, "resolution").String())
}

func TestForwardOpenAIVideoCreateRewritesMultipartModelWithoutDroppingParts(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("model", "video3.0"))
	require.NoError(t, writer.WriteField("prompt", "ocean"))
	require.NoError(t, writer.WriteField("seconds", "5"))
	require.NoError(t, writer.WriteField("resolution_name", "1080p"))
	require.NoError(t, writer.WriteField("preset", "cinematic"))
	file, err := writer.CreateFormFile("first_frame", "frame.png")
	require.NoError(t, err)
	_, err = file.Write([]byte("png-payload"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusOK, "application/json", `{"id":"task-2","status":"queued"}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, _ := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)

	result, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideosGenerations, "", body.Bytes(), writer.FormDataContentType(), "3.0")

	require.NoError(t, err)
	require.Equal(t, "task-2", result.ResponseID)
	require.Equal(t, 5, result.VideoDurationSeconds)
	require.Equal(t, VideoBillingResolution1080P, result.VideoResolution)
	mediaType, params, parseErr := mime.ParseMediaType(upstream.request.Header.Get("Content-Type"))
	require.NoError(t, parseErr)
	require.Equal(t, "multipart/form-data", mediaType)
	forwarded, readErr := io.ReadAll(upstream.request.Body)
	require.NoError(t, readErr)
	reader := multipart.NewReader(bytes.NewReader(forwarded), params["boundary"])
	fields := map[string]string{}
	files := map[string][]byte{}
	for {
		part, nextErr := reader.NextPart()
		if nextErr == io.EOF {
			break
		}
		require.NoError(t, nextErr)
		data, partErr := io.ReadAll(part)
		require.NoError(t, partErr)
		if part.FileName() == "" {
			fields[part.FormName()] = string(data)
		} else {
			files[part.FormName()] = data
		}
	}
	require.Equal(t, "upstream-video-3", fields["model"])
	require.Equal(t, "ocean", fields["prompt"])
	require.Equal(t, "5", fields["seconds"])
	require.Equal(t, "1080p", fields["resolution_name"])
	require.Equal(t, "cinematic", fields["preset"])
	require.Equal(t, []byte("png-payload"), files["first_frame"])
}

func TestForwardOpenAIVideoStatusUsesCanonicalGETAndExtractsCompletion(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusOK, "application/json", `{"data":{"task_id":"task-3","state":"completed","output_url":"https://cdn.example/task-3.mp4","model":"3.0","seconds":7}}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := grokMediaContentTestContext(http.MethodGet, "https://api.example/v1/videos/task-3", nil)

	result, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideoStatus, "task-3", nil, "", "")

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, http.MethodGet, upstream.request.Method)
	require.Equal(t, "https://video-upstream.example/v1/videos/task-3", upstream.request.URL.String())
	require.Equal(t, "task-3", result.ResponseID)
	require.Equal(t, 1, result.VideoCount)
	require.Equal(t, 7, result.VideoDurationSeconds)
}

func TestForwardOpenAIVideoStatusPreservesDirectVideoURL(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusOK, "application/json", `{"id":"task-direct","status":"completed","video":{"url":"https://cdn.example/task-direct.mp4"}}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := grokMediaContentTestContext(http.MethodGet, "https://api.example/v1/videos/task-direct", nil)

	_, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideoStatus, "task-direct", nil, "", "")

	require.NoError(t, err)
	require.Equal(t, "https://cdn.example/task-direct.mp4", gjson.Get(recorder.Body.String(), "video.url").String())
}

func TestForwardOpenAIVideoPreservesUpstreamErrorStatusAndBody(t *testing.T) {
	want := `{"error":{"message":"invalid video parameters","type":"invalid_request_error"}}`
	upstream := &grokMediaContentUpstreamStub{response: openAIVideoResponse(http.StatusBadRequest, "application/json", want)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := grokMediaContentTestContext(http.MethodPost, "https://api.example/v1/videos", nil)

	_, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideosGenerations, "", []byte(`{"model":"video3.0"}`), "application/json", "3.0")

	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.JSONEq(t, want, recorder.Body.String())
}

func TestForwardOpenAIVideoContentStreamsRangeAndMarksCompletion(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: &http.Response{
		StatusCode: http.StatusPartialContent,
		Header: http.Header{
			"Content-Type":  []string{"video/mp4"},
			"Content-Range": []string{"bytes 0-4/10"},
		},
		Body: io.NopCloser(strings.NewReader("video")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := grokMediaContentTestContext(http.MethodGet, "https://api.example/v1/videos/task-4/content", map[string]string{"Range": "bytes=0-4"})

	result, err := svc.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideoContent, "task-4", nil, "", "")

	require.NoError(t, err)
	require.Equal(t, http.StatusPartialContent, recorder.Code)
	require.Equal(t, "video", recorder.Body.String())
	require.Equal(t, "https://video-upstream.example/v1/videos/task-4/content", upstream.request.URL.String())
	require.Equal(t, "bytes=0-4", upstream.request.Header.Get("Range"))
	require.Equal(t, 1, result.VideoCount)
	require.Equal(t, "task-4", result.ResponseID)
}

func TestOpenAIVideoAccountPathControlsOnlyCreation(t *testing.T) {
	for _, tc := range []struct {
		setting any
		want    string
	}{{nil, "/v1/videos"}, {"", "/v1/videos"}, {"/v1/videos/generations", "/v1/videos/generations"}, {"https://wrong.example/v1/videos", ""}, {"/v1/videos?alias=x", ""}, {true, ""}} {
		account := openAIVideoTestAccount()
		account.Credentials["openai_video_create_path"] = tc.setting
		account.Credentials["base_url"] = "https://video-upstream.example/v1"
		u := &grokMediaContentUpstreamStub{response: openAIVideoResponse(200, "application/json", `{"id":"job-1"}`)}
		s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: u}
		c, _ := grokMediaContentTestContext(http.MethodPost, "https://api.example/videos/generations", nil)
		_, err := s.ForwardOpenAIVideo(context.Background(), c, account, GrokMediaEndpointVideosGenerations, "", []byte(`{"model":"video3.0","seconds":6}`), "application/json", "")
		if tc.want == "" {
			require.Error(t, err)
			require.Nil(t, u.request)
		} else {
			require.NoError(t, err)
			require.Equal(t, tc.want, u.request.URL.Path)
			require.Nil(t, u.request.GetBody)
		}
		u.response = openAIVideoResponse(200, "application/json", `{"id":"job-1","request_id":"trace-1","status":"queued"}`)
		c, _ = grokMediaContentTestContext(http.MethodGet, "https://api.example/videos/job-1", nil)
		_, err = s.ForwardOpenAIVideo(context.Background(), c, account, GrokMediaEndpointVideoStatus, "job-1", nil, "", "")
		require.NoError(t, err)
		require.Equal(t, "/v1/videos/job-1", u.request.URL.Path)
	}
}

func TestOpenAIVideoReceiptRejectsDifferentJobBeforeWritingOrBilling(t *testing.T) {
	u := &grokMediaContentUpstreamStub{response: openAIVideoResponse(200, "application/json", `{"id":"job-1","data":{"task_id":"other","status":"completed","url":"https://media.example/secret"}}`)}
	s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: u}
	c, w := grokMediaContentTestContext(http.MethodGet, "https://api.example/videos/job-1", nil)
	r, err := s.ForwardOpenAIVideo(context.Background(), c, openAIVideoTestAccount(), GrokMediaEndpointVideoStatus, "job-1", nil, "", "")
	require.Error(t, err)
	require.Nil(t, r)
	require.Equal(t, 502, w.Code)
	require.NotContains(t, w.Body.String(), "secret")
}

func TestOpenAIVideoStatusNestedReceiptAllowsSeparateTrace(t *testing.T) {
	r, err := ParseVideoTaskReceipt(&VideoTask{TaskID: "job-1"}, GrokMediaEndpointVideoStatus, []byte(`{"request_id":"trace", "data":{"task_id":"job-1","state":"completed","output_url":"https://media.example/a.mp4?sig=temp","seconds":6}}`))
	require.NoError(t, err)
	require.Equal(t, "completed", r.Status)
	require.Len(t, r.Outputs, 1)
	require.Equal(t, 6.0, *r.DurationSeconds)
}

func TestCompatibleVideoSeedanceExplicitTiersAnd4KQuote(t *testing.T) {
	model := "seedance-2"
	rate, legacy := 0.12, 0.002
	gid := int64(41)
	key := &APIKey{GroupID: &gid, Group: &Group{ID: gid, VideoPrice480P: &legacy, ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeVideo, Intervals: []PricingInterval{{TierLabel: "4k", PerRequestPrice: &rate}}}}}}
	svc := &OpenAIGatewayService{resolver: &ModelPricingResolver{}}
	parse := func(raw string) (GrokMediaRequestInfo, error) {
		info := ParseGrokMediaRequest("application/json", []byte(raw))
		err := svc.PrepareCompatibleVideo(context.Background(), key, model, &info)
		return info, err
	}
	info, err := parse(`{"model":"seedance-2"}`)
	require.NoError(t, err)
	require.Equal(t, "720p", info.Resolution)
	info, err = parse(`{"model":"seedance-2-1080p"}`)
	require.NoError(t, err)
	require.Equal(t, "1080p", info.Resolution)
	for _, raw := range []string{`{"resolution":"720p","resolution_name":"4k","seconds":5}`, `{"size":"2160x3840"}`, `{"resolution":"4k","seconds":-1}`, `{"resolution":"4k","duration":2,"seconds":5}`, `{"resolution":"4k","seconds":20}`, `{"resolution":"8k"}`} {
		_, err = parse(raw)
		require.Error(t, err, raw)
	}
	req := `{"model":"seedance-2","size":"3840x2160","seconds":"5"}`
	info, err = parse(req)
	require.NoError(t, err)
	require.Equal(t, "4k", info.Resolution)
	require.InDelta(t, 0.6, *info.OpenAIVideoBaseCost, 1e-9)
	key.Group.ModelPricing[0].BillingMode = BillingModePerRequest
	info, err = parse(req)
	require.NoError(t, err)
	require.InDelta(t, 0.12, *info.OpenAIVideoBaseCost, 1e-9)
	key.Group.ModelPricing[0].Intervals = nil
	_, err = parse(req)
	require.ErrorContains(t, err, "explicit 4k")
}
