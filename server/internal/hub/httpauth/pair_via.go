package httpauth

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/linkwire"
)

var sharedCarrierPrefix = netip.MustParsePrefix("100.64.0.0/10")

// PairViaMember describes one online mesh member eligible for app pairing `via` / `via_fp` selection.
type PairViaMember struct {
	endpoints []string
	tlsPort   int
	fp        string
}

// NewPairViaMember constructs a member descriptor for SelectPairVia.
func NewPairViaMember(endpoints []string, tlsPort int, fp string) PairViaMember {
	return PairViaMember{endpoints: endpoints, tlsPort: tlsPort, fp: fp}
}

type rankedVia struct {
	url  string
	rank int // 0: domain name, 1: public IPv6, 2: public IPv4
}

// SelectPairVia selects public HTTPS `via` endpoints and aligned per-member SPKI `via_fp` pins from
// ordered mesh members, capping each member at perMember and the combined list at maxTotal.
// viaFP is omitted (nil) unless at least one selected endpoint carries a direct-TLS pin.
func SelectPairVia(members []PairViaMember, perMember, maxTotal int) (via []string, viaFP []string) {
	seen := map[string]bool{}
	hasPin := false
	for _, member := range members {
		memberFP := strings.TrimSpace(member.fp)
		added := 0
		for _, raw := range MemberViaCandidates(member.endpoints) {
			if seen[raw] {
				continue
			}
			seen[raw] = true
			pin := MemberViaPin(raw, member.tlsPort, memberFP)
			if pin != "" {
				hasPin = true
			}
			via = append(via, raw)
			viaFP = append(viaFP, pin)
			added++
			if len(via) >= maxTotal {
				if !hasPin {
					return via, nil
				}
				return via, viaFP
			}
			if added >= perMember {
				break
			}
		}
	}
	if !hasPin {
		return via, nil
	}
	return via, viaFP
}

// MemberViaCandidates filters and orders a single member's public HTTPS endpoints (domain, IPv6, IPv4).
func MemberViaCandidates(endpoints []string) []string {
	var cands []rankedVia
	seen := map[string]bool{}
	for _, raw := range endpoints {
		u, rank, ok := PublicHTTPSVia(raw)
		if !ok || seen[u] {
			continue
		}
		seen[u] = true
		cands = append(cands, rankedVia{url: u, rank: rank})
	}
	slices.SortStableFunc(cands, func(a, b rankedVia) int {
		return a.rank - b.rank
	})
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.url
	}
	return out
}

// PublicHTTPSVia validates and normalizes a member's mesh-record endpoint for app pairing `via`.
// Only public HTTPS endpoints are accepted; rank orders domain names (0), public IPv6 (1), then public IPv4 (2).
func PublicHTTPSVia(raw string) (string, int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", 0, false
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", 0, false
	}
	rawPort := u.Port()
	if rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, false
		}
	}
	host := strings.ToLower(u.Hostname())
	rank := 0
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.Zone() != "" || ip.IsPrivate() || sharedCarrierPrefix.Contains(ip) {
			return "", 0, false
		}
		host = ip.String()
		if ip.Is6() {
			rank = 1
		} else {
			rank = 2
		}
	} else {
		trimmed := strings.TrimSuffix(host, ".")
		if trimmed == "" || trimmed == "localhost" || !strings.Contains(trimmed, ".") ||
			strings.HasPrefix(trimmed, ".") || strings.Contains(trimmed, "..") ||
			strings.HasSuffix(trimmed, ".localhost") || strings.HasSuffix(trimmed, ".local") ||
			strings.HasSuffix(trimmed, ".home.arpa") || strings.HasSuffix(trimmed, ".internal") {
			return "", 0, false
		}
	}
	u.Scheme = "https"
	if rawPort != "" {
		u.Host = net.JoinHostPort(host, rawPort)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), rank, true
}

// MemberViaPin returns the member's SPKI pin for IP literals and hostnames on the member's direct TLS port,
// or "" when rawURL is a reverse-proxied public hostname (off tlsPort or when tlsPort <= 0, matching Android's
// HubPairingClient.systemTrustedOrigin, where system CA validation applies instead of member self-signed pinning).
func MemberViaPin(rawURL string, tlsPort int, fp string) string {
	fp = strings.TrimSpace(fp)
	if fp == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return fp
	}
	if tlsPort <= 0 {
		return ""
	}
	port := 443
	if rawPort := u.Port(); rawPort != "" {
		p, err := strconv.Atoi(rawPort)
		if err != nil {
			return ""
		}
		port = p
	}
	if port != tlsPort {
		return ""
	}
	return fp
}

// LinkEntries are SelectPairVia's via and viaFP as the entry hubs a hub tells Persona Link of (linkwire.Entry): the
// same members, in the same order, each with its pin or none.
func LinkEntries(via, viaFP []string) []linkwire.Entry {
	out := make([]linkwire.Entry, len(via))
	for i, u := range via {
		out[i].URL = u
		if i < len(viaFP) {
			out[i].FP = viaFP[i]
		}
	}
	return out
}
