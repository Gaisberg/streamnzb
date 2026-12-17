package certification

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Rating answers that gate content are read strictly: one JSON value, no field
// twice (however its name is cased, since a typed decode would match them all
// and keep the last), and well-formed Unicode. A reading that quietly takes the
// last of two ratings, or repairs a rating it cannot spell, can turn a
// restrictive answer into an unrated one. The TMDB and Kitsu clients judge the
// shape of their own answers on top of this.

// strictMaxDepth bounds the nesting ParseStrictJSON follows; every verified
// response is a few levels deep.
const strictMaxDepth = 16

// checkUnicode rejects text encoding/json would silently repair: bytes that are
// not UTF-8, and \u escapes of a surrogate that is not half of a pair. The
// decoder reads either as U+FFFD, which turns a rating it cannot spell into
// one nothing recognizes, so a restrictive label could read as an unknown one.
// A correctly encoded U+FFFD, literal or escaped, is text like any other.
func checkUnicode(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("not valid UTF-8")
	}
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case !inString:
			inString = c == '"'
		case c == '"':
			inString = false
		case c == '\\' && i+1 < len(data):
			i++
			if data[i] != 'u' {
				continue
			}
			r, ok := hex4(data, i+1)
			if !ok {
				return errors.New(`bad \u escape`)
			}
			i += 4
			switch {
			case r >= 0xDC00 && r <= 0xDFFF:
				return errors.New("unpaired low surrogate")
			case r >= 0xD800 && r <= 0xDBFF:
				low, ok := rune(0), i+2 < len(data) && data[i+1] == '\\' && data[i+2] == 'u'
				if ok {
					low, ok = hex4(data, i+3)
				}
				if !ok || low < 0xDC00 || low > 0xDFFF {
					return errors.New("unpaired high surrogate")
				}
				i += 6
			}
		}
	}
	return nil
}

// hex4 reads the four hex digits at data[at:].
func hex4(data []byte, at int) (rune, bool) {
	if at+4 > len(data) {
		return 0, false
	}
	var r rune
	for _, c := range data[at : at+4] {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// ParseStrictJSON reads data as exactly one JSON value into maps, slices, strings,
// float64s, bools and nil, rejecting duplicate object keys and text that is
// not well-formed Unicode (checkUnicode).
func ParseStrictJSON(data []byte) (any, error) {
	if err := checkUnicode(data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	v, err := strictValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON value")
	}
	return v, nil
}

func strictValue(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth >= strictMaxDepth {
		return nil, errors.New("nested too deeply")
	}
	if delim == '{' {
		obj := map[string]any{}
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyTok.(string)
			folded := foldKey(key)
			if seen[folded] {
				return nil, fmt.Errorf("field %q appears twice", key)
			}
			seen[folded] = true
			if obj[key], err = strictValue(dec, depth+1); err != nil {
				return nil, err
			}
		}
		_, err := dec.Token()
		return obj, err
	}
	list := []any{}
	for dec.More() {
		v, err := strictValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	_, err = dec.Token()
	return list, err
}

// foldKey is key under simple case folding, the equivalence encoding/json
// matches field names by, so two keys it would read as one field collide.
func foldKey(key string) string {
	var b strings.Builder
	for _, r := range key {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		b.WriteRune(least)
	}
	return b.String()
}
