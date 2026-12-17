package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/matapao/webapps-shell/internal/jsonutil"
	"github.com/matapao/webapps-shell/internal/textutil"
)

// ValidateAddress is the common policy for service endpoints, including
// discovery. Local HTTP is useful for services on this computer.
func ValidateAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || (!strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback()))) {
		return errors.New("use an HTTPS service address (or HTTP on this computer) without credentials or a fragment")
	}
	return nil
}

func sameOrigin(base, address string) bool {
	if ValidateAddress(address) != nil {
		return false
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	v, _ := url.Parse(address)
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return u.Scheme == v.Scheme && strings.EqualFold(u.Hostname(), v.Hostname()) && port(u) == port(v)
}

// DisplayEndpoint is a service address as it is shown: its origin alone, as a
// configured one can contain a key anywhere after the host.
func DisplayEndpoint(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "[redacted]"
	}
	base := u.Scheme + "://" + u.Host
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		base += "/…"
	}
	return base
}

var (
	privateField = regexp.MustCompile(`(?i)(?:authorization|password|passwd|secret|token|api[_-]?key|private[_-]?key|cookie|credential)`)
	privateText  = regexp.MustCompile(`(?i)(?:sk-[a-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*|ghp_[a-z0-9]{30,}|xox[abp]-[a-z0-9-]{10,}|bearer\s+[^\s",]+|(?:password|passwd|api[_-]?key|secret|token|authorization)"?\s*[:=]\s*"?(?:(?:bearer|basic)\s+)?[^\s",]+)`)
	addressText  = regexp.MustCompile(`https?://[^\s"'<>)]+`)
)

// Redact returns a display copy of JSON data. Keep the original solely for
// transport. The caller must still keep known secrets out of free-form text.
func Redact(v any) any { return copyValue(v, true) }

func copyValue(v any, hide bool) any {
	switch x := v.(type) {
	case map[string]any:
		if x == nil {
			return nil
		}
		m := make(map[string]any, len(x))
		for k, elem := range x {
			if hide && privateField.MatchString(k) {
				m[k] = "[redacted]"
			} else {
				m[k] = copyValue(elem, hide)
			}
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = copyValue(elem, hide)
		}
		return out
	case string:
		if hide {
			return textutil.RedactBasic(privateText.ReplaceAllString(addressText.ReplaceAllStringFunc(x, DisplayEndpoint), "[redacted]"))
		}
	}
	return v
}

func digest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ConfigDigest includes the kind-specific JSON, independent of its formatting.
func (c *Client) ConfigDigest() string {
	var cfg any
	_ = jsonutil.Decode(c.raw, &cfg)
	return digest([]any{cfg, c, c.Revision, c.Literal})
}
