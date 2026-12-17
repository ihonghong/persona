package codexclaims

import (
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Keep is how long a runtime's claims stand once its last connection left.
const Keep = time.Minute

// MaxClaims bounds what one hello claims; MaxText bounds each home and endpoint.
const (
	MaxClaims = 16
	MaxText   = 4096
)

// Claim is one entry of runtime.hello's codex_claims: a Codex home, an
// app-server endpoint, or both, which then name only the instance that has both.
type Claim = claim

type claim struct {
	Home     string `json:"home,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

// Clean returns the entries that name something, trimmed, each once, at most
// MaxClaims; nil when none does.
func Clean(in []Claim) []Claim {
	var out []Claim
	for _, c := range in {
		c.Home, c.Endpoint = strings.TrimSpace(c.Home), strings.TrimSpace(c.Endpoint)
		if c.Home == "" && c.Endpoint == "" || len(c.Home) > MaxText || len(c.Endpoint) > MaxText || slices.Contains(out, c) {
			continue
		}
		if len(out) == MaxClaims {
			break
		}
		out = append(out, c)
	}
	return out
}

// CanonicalEndpoint normalizes a claim endpoint: unix sockets are expanded
// against base and resolved by realPath; ws endpoints must be a bare IP host and
// port. An empty string means the endpoint cannot name a local instance.
func CanonicalEndpoint(endpoint, base string, realPath func(string) string) string {
	if rest, ok := strings.CutPrefix(endpoint, "unix://"); ok {
		p := proto.ExpandHome(rest, base)
		if !filepath.IsAbs(p) {
			return ""
		}
		return "unix://" + realPath(filepath.Clean(p))
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "ws" || u.Port() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return ""
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil {
		return ""
	}
	return "ws://" + net.JoinHostPort(ip.String(), u.Port())
}
