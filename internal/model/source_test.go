package model

import (
	"math/rand/v2"
	"net/netip"
	"strings"
	"testing"
)

func place(client, proxy string) (p Place) {
	if client != "" {
		p.Client = netip.MustParseAddr(client)
	}
	if proxy != "" {
		p.Proxy = netip.MustParseAddr(proxy)
	}
	return p
}

func TestSource(t *testing.T) {
	for text, c := range map[string]struct{ in, out []Place }{
		"10.1.2.3": {
			[]Place{place("10.1.2.3", "")},
			[]Place{place("10.1.2.2", ""), place("10.1.2.4", ""), place("10.1.2.3", "10.0.0.1"), place("", ""), place("", "10.1.2.3"), place("::a01:203", "")},
		},
		"10.1.0.0/16": {
			[]Place{place("10.1.0.0", ""), place("10.1.255.255", "")},
			[]Place{place("10.0.255.255", ""), place("10.2.0.0", ""), place("2001:db8::1", "")},
		},
		"10.1.2.17-10.1.3.4": {
			[]Place{place("10.1.2.17", ""), place("10.1.2.200", ""), place("10.1.3.4", "")},
			[]Place{place("10.1.2.16", ""), place("10.1.3.5", "")},
		},
		" 10.1.2.17 - 10.1.2.18 ": {[]Place{place("10.1.2.18", "")}, []Place{place("10.1.2.19", "")}},
		"2001:db8:5::/64": {
			[]Place{place("2001:db8:5::", ""), place("2001:db8:5:0:ffff:ffff:ffff:ffff", "")},
			[]Place{place("2001:db8:5:1::", ""), place("2001:db8:4:ffff:ffff:ffff:ffff:ffff", ""), place("32.1.13.184", "")},
		},
		"2001:db8::1-2001:db8::a": {[]Place{place("2001:db8::a", "")}, []Place{place("2001:db8::b", "")}},
		"::1":                     {[]Place{place("::1", "")}, []Place{place("127.0.0.1", ""), place("0.0.0.1", "")}},
		"::ffff:10.1.2.3":         {[]Place{place("10.1.2.3", "")}, []Place{place("10.1.2.4", "")}},
		"::ffff:10.1.0.0/112":     {[]Place{place("10.1.255.255", "")}, []Place{place("10.2.0.0", "")}},
		"0.0.0.0/1":               {[]Place{place("127.255.255.255", "")}, []Place{place("128.0.0.0", "")}},
		"10.1.2.3 via 10.0.0.1": {
			[]Place{place("10.1.2.3", "10.0.0.1")},
			[]Place{place("10.1.2.3", ""), place("10.0.0.1", ""), place("10.1.2.3", "10.0.0.2"), place("10.1.2.4", "10.0.0.1"), place("", "10.0.0.1"), place("10.0.0.1", "10.1.2.3")},
		},
		"2001:db8::/64 via 10.0.0.0/30": {[]Place{place("2001:db8::9", "10.0.0.3")}, []Place{place("2001:db8::9", "10.0.0.4")}},
	} {
		s, err := ParseSource(text)
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		for _, p := range c.in {
			if !s.Has(p) {
				t.Errorf("%q does not have %s", text, p)
			}
		}
		for _, p := range c.out {
			if s.Has(p) {
				t.Errorf("%q has %s", text, p)
			}
		}
	}
}

func TestSourceRefused(t *testing.T) {
	for text, want := range map[string]string{
		"": "not an address", "farm.example": "names are not looked up", "10.1.2": "not an address", "10.1.2.3/33": "not a network", "x/8": "not a network",
		"10.1.2.3/24": "did you mean 10.1.2.0/24", "10.1.2.9-10.1.2.3": "ends before", "10.1.2.3-::1": "one kind", "10.1.2.3-": "not an address",
		"0.0.0.0/0": "every address", "::/0": "every address", "0.0.0.0-255.255.255.255": "every address", "::ffff:0:0/96": "every address", "fe80::1%eth0": "zone",
		"10.1.2.3 via ": "not an address", "10.1.2.3 via 0.0.0.0/0": "every address", "10.1.2.3 via 10.0.0.1 via 10.0.0.2": "more than one proxy", "via 10.0.0.1": "not an address", "10.1.2.3 10.1.2.4": "not an address",
	} {
		if _, err := ParseSource(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
}

// A network has what the library says is in it.
func TestNetworks(t *testing.T) {
	for range 20000 {
		b := make([]byte, 4+12*rand.IntN(2))
		for i := range b {
			b[i] = byte(rand.Uint32())
		}
		ip, _ := netip.AddrFromSlice(b)
		p, err := ip.Prefix(1 + rand.IntN(ip.BitLen()))
		if err != nil {
			t.Fatal(err)
		}
		s, err := ParseSource(p.String())
		if err != nil {
			t.Fatal(err)
		}
		b[rand.IntN(len(b))] ^= 1 << rand.IntN(8)
		near, _ := netip.AddrFromSlice(b)
		if near.Is4In6() {
			continue
		}
		if !s.Has(Place{Client: ip}) || s.Has(Place{Client: near}) != p.Contains(near) {
			t.Fatalf("%s: has %s: %v, has %s: %v", p, ip, s.Has(Place{Client: ip}), near, s.Has(Place{Client: near}))
		}
	}
}

func TestPlaceIsASource(t *testing.T) {
	for _, p := range []Place{place("10.1.2.3", ""), place("2001:db8::1", "10.0.0.1")} {
		if s, err := ParseSource(p.String()); err != nil || !s.Has(p) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if got := place("", "10.0.0.1").String(); got != "unknown via 10.0.0.1" {
		t.Error(got)
	}
}
