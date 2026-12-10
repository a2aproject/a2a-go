// Copyright 2026 The A2A Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package a2acrypto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/internal/utils"
)

// canonicalizeJSON returns the RFC 8785 (JCS) canonical form of an AgentCard's
// raw JSON, excluding the top-level signatures field.
func canonicalizeJSON(raw []byte) ([]byte, error) {
	if err := validateUnicode(raw); err != nil {
		return nil, err
	}
	var obj any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if err := utils.ExpectEOF(dec); err != nil {
		return nil, err
	}
	dropSignatures(obj)
	return jcsMarshal(obj)
}

// jcsMarshal serializes v as RFC 8785 canonical JSON. encoding/json cannot be
// used: it sorts keys by code point rather than UTF-16 code unit, escapes
// U+2028/U+2029, and formats numbers differently.
func jcsMarshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeJCS(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeJCS(w io.Writer, v any) error {
	switch val := v.(type) {
	case nil:
		_, err := w.Write([]byte("null"))
		return err
	case bool:
		if val {
			_, err := w.Write([]byte("true"))
			return err
		}
		_, err := w.Write([]byte("false"))
		return err
	case json.Number:
		s, err := canonicalNumber(val)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(s))
		return err
	case float64:
		s, err := canonicalFloat(val)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(s))
		return err
	case string:
		return writeJCSString(w, val)
	case map[string]any:
		return writeJCSObject(w, val)
	case []any:
		return writeJCSArray(w, val)
	default:
		return fmt.Errorf("unsupported JCS type: %T", v)
	}
}

func writeJCSObject(w io.Writer, obj map[string]any) error {
	if _, err := w.Write([]byte("{")); err != nil {
		return err
	}
	keys := sortedKeys(obj)
	for i, k := range keys {
		if i > 0 {
			if _, err := w.Write([]byte(",")); err != nil {
				return err
			}
		}
		if err := writeJCSString(w, k); err != nil {
			return err
		}
		if _, err := w.Write([]byte(":")); err != nil {
			return err
		}
		if err := writeJCS(w, obj[k]); err != nil {
			return err
		}
	}
	if _, err := w.Write([]byte("}")); err != nil {
		return err
	}
	return nil
}

func writeJCSArray(w io.Writer, arr []any) error {
	if _, err := w.Write([]byte("[")); err != nil {
		return err
	}
	for i, v := range arr {
		if i > 0 {
			if _, err := w.Write([]byte(",")); err != nil {
				return err
			}
		}
		if err := writeJCS(w, v); err != nil {
			return err
		}
	}
	if _, err := w.Write([]byte("]")); err != nil {
		return err
	}
	return nil
}

// writeJCSString writes s as a JSON string with RFC 8785 escaping: only ", \,
// and control characters (U+0000–U+001F) are escaped; &, <, >, U+2028 and
// U+2029 stay literal.
func writeJCSString(w io.Writer, s string) error {
	if _, err := w.Write([]byte("\"")); err != nil {
		return err
	}
	for _, r := range s {
		switch r {
		case '"':
			if _, err := w.Write([]byte("\\\"")); err != nil {
				return err
			}
		case '\\':
			if _, err := w.Write([]byte("\\\\")); err != nil {
				return err
			}
		case '\b':
			if _, err := w.Write([]byte("\\b")); err != nil {
				return err
			}
		case '\f':
			if _, err := w.Write([]byte("\\f")); err != nil {
				return err
			}
		case '\n':
			if _, err := w.Write([]byte("\\n")); err != nil {
				return err
			}
		case '\r':
			if _, err := w.Write([]byte("\\r")); err != nil {
				return err
			}
		case '	':
			if _, err := w.Write([]byte("\\t")); err != nil {
				return err
			}
		default:
			if r < 0x0020 {
				if _, err := fmt.Fprintf(w, "\\u%04x", r); err != nil {
					return err
				}
			} else {
				// Literal bytes; unlike encoding/json this keeps U+2028/U+2029 unescaped.
				if _, err := w.Write([]byte(string(r))); err != nil {
					return err
				}
			}
		}
	}
	if _, err := w.Write([]byte("\"")); err != nil {
		return err
	}
	return nil
}

// sortedKeys returns object keys sorted by UTF-16 code unit order (RFC 8785 §3.2.3).
func sortedKeys(obj map[string]any) []string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return utf16Compare(keys[i], keys[j]) < 0
	})
	return keys
}

func utf16Compare(a, b string) int {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	n := min(len(ua), len(ub))
	for i := range n {
		if ua[i] < ub[i] {
			return -1
		}
		if ua[i] > ub[i] {
			return 1
		}
	}
	if len(ua) < len(ub) {
		return -1
	}
	if len(ua) > len(ub) {
		return 1
	}
	return 0
}

// canonicalNumber formats a json.Number per RFC 8785 §3.2.2.3, serializing from
// its binary64 value rather than the decimal token, which diverge for integers
// >= 2^53 (2^60 -> "1152921504606847000").
func canonicalNumber(n json.Number) (string, error) {
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil {
		// RFC 8785 3.2.2.3: numbers outside the IEEE 754 double range are
		// Infinity (or NaN), and both MUST end with an error. Returning the
		// token here would make any spelling of Infinity a valid signing input.
		var numErr *strconv.NumError
		if errors.As(err, &numErr) && numErr.Err == strconv.ErrRange {
			return "", fmt.Errorf("number %q is outside the binary64 range: RFC 8785 3.2.2.3 requires an error", string(n))
		}
		return "", fmt.Errorf("invalid JSON number %q: %w", string(n), err)
	}
	return canonicalFloat(f)
}

// canonicalFloat formats a float64 per RFC 8785 §3.2.2.2 (ECMAScript
// Number::toString): decimal for 1e-6 <= |x| < 1e21, exponential otherwise, and
// -0 as 0. strconv's 'g' format diverges in all three regions.
func canonicalFloat(f float64) (string, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "", fmt.Errorf("number %v is not representable in JCS: RFC 8785 3.2.2.3 requires an error", f)
	}
	if f == 0 {
		return "0", nil
	}
	if abs := math.Abs(f); abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	}
	return normalizeExponent(strconv.FormatFloat(f, 'e', -1, 64)), nil
}

// normalizeExponent strips leading zeros from the exponent ("1e-07" -> "1e-7"),
// matching the ECMAScript Number::toString exponent form.
func normalizeExponent(s string) string {
	i := strings.IndexByte(s, 'e')
	if i < 0 {
		return s
	}
	exp := s[i+1:]
	sign := ""
	if exp != "" && (exp[0] == '+' || exp[0] == '-') {
		sign, exp = exp[:1], exp[1:]
	}
	exp = strings.TrimLeft(exp, "0")
	if exp == "" {
		exp = "0"
	}
	return s[:i+1] + sign + exp
}

// dropSignatures removes the top-level signatures field, which A2A §8.4.1
// excludes from the signing payload.
func dropSignatures(v any) {
	if obj, ok := v.(map[string]any); ok {
		delete(obj, "signatures")
	}
}

// encoding/json replaces malformed Unicode with U+FFFD. Check raw bytes before
// decoding so signing and verification cannot silently change the input.
func validateUnicode(raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("invalid UTF-8 in JSON")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		next, err := unicodeEscapeEnd(raw, i)
		if err != nil {
			return err
		}
		i = next
	}
	return nil
}

func unicodeEscapeEnd(raw []byte, offset int) (int, error) {
	unit, ok := unicodeEscape(raw, offset)
	if !ok {
		return offset + 1, nil
	}
	if unit < 0xd800 || unit > 0xdfff {
		return offset + 5, nil
	}
	low, paired := unicodeEscape(raw, offset+6)
	if unit >= 0xdc00 || !paired || low < 0xdc00 || low > 0xdfff {
		return 0, fmt.Errorf("invalid Unicode surrogate escape at byte %d", offset)
	}
	return offset + 11, nil
}

func unicodeEscape(raw []byte, offset int) (uint16, bool) {
	if offset+6 > len(raw) {
		return 0, false
	}
	if raw[offset] != '\\' || raw[offset+1] != 'u' {
		return 0, false
	}
	unit, err := strconv.ParseUint(string(raw[offset+2:offset+6]), 16, 16)
	return uint16(unit), err == nil
}
