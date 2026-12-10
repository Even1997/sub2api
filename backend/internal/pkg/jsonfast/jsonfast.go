package jsonfast

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"math/bits"
	"sort"
	"sync"
	"unicode/utf8"
	"unsafe"
)

// Span represents a [Start, End) byte range within a JSON slice.
type Span struct {
	Start int
	End   int
}

// stringStopTable marks bytes that require special handling while scanning a
// JSON string: control chars (< 0x20), '"' (0x22), and '\\' (0x5c).
var stringStopTable = func() [256]uint8 {
	var t [256]uint8
	for i := 0; i < 0x20; i++ {
		t[i] = 1 // invalid control character
	}
	t['"'] = 2
	t['\\'] = 3
	return t
}()

var hexDigitTable = func() [256]int8 {
	var t [256]int8
	for i := range t {
		t[i] = -1
	}
	for c := byte('0'); c <= '9'; c++ {
		t[c] = int8(c - '0')
	}
	for c := byte('a'); c <= 'f'; c++ {
		t[c] = int8(c-'a') + 10
	}
	for c := byte('A'); c <= 'F'; c++ {
		t[c] = int8(c-'A') + 10
	}
	return t
}()

func isASCIIIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

var unicodeEscapeNeedle = []byte(`\u`)

// HasASCIIIdentUnicodeEscape reports whether data contains any JSON \uXXXX
// escape that decodes to an ASCII identifier character ([A-Za-z0-9_]) or any
// malformed/truncated \u sequence.
//
// Common escapes such as \u003c ('<'), \u003e ('>'), \u0026 ('&'), control
// chars (\u0000-\u001f), punctuation, and non-ASCII text (\u4e2d, \u2014) return
// false, avoiding false-positive full-body rescans on large JSON payloads while
// remaining sound for ASCII JSON keys and enum values (e.g. "agent_message",
// "input_image", "codex_app", "codex_tui", "id", "call_id", "client_metadata").
func HasASCIIIdentUnicodeEscape(data []byte) bool {
	i := 0
	n := len(data)
	for i < n {
		idx := bytes.Index(data[i:], unicodeEscapeNeedle)
		if idx < 0 {
			return false
		}
		pos := i + idx
		if pos+6 > n {
			// Truncated \u escape: fail closed so strict parser handles it.
			return true
		}
		h0 := hexDigitTable[data[pos+2]]
		h1 := hexDigitTable[data[pos+3]]
		h2 := hexDigitTable[data[pos+4]]
		h3 := hexDigitTable[data[pos+5]]
		if (h0 | h1 | h2 | h3) < 0 {
			// Invalid hex escape: fail closed so strict parser handles it.
			return true
		}
		if h0 == 0 && h1 == 0 {
			decoded := byte((h2 << 4) | h3)
			if isASCIIIdentByte(decoded) {
				return true
			}
		}
		i = pos + 6
	}
	return false
}

// HasUniqueKeys reports whether data is a single syntactically valid RFC 8259
// JSON value with nesting depth <= maxDepth and no duplicate keys in any JSON
// object. If maxDepth <= 0, 10000 is used.
//
// Compared to encoding/json.(*Decoder).Token, it avoids boxing tokens and
// unescaping/allocating string values while preserving exact duplicate-key
// detection (including escaped keys such as "\u0061" vs "a" and UTF-16
// surrogate pairs).
func HasUniqueKeys(data []byte, maxDepth int) bool {
	if maxDepth <= 0 {
		maxDepth = 10000
	}
	s := scanner{data: data, maxDepth: maxDepth}
	if !s.validateUniqueValue(0) {
		return false
	}
	s.skipWS()
	return s.pos == len(data)
}

// Valid reports whether data is a single syntactically valid RFC 8259 JSON
// value with nesting depth <= 10000, with zero heap allocations.
func Valid(data []byte) bool {
	s := scanner{data: data, maxDepth: 10000}
	if !s.skipValue(0) {
		return false
	}
	s.skipWS()
	return s.pos == len(data)
}

type scanner struct {
	data     []byte
	pos      int
	maxDepth int
}

func (s *scanner) skipWS() {
	d := s.data
	p := s.pos
	n := len(d)
	for p < n {
		switch d[p] {
		case ' ', '\t', '\n', '\r':
			p++
		default:
			s.pos = p
			return
		}
	}
	s.pos = p
}

const (
	swarLo8   = 0x0101010101010101
	swarHi8   = 0x8080808080808080
	swarCtrl8 = 0x2020202020202020
	swarQuot8 = 0x2222222222222222
	swarBsl8  = 0x5c5c5c5c5c5c5c5c
)

func (s *scanner) skipString() bool {
	d := s.data
	n := len(d)
	p := s.pos
	if p >= n || d[p] != '"' {
		return false
	}
	p++
	for {
		for p+8 <= n {
			w := binary.LittleEndian.Uint64(d[p : p+8])
			q := w ^ swarQuot8
			e := w ^ swarBsl8
			mask := (((w - swarCtrl8) &^ w) | ((q - swarLo8) &^ q) | ((e - swarLo8) &^ e)) & swarHi8
			if mask == 0 {
				p += 8
				continue
			}
			p += bits.TrailingZeros64(mask) >> 3
			goto handleStop
		}
		for p < n {
			if stringStopTable[d[p]] != 0 {
				goto handleStop
			}
			p++
		}
		return false
	handleStop:
		st := stringStopTable[d[p]]
		if st == 2 { // '"'
			s.pos = p + 1
			return true
		}
		if st == 1 { // control char < 0x20
			return false
		}
		// st == 3: '\\'
		p++
		if p >= n {
			return false
		}
		switch d[p] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			p++
		case 'u':
			if p+4 >= n {
				return false
			}
			if (hexDigitTable[d[p+1]] | hexDigitTable[d[p+2]] | hexDigitTable[d[p+3]] | hexDigitTable[d[p+4]]) < 0 {
				return false
			}
			p += 5
		default:
			return false
		}
	}
}

// scanKey scans a JSON object key starting at '"'. It returns the inner raw
// slice (without quotes), the full raw slice (with quotes), whether it needs
// JSON unescaping/UTF-8 normalization, and validity.
func (s *scanner) scanKey() (inner, quoted []byte, needsDecode bool, ok bool) {
	d := s.data
	n := len(d)
	start := s.pos
	if start >= n || d[start] != '"' {
		return nil, nil, false, false
	}
	p := start + 1
	for p < n {
		c := d[p]
		if c >= 0x80 {
			needsDecode = true
			p++
			continue
		}
		st := stringStopTable[c]
		if st == 0 {
			p++
			continue
		}
		if st == 2 { // '"'
			s.pos = p + 1
			return d[start+1 : p], d[start : p+1], needsDecode, true
		}
		if st == 1 {
			return nil, nil, false, false
		}
		// st == 3: '\\'
		needsDecode = true
		p++
		if p >= n {
			return nil, nil, false, false
		}
		switch d[p] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			p++
		case 'u':
			if p+4 >= n {
				return nil, nil, false, false
			}
			if (hexDigitTable[d[p+1]] | hexDigitTable[d[p+2]] | hexDigitTable[d[p+3]] | hexDigitTable[d[p+4]]) < 0 {
				return nil, nil, false, false
			}
			p += 5
		default:
			return nil, nil, false, false
		}
	}
	return nil, nil, false, false
}

func (s *scanner) skipNumber() bool {
	d := s.data
	n := len(d)
	p := s.pos
	if p >= n {
		return false
	}
	if d[p] == '-' {
		p++
		if p >= n {
			return false
		}
	}
	if d[p] == '0' {
		p++
		if p < n && d[p] >= '0' && d[p] <= '9' {
			return false
		}
	} else if d[p] >= '1' && d[p] <= '9' {
		p++
		for p < n && d[p] >= '0' && d[p] <= '9' {
			p++
		}
	} else {
		return false
	}
	if p < n && d[p] == '.' {
		p++
		fracStart := p
		for p < n && d[p] >= '0' && d[p] <= '9' {
			p++
		}
		if p == fracStart {
			return false
		}
	}
	if p < n && (d[p] == 'e' || d[p] == 'E') {
		p++
		if p < n && (d[p] == '+' || d[p] == '-') {
			p++
		}
		expStart := p
		for p < n && d[p] >= '0' && d[p] <= '9' {
			p++
		}
		if p == expStart {
			return false
		}
	}
	s.pos = p
	return true
}

func (s *scanner) skipLiteral(lit string) bool {
	if s.pos+len(lit) > len(s.data) {
		return false
	}
	for i := 0; i < len(lit); i++ {
		if s.data[s.pos+i] != lit[i] {
			return false
		}
	}
	s.pos += len(lit)
	return true
}

func (s *scanner) validateUniqueValue(depth int) bool {
	if depth > s.maxDepth {
		return false
	}
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	switch s.data[s.pos] {
	case '{':
		return s.validateUniqueObject(depth)
	case '[':
		return s.validateUniqueArray(depth)
	case '"':
		return s.skipString()
	case 't':
		return s.skipLiteral("true")
	case 'f':
		return s.skipLiteral("false")
	case 'n':
		return s.skipLiteral("null")
	default:
		return s.skipNumber()
	}
}

func (s *scanner) validateUniqueObject(depth int) bool {
	s.pos++ // '{'
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	if s.data[s.pos] == '}' {
		s.pos++
		return true
	}

	var stackKeys [8][]byte
	nStack := 0
	var keyMap map[string]struct{}

	for {
		s.skipWS()
		inner, quoted, needsDecode, ok := s.scanKey()
		if !ok {
			return false
		}
		keyBytes := inner
		if needsDecode {
			var decoded string
			if err := json.Unmarshal(quoted, &decoded); err != nil {
				return false
			}
			keyBytes = []byte(decoded)
		}
		if keyMap == nil {
			for i := 0; i < nStack; i++ {
				if bytes.Equal(stackKeys[i], keyBytes) {
					return false
				}
			}
			if nStack < len(stackKeys) {
				stackKeys[nStack] = keyBytes
				nStack++
			} else {
				keyMap = make(map[string]struct{}, 16)
				for i := 0; i < nStack; i++ {
					keyMap[string(stackKeys[i])] = struct{}{}
				}
				keyMap[string(keyBytes)] = struct{}{}
			}
		} else {
			if _, exists := keyMap[string(keyBytes)]; exists {
				return false
			}
			keyMap[string(keyBytes)] = struct{}{}
		}

		s.skipWS()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return false
		}
		s.pos++

		if !s.validateUniqueValue(depth + 1) {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return false
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return true
		default:
			return false
		}
	}
}

func (s *scanner) validateUniqueArray(depth int) bool {
	s.pos++ // '['
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	if s.data[s.pos] == ']' {
		s.pos++
		return true
	}
	for {
		if !s.validateUniqueValue(depth + 1) {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return false
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return true
		default:
			return false
		}
	}
}

func (s *scanner) skipValue(depth int) bool {
	if depth > s.maxDepth {
		return false
	}
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	switch s.data[s.pos] {
	case '{':
		s.pos++
		s.skipWS()
		if s.pos >= len(s.data) {
			return false
		}
		if s.data[s.pos] == '}' {
			s.pos++
			return true
		}
		for {
			s.skipWS()
			if !s.skipString() {
				return false
			}
			s.skipWS()
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return false
			}
			s.pos++
			if !s.skipValue(depth + 1) {
				return false
			}
			s.skipWS()
			if s.pos >= len(s.data) {
				return false
			}
			switch s.data[s.pos] {
			case ',':
				s.pos++
			case '}':
				s.pos++
				return true
			default:
				return false
			}
		}
	case '[':
		s.pos++
		s.skipWS()
		if s.pos >= len(s.data) {
			return false
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return true
		}
		for {
			if !s.skipValue(depth + 1) {
				return false
			}
			s.skipWS()
			if s.pos >= len(s.data) {
				return false
			}
			switch s.data[s.pos] {
			case ',':
				s.pos++
			case ']':
				s.pos++
				return true
			default:
				return false
			}
		}
	case '"':
		return s.skipString()
	case 't':
		return s.skipLiteral("true")
	case 'f':
		return s.skipLiteral("false")
	case 'n':
		return s.skipLiteral("null")
	default:
		return s.skipNumber()
	}
}

// ScanObjectFields iterates direct key/value members of a JSON object in a
// single zero-allocation pass. key is the unescaped ASCII bytes when
// keyNeedsDecode is false; otherwise quotedKey holds the quoted JSON string.
// Returning false from visit stops iteration early (and ScanObjectFields still
// returns true).
func ScanObjectFields(data []byte, visit func(key, quotedKey []byte, keyNeedsDecode bool, valStart, valEnd int) bool) bool {
	_, ok := ScanObjectFieldsFrom(data, 0, visit)
	return ok
}

// ScanObjectFieldsFrom iterates direct key/value members of a JSON object
// beginning at data[pos] (after whitespace). If iteration completes through
// '}', it returns (endPos, true) where endPos is the byte index immediately
// after '}'. If visit returns false early, it returns (0, true).
func ScanObjectFieldsFrom(data []byte, pos int, visit func(key, quotedKey []byte, keyNeedsDecode bool, valStart, valEnd int) bool) (int, bool) {
	s := scanner{data: data, pos: pos, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '{' {
		return 0, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return 0, false
	}
	if data[s.pos] == '}' {
		return s.pos + 1, true
	}
	for {
		s.skipWS()
		inner, quoted, needsDecode, ok := s.scanKey()
		if !ok {
			return 0, false
		}
		s.skipWS()
		if s.pos >= len(data) || data[s.pos] != ':' {
			return 0, false
		}
		s.pos++
		s.skipWS()
		valStart := s.pos
		if !s.skipValue(1) {
			return 0, false
		}
		valEnd := s.pos
		if !visit(inner, quoted, needsDecode, valStart, valEnd) {
			return 0, true
		}
		s.skipWS()
		if s.pos >= len(data) {
			return 0, false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case '}':
			return s.pos + 1, true
		default:
			return 0, false
		}
	}
}

// ScanValidObjectFields validates that data is a single RFC 8259 JSON object
// (with no trailing non-whitespace bytes) while visiting each direct member in
// one zero-allocation pass. If visit returns false early, iteration stops and
// returns (stopped=true, valid=false) so callers know validation did not finish.
func ScanValidObjectFields(data []byte, visit func(key, quotedKey []byte, keyNeedsDecode bool, valStart, valEnd int) bool) (stopped bool, valid bool) {
	endPos, ok := ScanObjectFieldsFrom(data, 0, func(key, quotedKey []byte, keyNeedsDecode bool, valStart, valEnd int) bool {
		if !visit(key, quotedKey, keyNeedsDecode, valStart, valEnd) {
			stopped = true
			return false
		}
		return true
	})
	if stopped {
		return true, false
	}
	if !ok {
		return false, false
	}
	s := scanner{data: data, pos: endPos}
	s.skipWS()
	return false, s.pos == len(data)
}

// StreamArrayItemsFrom iterates elements of a JSON array starting at data[pos]
// and invokes visit at the start of each element before skipping it.
//   - If visit returns cont=false, scanning stops immediately and returns (0, true).
//   - If visit returns nextPos > itemStart, the scanner resumes at nextPos.
//   - If visit returns nextPos <= 0, the scanner skips the element automatically.
func StreamArrayItemsFrom(data []byte, pos int, visit func(itemStart int) (nextPos int, cont bool)) (int, bool) {
	s := scanner{data: data, pos: pos, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '[' {
		return 0, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return 0, false
	}
	if data[s.pos] == ']' {
		return s.pos + 1, true
	}
	for {
		s.skipWS()
		itemStart := s.pos
		nextPos, cont := visit(itemStart)
		if !cont {
			return 0, true
		}
		if nextPos > itemStart {
			if nextPos > len(data) {
				return 0, false
			}
			s.pos = nextPos
		} else {
			if !s.skipValue(1) {
				return 0, false
			}
		}
		s.skipWS()
		if s.pos >= len(data) {
			return 0, false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case ']':
			return s.pos + 1, true
		default:
			return 0, false
		}
	}
}

// ForEachArrayItem iterates elements of a JSON array starting at '[' in data
// with zero heap allocations. Returning false from visit stops immediately
// without scanning the remainder of the array, and ForEachArrayItem returns
// true.
func ForEachArrayItem(data []byte, visit func(start, end int) bool) bool {
	_, ok := ForEachArrayItemFrom(data, 0, visit)
	return ok
}

// ForEachArrayItemFrom iterates elements of a JSON array beginning at data[pos]
// (after whitespace). If visit returns false, iteration stops immediately and
// (0, true) is returned. If iteration completes normally, (endPos, true) is
// returned where endPos is the byte index immediately after ']'.
func ForEachArrayItemFrom(data []byte, pos int, visit func(start, end int) bool) (int, bool) {
	s := scanner{data: data, pos: pos, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '[' {
		return 0, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return 0, false
	}
	if data[s.pos] == ']' {
		return s.pos + 1, true
	}
	for {
		s.skipWS()
		start := s.pos
		if !s.skipValue(1) {
			return 0, false
		}
		if !visit(start, s.pos) {
			return 0, true
		}
		s.skipWS()
		if s.pos >= len(data) {
			return 0, false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case ']':
			return s.pos + 1, true
		default:
			return 0, false
		}
	}
}

// StreamObjectFields iterates direct members of a JSON object and invokes visit
// at the start of each member value (before skipping it).
//   - If visit returns cont=false, scanning stops immediately and returns true.
//   - If visit returns nextPos > valStart, the scanner resumes at nextPos.
//   - If visit returns nextPos <= 0, the scanner skips the value automatically.
func StreamObjectFields(data []byte, visit func(key, quotedKey []byte, keyNeedsDecode bool, valStart int) (nextPos int, cont bool)) bool {
	s := scanner{data: data, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '{' {
		return false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return false
	}
	if data[s.pos] == '}' {
		return true
	}
	for {
		s.skipWS()
		inner, quoted, needsDecode, ok := s.scanKey()
		if !ok {
			return false
		}
		s.skipWS()
		if s.pos >= len(data) || data[s.pos] != ':' {
			return false
		}
		s.pos++
		s.skipWS()
		valStart := s.pos
		nextPos, cont := visit(inner, quoted, needsDecode, valStart)
		if !cont {
			return true
		}
		if nextPos > valStart {
			if nextPos > len(data) {
				return false
			}
			s.pos = nextPos
		} else {
			if !s.skipValue(1) {
				return false
			}
		}
		s.skipWS()
		if s.pos >= len(data) {
			return false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case '}':
			return true
		default:
			return false
		}
	}
}

// SkipValueAt skips a single JSON value beginning at data[pos] and returns the
// byte offset immediately after the value.
func SkipValueAt(data []byte, pos int) (int, bool) {
	s := scanner{data: data, pos: pos, maxDepth: 10000}
	if !s.skipValue(0) {
		return 0, false
	}
	return s.pos, true
}

// ScanArraySpans scans a JSON array in a single zero-allocation pass and
// returns the [Start, End) byte span of each element inside data.
func ScanArraySpans(data []byte) ([]Span, bool) {
	s := scanner{data: data, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '[' {
		return nil, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return nil, false
	}
	if data[s.pos] == ']' {
		return nil, true
	}
	spans := make([]Span, 0, 16)
	for {
		s.skipWS()
		start := s.pos
		if !s.skipValue(1) {
			return nil, false
		}
		spans = append(spans, Span{Start: start, End: s.pos})
		s.skipWS()
		if s.pos >= len(data) {
			return nil, false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case ']':
			return spans, true
		default:
			return nil, false
		}
	}
}

// KeyEquals checks whether a scanned key equals want, handling JSON escapes
// only when keyNeedsDecode is true.
func KeyEquals(key, quotedKey []byte, keyNeedsDecode bool, want string) bool {
	if !keyNeedsDecode {
		return len(key) == len(want) && string(key) == want
	}
	var decoded string
	if err := json.Unmarshal(quotedKey, &decoded); err != nil {
		return false
	}
	return decoded == want
}

// DecodeStringValue decodes a pre-validated raw JSON string slice (including
// surrounding quotes, such as a span returned by Scan*/Stream*). When there
// are no escapes it returns the string without invoking encoding/json.
func DecodeStringValue(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner), true
	}
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return "", false
	}
	return decoded, true
}

// StringValueView returns the decoded content of a pre-validated raw JSON
// string slice (including quotes, such as a span returned by Scan*/Stream*).
// When unescaped it aliases raw via unsafe.String with zero allocations;
// callers must not retain the string past raw's lifetime or mutate raw while
// the string is in use.
func StringValueView(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if len(inner) == 0 {
			return "", true
		}
		return unsafe.String(unsafe.SliceData(inner), len(inner)), true
	}
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return "", false
	}
	return decoded, true
}

// StreamValidObjectFields validates that data is a single RFC 8259 JSON object
// (with no trailing non-whitespace bytes) while streaming each direct member.
//   - If visit returns cont=false early, iteration stops and returns (stopped=true, valid=false).
//   - If visit returns nextPos > valStart, the scanner resumes at nextPos.
//   - If visit returns nextPos <= 0, the scanner skips the value automatically.
func StreamValidObjectFields(data []byte, visit func(key, quotedKey []byte, keyNeedsDecode bool, valStart int) (nextPos int, cont bool)) (stopped bool, valid bool) {
	s := scanner{data: data, maxDepth: 10000}
	s.skipWS()
	if s.pos >= len(data) || data[s.pos] != '{' {
		return false, false
	}
	s.pos++
	s.skipWS()
	if s.pos >= len(data) {
		return false, false
	}
	if data[s.pos] == '}' {
		s.pos++
		s.skipWS()
		return false, s.pos == len(data)
	}
	for {
		s.skipWS()
		inner, quoted, needsDecode, ok := s.scanKey()
		if !ok {
			return false, false
		}
		s.skipWS()
		if s.pos >= len(data) || data[s.pos] != ':' {
			return false, false
		}
		s.pos++
		s.skipWS()
		valStart := s.pos
		nextPos, cont := visit(inner, quoted, needsDecode, valStart)
		if !cont {
			return true, false
		}
		if nextPos > valStart {
			if nextPos > len(data) {
				return false, false
			}
			s.pos = nextPos
		} else {
			if !s.skipValue(1) {
				return false, false
			}
		}
		s.skipWS()
		if s.pos >= len(data) {
			return false, false
		}
		switch data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			s.skipWS()
			return false, s.pos == len(data)
		default:
			return false, false
		}
	}
}

var canonicalHashPool = sync.Pool{
	New: func() any {
		return sha256.New()
	},
}

type canonicalObjectField struct {
	key    string
	order  int
	digest [sha256.Size]byte
}

// CanonicalSHA256 computes a canonical SHA-256 digest of a single RFC 8259 JSON
// value in one linear pass without decoding the payload into Go maps/slices.
// Object key ordering and insignificant whitespace are ignored, duplicate object
// keys keep the last occurrence (matching encoding/json into map[string]any),
// JSON string escapes are normalized to UTF-8, and array order and exact numeric
// tokens (UseNumber semantics) are preserved.
func CanonicalSHA256(data []byte) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	s := scanner{data: data, maxDepth: 10000}
	h := canonicalHashPool.Get().(hash.Hash)
	defer canonicalHashPool.Put(h)
	h.Reset()
	if !s.hashCanonicalValue(h, 0) {
		return zero, false
	}
	s.skipWS()
	if s.pos != len(data) {
		return zero, false
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out, true
}

func writeCanonicalTaggedBytes(h hash.Hash, tag byte, payload []byte) {
	var hdr [9]byte
	hdr[0] = tag
	binary.LittleEndian.PutUint64(hdr[1:], uint64(len(payload)))
	_, _ = h.Write(hdr[:])
	if len(payload) > 0 {
		_, _ = h.Write(payload)
	}
}

func (s *scanner) hashCanonicalValue(h hash.Hash, depth int) bool {
	if depth > s.maxDepth {
		return false
	}
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	switch s.data[s.pos] {
	case '{':
		digest, ok := s.hashCanonicalObject(depth)
		if !ok {
			return false
		}
		var tagged [1 + sha256.Size]byte
		tagged[0] = 'O'
		copy(tagged[1:], digest[:])
		_, _ = h.Write(tagged[:])
		return true
	case '[':
		return s.hashCanonicalArray(h, depth)
	case '"':
		start := s.pos
		if !s.skipString() {
			return false
		}
		raw := s.data[start:s.pos]
		inner := raw[1 : len(raw)-1]
		if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
			writeCanonicalTaggedBytes(h, 'S', inner)
			return true
		}
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return false
		}
		var payload []byte
		if len(decoded) > 0 {
			payload = unsafe.Slice(unsafe.StringData(decoded), len(decoded))
		}
		writeCanonicalTaggedBytes(h, 'S', payload)
		return true
	case 't':
		if !s.skipLiteral("true") {
			return false
		}
		_, _ = h.Write([]byte{'T'})
		return true
	case 'f':
		if !s.skipLiteral("false") {
			return false
		}
		_, _ = h.Write([]byte{'F'})
		return true
	case 'n':
		if !s.skipLiteral("null") {
			return false
		}
		_, _ = h.Write([]byte{'N'})
		return true
	default:
		start := s.pos
		if !s.skipNumber() {
			return false
		}
		writeCanonicalTaggedBytes(h, '#', s.data[start:s.pos])
		return true
	}
}

func (s *scanner) hashCanonicalArray(h hash.Hash, depth int) bool {
	if s.pos >= len(s.data) || s.data[s.pos] != '[' {
		return false
	}
	s.pos++
	_, _ = h.Write([]byte{'['})
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	if s.data[s.pos] == ']' {
		s.pos++
		_, _ = h.Write([]byte{']'})
		return true
	}
	for {
		if !s.hashCanonicalValue(h, depth+1) {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return false
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			_, _ = h.Write([]byte{']'})
			return true
		default:
			return false
		}
	}
}

func (s *scanner) hashCanonicalObject(depth int) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	if s.pos >= len(s.data) || s.data[s.pos] != '{' {
		return zero, false
	}
	s.pos++
	h := canonicalHashPool.Get().(hash.Hash)
	defer canonicalHashPool.Put(h)

	s.skipWS()
	if s.pos >= len(s.data) {
		return zero, false
	}
	if s.data[s.pos] == '}' {
		s.pos++
		h.Reset()
		_, _ = h.Write([]byte{'{', '}'})
		var out [sha256.Size]byte
		h.Sum(out[:0])
		return out, true
	}

	var stackFields [8]canonicalObjectField
	fields := stackFields[:0]
	for order := 0; ; order++ {
		s.skipWS()
		inner, quoted, needsDecode, ok := s.scanKey()
		if !ok {
			return zero, false
		}
		var key string
		if !needsDecode {
			if len(inner) > 0 {
				key = unsafe.String(unsafe.SliceData(inner), len(inner))
			}
		} else {
			if err := json.Unmarshal(quoted, &key); err != nil {
				return zero, false
			}
		}
		s.skipWS()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return zero, false
		}
		s.pos++
		h.Reset()
		if !s.hashCanonicalValue(h, depth+1) {
			return zero, false
		}
		var valDigest [sha256.Size]byte
		h.Sum(valDigest[:0])
		fields = append(fields, canonicalObjectField{
			key:    key,
			order:  order,
			digest: valDigest,
		})
		s.skipWS()
		if s.pos >= len(s.data) {
			return zero, false
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			goto done
		default:
			return zero, false
		}
	}

done:
	if len(fields) <= 32 {
		for i := 1; i < len(fields); i++ {
			cur := fields[i]
			j := i - 1
			for j >= 0 && (fields[j].key > cur.key || (fields[j].key == cur.key && fields[j].order > cur.order)) {
				fields[j+1] = fields[j]
				j--
			}
			fields[j+1] = cur
		}
	} else {
		sort.Slice(fields, func(i, j int) bool {
			if fields[i].key != fields[j].key {
				return fields[i].key < fields[j].key
			}
			return fields[i].order < fields[j].order
		})
	}

	h.Reset()
	_, _ = h.Write([]byte{'{'})
	for i := range fields {
		// Duplicate keys keep the last occurrence to match map[string]any decoding.
		if i+1 < len(fields) && fields[i].key == fields[i+1].key {
			continue
		}
		var keyBytes []byte
		if len(fields[i].key) > 0 {
			keyBytes = unsafe.Slice(unsafe.StringData(fields[i].key), len(fields[i].key))
		}
		writeCanonicalTaggedBytes(h, 'K', keyBytes)
		_, _ = h.Write(fields[i].digest[:])
	}
	_, _ = h.Write([]byte{'}'})
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out, true
}

// StringValueEquals compares a pre-validated raw JSON string slice (including
// quotes, such as a span returned by Scan*/Stream*) against want without
// allocating when unescaped.
func StringValueEquals(raw []byte, want string) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return len(inner) == len(want) && string(inner) == want
	}
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return false
	}
	return decoded == want
}
