package openaivideo

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

type coverageEnabledKey struct{}
type viewCoverageKey struct{}

// WithReadCoverage enables timing-only, explicitly attributed compatibility
// records for the Codex bridge. It never changes native Files/Responses traffic.
func WithReadCoverage(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, coverageEnabledKey{}, on)
}

type frameTiming struct {
	Timestamp float64 `json:"timestamp_seconds"`
}

type audioTiming struct {
	Start float64 `json:"start_seconds"`
	End   float64 `json:"end_seconds"`
}

type readCoverage struct {
	Frames []frameTiming `json:"frames"`
	Audio  *audioTiming  `json:"audio,omitempty"`
}

var (
	frameLabel = regexp.MustCompile("(?i)^frame at ([0-9]{1,5}(?:[.][0-9]{1,9})?) seconds[.]$")
	audioLabel = regexp.MustCompile("(?i)^audio \\[([0-9]{1,5}(?:[.][0-9]{1,9})?)s, ([0-9]{1,5}(?:[.][0-9]{1,9})?)s\\]$")
)

// readTimings runs after media validation. Accept only the ordered provider
// header, label/image pairs and optional label/audio pair. Never parse model
// text, derive times from fps, echo a text block, or retain the MCP response.
func readTimings(content ojson.Result, start, end float64, frames int, audio bool) readCoverage {
	if frames < 1 || frames > maxFrames || !content.IsArray() {
		return readCoverage{}
	}
	want := 1 + 2*frames
	if audio {
		want += 2
	}
	var out readCoverage
	i := 0
	valid := true
	var label string
	content.ForEach(func(_, p ojson.Result) bool {
		idx := i
		i++
		kind := p.Get("type").String()
		switch {
		case idx >= want:
			valid = false
		case idx == 0:
			var h struct {
				Frames int             `json:"frame_count"`
				Window []*float64      `json:"window_seconds"`
				Next   json.RawMessage `json:"next_cursor"`
			}
			raw := p.Get("text")
			if kind != "text" || raw.Type != ojson.String || len(raw.Str) > 2048 || json.Unmarshal([]byte(raw.Str), &h) != nil ||
				h.Frames != frames || len(h.Window) != 2 || h.Window[0] == nil || h.Window[1] == nil ||
				math.Abs(*h.Window[0]-start) > 0.001 || *h.Window[1] <= start || *h.Window[1] > end+0.001 ||
				(len(h.Next) > 0 && string(h.Next) != "null" && string(h.Next) != "\"\"") {
				valid = false
				break
			}
			end = min(end, *h.Window[1])
			out.Frames = make([]frameTiming, 0, frames)
		case idx%2 == 1:
			raw := p.Get("text")
			if kind != "text" || raw.Type != ojson.String || len(raw.Str) > 96 {
				valid = false
				break
			}
			label = raw.Str
		case idx <= 2*frames:
			m := frameLabel.FindStringSubmatch(label)
			if kind != "image" || m == nil {
				valid = false
				break
			}
			ts, err := strconv.ParseFloat(m[1], 64)
			n := len(out.Frames)
			if err != nil || ts < start || ts >= end || (n > 0 && ts <= out.Frames[n-1].Timestamp) {
				valid = false
				break
			}
			out.Frames = append(out.Frames, frameTiming{ts})
		default:
			m := audioLabel.FindStringSubmatch(label)
			if kind != "audio" || m == nil || !audio {
				valid = false
				break
			}
			from, e1 := strconv.ParseFloat(m[1], 64)
			to, e2 := strconv.ParseFloat(m[2], 64)
			if e1 != nil || e2 != nil || math.Abs(from-start) > 0.001 || to <= from || to > end+0.001 {
				valid = false
				break
			}
			out.Audio = &audioTiming{Start: from, End: to}
		}
		return valid
	})
	if !valid || i != want || len(out.Frames) != frames || (out.Audio != nil) != audio {
		return readCoverage{}
	}
	return out
}

// Check the actual number of frames replayed and the validated PCM duration.
// Audio labels are rounded to milliseconds at the source.
func (c readCoverage) matches(frames int, duration float64) bool {
	if frames == 0 || len(c.Frames) != frames {
		return false
	}
	if c.Audio == nil {
		return duration == 0
	}
	return duration > 0 && math.Abs((c.Audio.End-c.Audio.Start)-duration) <= 0.002
}

func (c readCoverage) frameTimes() string {
	parts := make([]string, len(c.Frames))
	for i, f := range c.Frames {
		parts[i] = strconv.FormatFloat(f.Timestamp, 'f', -1, 64)
	}
	return strings.Join(parts, ", ")
}
