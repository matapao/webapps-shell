package gates

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/matapao/webapps-shell/internal/jsonutil"
)

// DecodeArguments keeps numbers exact from the caller through approval and
// dispatch. MCP permits omitted arguments. A supplied value must be one object.
func DecodeArguments(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var args map[string]any
	if !raw.IsValid() || jsonutil.Decode(raw, &args) != nil || args == nil {
		return nil, errors.New("tool arguments must be one JSON object")
	}
	return args, nil
}

// A missing limit or offset uses the tool's default. Reject lossy conversions.
func integerArg(args map[string]any, key string, fallback int) (int, bool) {
	value, present := args[key]
	if !present {
		return fallback, true
	}
	n, ok := value.(json.Number)
	v, err := strconv.Atoi(n.String())
	return v, ok && err == nil
}
