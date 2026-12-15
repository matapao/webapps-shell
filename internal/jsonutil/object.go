// Package jsonutil reads JSON shared by the graph, approval gates and shell.
package jsonutil

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
	"unicode"
)

// DecodeObject reads one object. The named fields require canonical spelling.
func DecodeObject(raw []byte, dst any, exact ...string) error {
	return decodeObject(raw, dst, false, exact)
}

// DecodeCommand also rejects unknown and null command fields. A partial
// edit must never become approval of the original request.
func DecodeCommand(raw []byte, dst any) error { return decodeObject(raw, dst, true, nil) }

// jsontext rejects duplicate members, including those inside raw messages.
// Also reject two spellings of the same top-level field, since encoding/json
// matches struct fields without regard to case. Map keys below it stay exact.
func decodeObject(raw []byte, dst any, command bool, exact []string) error {
	d := jsontext.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return errors.New("expected a JSON object")
	}
	seen := map[string]bool{}
	for d.PeekKind() != '}' {
		tok, err := d.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String()
		key := strings.Map(foldRune, name)
		if seen[key] || command && d.PeekKind() == 'n' {
			return errors.New("ambiguous JSON field")
		}
		for _, want := range exact {
			if name != want && strings.EqualFold(name, want) {
				return errors.New("ambiguous JSON field")
			}
		}
		seen[key] = true
		if err := d.SkipValue(); err != nil {
			return err
		}
	}
	return decode(raw, dst, command)
}

// Decode reads one value without rounding large numeric identifiers.
func Decode(raw []byte, dst any) error { return decode(raw, dst, false) }

func decode(raw []byte, dst any, command bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if command {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected only one JSON value")
	}
	return nil
}

// Match strings.EqualFold, including non-ASCII aliases for ASCII letters.
func foldRune(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}
