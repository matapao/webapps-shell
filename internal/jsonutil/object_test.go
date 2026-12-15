package jsonutil

import (
	"encoding/json"
	"testing"
)

func TestObjectContracts(t *testing.T) {
	var body struct {
		Keep bool           `json:"keep"`
		Args map[string]any `json:"args"`
	}
	for _, input := range []string{``, `null`, `[1]`, `{} {}`, `{"keep":`,
		`{"keep":false,"Keep":true}`, `{"args":{"id":1,"\u0069d":2}}`} {
		if DecodeObject([]byte(input), &body) == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, input := range []string{`{"keep":null}`, `{"other":false}`} {
		if DecodeCommand([]byte(input), &body) == nil || DecodeObject([]byte(input), &body) != nil {
			t.Errorf("command boundary lost for %q", input)
		}
	}
	if DecodeObject([]byte(`{"Keep":true}`), &body, "keep") == nil {
		t.Error("accepted a case variant of an exact name")
	}
	data := []byte(`{"keep":true,"args":{"id":9007199254740993,"ID":null}}`)
	if err := DecodeCommand(data, &body); err != nil || !body.Keep || len(body.Args) != 2 || body.Args["id"] != json.Number("9007199254740993") {
		t.Fatal("nested data changed", err)
	}
}
