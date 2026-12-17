package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
)

var videoTaskResolution = regexp.MustCompile(`^(?:[1-9][0-9]{1,4}x[1-9][0-9]{1,4}|[1-9][0-9]{2,3}p|4k)$`)

// Only store actual dimensions or tiers. A free-form request size can contain
// links or credentials and must never be copied verbatim to task history.
func VideoTaskResolution(values ...string) string {
	for _, raw := range values {
		value := strings.ToLower(strings.TrimSpace(raw))
		if videoTaskResolution.MatchString(value) {
			return value
		}
	}
	return ""
}

type VideoTaskOutput struct {
	ID           string `json:"id"`
	Availability string `json:"availability"`
	SourceURL    string `json:"-"`
	ContentProxy bool   `json:"-"`
}

type VideoTaskReceipt struct {
	Status          string            `json:"status"`
	Outputs         []VideoTaskOutput `json:"outputs"`
	OutputCount     *int              `json:"output_count"`
	Resolution      *string           `json:"resolution"`
	DurationSeconds *float64          `json:"duration_seconds"`
}

func VideoTaskTerminal(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

var errInvalidVideoReceipt = errors.New("invalid video task receipt")

// A request_id can be a trace when a task ID is present. Without a task ID,
// it is the fallback identity and must agree with the lookup too.
func videoReceiptTaskID(raw []byte, expected string) (string, error) {
	if !jsonfast.HasUniqueKeys(raw, 64) || !parseRawJSONView(raw).IsObject() {
		return "", errInvalidVideoReceipt
	}
	id := ""
	for _, paths := range [][]string{
		{"id", "task_id", "data.id", "data.task_id"},
		{"request_id", "data.request_id"},
		{"video_id", "data.video_id", "video.id", "video.task_id", "video.video_id", "video.request_id"},
	} {
		for _, path := range paths {
			v := gjson.GetBytes(raw, path)
			if v.Type == gjson.Null {
				continue
			}
			if v.Type != gjson.String && v.Type != gjson.Number {
				return "", errInvalidVideoReceipt
			}
			value := strings.TrimSpace(v.String())
			if value == "" {
				continue
			}
			if (id != "" && value != id) || (expected != "" && value != expected) {
				return "", errInvalidVideoReceipt
			}
			id = value
		}
		if id != "" {
			return id, nil
		}
	}
	return expected, nil
}

func videoReceiptStatus(raw []byte) string {
	switch strings.ToLower(openAIVideoString(raw, "status", "state", "task_status", "data.status", "data.state", "data.task_status")) {
	case "pending", "queued", "submitted":
		return "queued"
	case "running", "processing", "in_progress":
		return "in_progress"
	case "completed", "done", "succeeded", "success", "finished":
		return "completed"
	case "failed", "error":
		return "failed"
	case "canceled", "cancelled":
		return "cancelled"
	}
	return "unknown"
}

type videoReceiptSource struct {
	raw   string
	url   *url.URL
	proxy bool
}

// Billing and the task panel must agree about what constitutes an output.
// Stop at the first supported collection and bound it before allocating.
func videoReceiptSources(raw []byte, taskID string) ([]videoReceiptSource, error) {
	var sources []videoReceiptSource
	add := func(v gjson.Result) bool {
		if v.Type == gjson.Null {
			return true
		}
		if v.Type != gjson.String {
			return false
		}
		source := strings.TrimSpace(v.Str)
		if source == "" {
			return true
		}
		u, err := url.Parse(source)
		if err != nil || u.User != nil {
			return false
		}
		id, proxy := grokMediaVideoContentRequestID(source)
		if proxy {
			if id != taskID || len(sources) > 0 {
				return false
			}
		} else if u.Scheme != "https" || u.Hostname() == "" {
			return false
		}
		// The legacy proxy has no per-output selector.
		if len(sources) > 0 && sources[0].proxy {
			return false
		}
		sources = append(sources, videoReceiptSource{raw: source, url: u, proxy: proxy})
		return true
	}
	for _, field := range []string{"data", "videos", "outputs"} {
		array := gjson.GetBytes(raw, field)
		if !array.IsArray() {
			continue
		}
		n, valid := 0, true
		array.ForEach(func(_, item gjson.Result) bool {
			n++
			v := item.Get("url")
			if v.Type == gjson.Null || (v.Type == gjson.String && strings.TrimSpace(v.Str) == "") {
				v = item.Get("video_url")
			}
			valid = n <= 16 && add(v)
			return valid
		})
		if !valid {
			return nil, errInvalidVideoReceipt
		}
		if len(sources) > 0 {
			return sources, nil
		}
	}
	for _, field := range []string{"video.url", "content.video_url", "metadata.url", "video_url", "url", "output_url", "output.url", "download_url", "data.video.url", "data.video_url", "data.output_url", "data.output.url", "data.url", "data.download_url"} {
		if !add(gjson.GetBytes(raw, field)) {
			return nil, errInvalidVideoReceipt
		}
		if len(sources) > 0 {
			break
		}
	}
	return sources, nil
}

// ParseVideoTaskReceipt reads only known protocol fields. Source locations live
// for this request only; they are never JSON fields or persisted metadata.
func ParseVideoTaskReceipt(task *VideoTask, endpoint GrokMediaEndpoint, raw []byte) (*VideoTaskReceipt, error) {
	taskID := strings.TrimPrefix(strings.TrimPrefix(task.TaskID, "seedance:"), "minimax-h3:")
	if _, err := videoReceiptTaskID(raw, taskID); err != nil {
		return nil, err
	}
	r := &VideoTaskReceipt{Status: videoReceiptStatus(raw), Outputs: []VideoTaskOutput{}}
	if r.Status != "completed" {
		return r, nil
	}
	for _, field := range []string{"video.duration", "duration", "seconds", "data.duration", "data.seconds", "data.video.duration"} {
		v := gjson.GetBytes(raw, field)
		if value := v.Float(); v.Exists() && value > 0 && value <= 86400 {
			r.DurationSeconds = &value
			break
		}
	}
	// Billed seconds (e.g. Wan reference input + output) are NOT video duration.
	for _, field := range []string{"size", "resolution", "video.resolution"} {
		if value := VideoTaskResolution(gjson.GetBytes(raw, field).Str); value != "" {
			r.Resolution = &value
			break
		}
	}
	sources, err := videoReceiptSources(raw, taskID)
	if err != nil {
		return nil, err
	}
	for i, source := range sources {
		u := source.url
		query := u.Query()
		for key := range query {
			lower := strings.ToLower(key)
			if strings.HasPrefix(lower, "x-amz-") || strings.HasPrefix(lower, "x-goog-") {
				query.Del(key)
				continue
			}
			switch lower {
			case "sig", "signature", "token", "expires", "policy", "key-pair-id":
				query.Del(key)
			}
		}
		identity := fmt.Sprintf("%s:%d:%s:%s:%s", task.ID, i, u.Hostname(), u.EscapedPath(), query.Encode())
		sum := sha256.Sum256([]byte(identity))
		r.Outputs = append(r.Outputs, VideoTaskOutput{ID: hex.EncodeToString(sum[:12]), Availability: "unverified", SourceURL: source.raw, ContentProxy: source.proxy})
	}
	if len(r.Outputs) > 0 {
		count := len(r.Outputs)
		r.OutputCount = &count
	} else if endpoint == GrokMediaEndpointVideoStatus || endpoint == MiniMaxH3EndpointStatus {
		// An advertised content endpoint is only a candidate, not a proven file.
		r.Outputs = append(r.Outputs, VideoTaskOutput{ID: "content", Availability: "unverified", ContentProxy: true})
	}
	return r, nil
}
