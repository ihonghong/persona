package httpauth

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestSelectPairViaAlignmentAndCaps(t *testing.T) {
	const (
		fpA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		fpB = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
		fpC = "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	)

	t.Run("via_fp aligns 1:1 across direct TLS and reverse-proxied members", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{
				"https://proxy-a.example.com:443", // domain off TLS port -> reverse proxy -> empty slot
				"https://[2001:db8::a1]:18662",    // direct TLS IPv6 -> fpA
				"https://203.0.113.10:18662",      // capped at 2 per member
			}, 18662, fpA),
			NewPairViaMember([]string{
				"https://direct-b.example.com:18662", // domain on TLS port -> direct TLS -> fpB
				"https://203.0.113.20:8443",          // IP literal on forwarded port -> direct TLS -> fpB
			}, 18662, fpB),
			NewPairViaMember([]string{"https://c.example.com:18662"}, 18662, fpC), // excluded by total cap 4
		}, 2, 4)

		wantVia := []string{
			"https://proxy-a.example.com:443",
			"https://[2001:db8::a1]:18662",
			"https://direct-b.example.com:18662",
			"https://203.0.113.20:8443",
		}
		wantViaFP := []string{"", fpA, fpB, fpB}
		if !slices.Equal(via, wantVia) {
			t.Fatalf("via = %v, want %v", via, wantVia)
		}
		if !slices.Equal(viaFP, wantViaFP) {
			t.Fatalf("via_fp = %v, want %v", viaFP, wantViaFP)
		}
	})

	t.Run("reverse-proxy-only and unpinned members omit via_fp", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443"}, 18662, fpA),
			NewPairViaMember([]string{"https://proxy2.example.com"}, 0, ""),
		}, 2, 4)

		wantVia := []string{"https://proxy.example.com:443", "https://proxy2.example.com"}
		if !slices.Equal(via, wantVia) {
			t.Fatalf("via = %v, want %v", via, wantVia)
		}
		if viaFP != nil {
			t.Fatalf("via_fp = %v, want nil", viaFP)
		}
	})

	t.Run("duplicate URL across members does not consume cap or misalign pins", func(t *testing.T) {
		via, viaFP := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://shared.example.com:18662"}, 18662, fpA),
			NewPairViaMember([]string{"https://shared.example.com:18662", "https://b.example.com:18662"}, 18662, fpB),
		}, 2, 4)

		wantVia := []string{"https://shared.example.com:18662", "https://b.example.com:18662"}
		wantViaFP := []string{fpA, fpB}
		if !slices.Equal(via, wantVia) || !slices.Equal(viaFP, wantViaFP) {
			t.Fatalf("via=%v via_fp=%v, want %v / %v", via, viaFP, wantVia, wantViaFP)
		}
	})

	t.Run("missing tlsPort never pins public hostnames but still pins IP literals", func(t *testing.T) {
		// Public hostname only with tlsPort <= 0 and stale fp -> via_fp omitted entirely.
		viaHost, viaFPHost := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443"}, 0, fpA),
		}, 2, 4)
		if !slices.Equal(viaHost, []string{"https://proxy.example.com:443"}) || viaFPHost != nil {
			t.Fatalf("hostname with tlsPort=0: via=%v via_fp=%v, want proxy URL / nil", viaHost, viaFPHost)
		}

		// Mixed public hostname + IP literal with tlsPort=0 and fpA -> empty slot for hostname, fpA for IP literal.
		viaMixed, viaFPMixed := SelectPairVia([]PairViaMember{
			NewPairViaMember([]string{"https://proxy.example.com:443", "https://[2001:db8::a1]:18662"}, 0, fpA),
		}, 2, 4)
		wantVia := []string{"https://proxy.example.com:443", "https://[2001:db8::a1]:18662"}
		wantViaFP := []string{"", fpA}
		if !slices.Equal(viaMixed, wantVia) || !slices.Equal(viaFPMixed, wantViaFP) {
			t.Fatalf("mixed with tlsPort=0: via=%v via_fp=%v, want %v / %v", viaMixed, viaFPMixed, wantVia, wantViaFP)
		}
	})

	t.Run("empty members omit both via and via_fp", func(t *testing.T) {
		via, viaFP := SelectPairVia(nil, 2, 4)
		if via != nil || viaFP != nil {
			t.Fatalf("expected nil/nil, got %v / %v", via, viaFP)
		}
	})
}

func TestLinkEntriesKeepTheOrderAndThePins(t *testing.T) {
	got := LinkEntries([]string{"https://a.example.com", "https://203.0.113.7:18662"}, []string{"", "pin"})
	if want := []linkwire.Entry{{URL: "https://a.example.com"}, {URL: "https://203.0.113.7:18662", FP: "pin"}}; !slices.Equal(got, want) {
		t.Fatalf("entries %+v, want %+v", got, want)
	}
	if got := LinkEntries([]string{"https://a.example.com"}, nil); len(got) != 1 || got[0].FP != "" {
		t.Fatalf("no pins: %+v", got)
	}
	if got := LinkEntries(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("none is an empty list: %#v", got)
	}
}
