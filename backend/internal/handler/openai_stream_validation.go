package handler

import (
	"unsafe"

	"github.com/tidwall/gjson"
)

const invalidStreamFieldTypeMessage = "invalid stream field type"

// rawJSONView returns a zero-copy gjson view over body. Callers must not
// retain string views derived from the returned Result past mutations to body.
func rawJSONView(body []byte) gjson.Result {
	if len(body) == 0 {
		return gjson.Result{}
	}
	return gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
}

func parseOpenAICompatibleStream(body []byte) (bool, bool) {
	streamResult := rawJSONView(body).Get("stream")
	if streamResult.Exists() && streamResult.Type != gjson.True && streamResult.Type != gjson.False {
		return false, false
	}
	return streamResult.Bool(), true
}
