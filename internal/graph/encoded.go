package graph

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// A closed HTTP form names every field. Check the names before renaming
// them, including on edited approvals. An encoded string carries the bytes
// themselves. No file is opened on behalf of the caller.
func closedHTTPFields(schema, args map[string]any) bool {
	if schema["additionalProperties"] != false || schema["patternProperties"] != nil {
		return true
	}
	props, _ := schema["properties"].(map[string]any)
	for name := range requiredFields(schema) {
		if _, ok := args[name]; !ok {
			return false
		}
	}
	for name, value := range args {
		raw, declared := props[name]
		if !declared || raw == false {
			return false
		}
		field, _ := raw.(map[string]any)
		switch field["type"] {
		case "object":
			nested, ok := value.(map[string]any)
			if !ok || !closedHTTPFields(field, nested) {
				return false
			}
		case "string":
			text, ok := value.(string)
			if !ok || !httpText(field, text) {
				return false
			}
		}
	}
	return true
}

func httpText(field map[string]any, text string) bool {
	switch values := field["enum"].(type) {
	case []any:
		if !slices.Contains(values, any(text)) {
			return false
		}
	case []string:
		if !slices.Contains(values, text) {
			return false
		}
	}
	var enc *base64.Encoding
	switch field["contentEncoding"] {
	case "base64":
		enc = base64.StdEncoding
	case "base64url":
		enc = base64.RawURLEncoding
		if strings.HasSuffix(text, "=") {
			enc = base64.URLEncoding
		}
	default:
		return true
	}
	// Base64 is ASCII. DecodeString otherwise silently skips line breaks.
	if strings.ContainsAny(text, "\r\n") {
		return false
	}
	for _, key := range []string{"minLength", "maxLength"} {
		if v, ok := field[key]; ok {
			n, err := strconv.Atoi(fmt.Sprint(v))
			if err != nil || key == "minLength" && len(text) < n || key == "maxLength" && len(text) > n {
				return false
			}
		}
	}
	_, err := enc.Strict().DecodeString(text)
	return err == nil
}
