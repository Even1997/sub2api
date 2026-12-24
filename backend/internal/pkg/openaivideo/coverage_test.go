package openaivideo

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func coverageBlocks(audio bool) string {
	text := func(s string) string { return fmt.Sprintf("{\"type\":\"text\",\"text\":%q}", s) }
	const image = `{"type":"image","mimeType":"image/jpeg","data":"QQ=="}`
	blocks := []string{text("{\"frame_count\":2,\"window_seconds\":[0,6],\"next_cursor\":null}"), text("Frame at 0.064046224 seconds."), image, text("Frame at 1.000000000 seconds."), image}
	if audio {
		blocks = append(blocks, text("Audio [0.000s, 0.500s]"), testAudioBlock("audio/wav", base64.StdEncoding.EncodeToString(pcmTestClip(12000))))
	}
	return strings.Join(blocks, ",")
}

func TestVideoReadCoverageOptIn(t *testing.T) {
	for _, audio := range []bool{false, true} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("audio%t_coverage%t", audio, on), func(t *testing.T) {
				tr := audioMCPTransport(t, coverageBlocks(audio))
				store := NewStore()
				lease := store.NewWorkingLease()
				defer lease.ReleaseAll()
				ctx := WithWorkingLease(WithFile(t.Context(), "file-control", []byte("control")), lease)
				ctx = WithReadCoverage(WithAudio(ctx, audio), on)
				n := 0
				body, err := runVideoFixture(ctx, []byte(requestBody), newRemote(tr), func(in []byte) ([]byte, error) {
					n++
					if n == 1 {
						return []byte(callBody), nil
					}
					if strings.Contains(string(in), "0.064046224") != on {
						t.Fatal("frame time not passed through as expected")
					}
					return []byte(answerBody), nil
				})
				if err != nil {
					t.Fatal(err)
				}
				r := ojson.ParseBytes(body)
				if n != 2 || strings.Contains(string(body), "base64") || strings.Contains(string(body), "sediment://") || r.Get("usage.total_tokens").Int() != 118 {
					t.Fatal("wrong replay or billing")
				}
				if !on {
					if r.Get("output.1.type").String() != "message" || r.Get("output.0.sub2api_video_backend").Exists() {
						t.Fatal("legacy shape changed")
					}
					return
				}
				if r.Get("output.0.sub2api_video_backend").String() != "codex_mcp" || r.Get("output.1.type").String() != "video_read_call_output" || r.Get("output.1.call_id").String() != r.Get("output.0.call_id").String() || r.Get("output.1.output.frames.0.timestamp_seconds").Float() != 0.064046224 || r.Get("output.1.output.frames.#").Int() != 2 || r.Get("output.1.output.audio").Exists() != audio || r.Get("output.2.type").String() != "message" {
					t.Fatal(string(body))
				}
				if audio && (r.Get("output.1.output.audio.end_seconds").Float() != 0.5 || !r.Get("output.1.output.audio.start_seconds").Exists()) {
					t.Fatal("missing clip times")
				}
				lease.ReleaseAll()
				if store.WorkingUsed() != 0 {
					t.Fatal("leaked work reservation")
				}
			})
		}
	}
}

func TestVideoReadCoverageRejectsAmbiguousMetadata(t *testing.T) {
	raw := coverageBlocks(true)
	check := func(t *testing.T, raw string, duration float64) {
		t.Helper()
		v := readTimings(ojson.Parse("["+raw+"]"), 0, 6, 2, true)
		if v.matches(2, duration) {
			t.Fatal("ambiguous coverage claimed")
		}
	}
	for _, pair := range [][2]string{
		{"Frame at", "fake Frame at"}, {"0.064046224", "-0.25"},
		{"0.064046224", "1.9"}, {"1.000000000", "6.000000000"},
		{"1.000000000", "0.064046224"}, {"1.000000000", "NaN"},
		{"0.500s", "0.000s"}, {"0.000s", "0.100s"}, {"Audio [", "Audio: "},
		{"[0,6]", "[0,7]"}, {"[0,6]", "[null,6]"}, {"null", "1"}, {"frame_count", "unverified"},
	} {
		t.Run(pair[0]+pair[1], func(t *testing.T) { check(t, strings.Replace(raw, pair[0], pair[1], 1), 0.5) })
	}
	check(t, raw, 0.42)
	check(t, raw+","+imageBlocks(1), 0.5)
}

func TestVideoReadCoverageMissingLabelsRetainsUnknown(t *testing.T) {
	ctx := WithReadCoverage(WithFile(t.Context(), "file-control", []byte("control")), true)
	n := 0
	out, err := runVideoFixture(ctx, []byte(requestBody), newRemote(audioMCPTransport(t, imageBlocks(2))), func(_ []byte) ([]byte, error) {
		n++
		if n == 1 {
			return []byte(callBody), nil
		}
		return []byte(answerBody), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := ojson.ParseBytes(out)
	if r.Get("output.0.sub2api_coverage").String() != "unknown" || r.Get("output.1.type").String() != "message" || strings.Contains(string(out), "timestamp_seconds") {
		t.Fatal("fabricated timing or altered answer when the tool omitted frame labels")
	}
}

func TestVideoReadUnknownToolIsRequestScoped(t *testing.T) {
	tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
		return response(200, "application/json", "{\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32001,\"message\":\"Unknown tool: video_understanding.video_view private-details\"}}")
	})}
	_, err := newRemote(tr).View(t.Context(), "sediment://file_abc", 0, 6, 1)
	normalized := VideoFailure(t.Context(), err)
	if !errors.Is(normalized, ErrVideoToolUnavailable) || !IsAccountNeutralError(normalized) || strings.Contains(normalized.Error(), "private-details") || ErrVideoToolUnavailable.StatusCode() != 422 {
		t.Fatalf("wrong classification: %v", normalized)
	}
}
