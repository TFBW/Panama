package model

import (
	"fmt"
	"net/netip"
	"strings"
)

// Place is where a request came from: an address, and that of the proxy which
// passed it on, if there was one. The address is invalid if the proxy did not say.
type Place struct{ Client, Proxy netip.Addr }

// String has the form that ParseSource takes.
func (p Place) String() string {
	client := "unknown"
	if p.Client.IsValid() {
		client = p.Client.String()
	}
	if p.Proxy.IsValid() {
		return client + " via " + p.Proxy.String()
	}
	return client
}

// Source is a set of places: some addresses, either directly or through a proxy
// that has one of some others.
type Source struct {
	from, via addresses
	proxied   bool
}

type addresses struct{ first, last netip.Addr }

func (a addresses) has(ip netip.Addr) bool {
	// All IPv4 addresses come before all IPv6 ones, and an invalid one before
	// those, so there is no need to look at what kind it is.
	return a.first.Compare(ip) <= 0 && ip.Compare(a.last) <= 0
}

// Has reports whether a place is in the set. If it is only for what comes
// directly, nothing that came through a proxy is in it, and the other way round.
func (s Source) Has(p Place) bool {
	return s.proxied == p.Proxy.IsValid() && s.from.has(p.Client) && (!s.proxied || s.via.has(p.Proxy))
}

// ParseSource understands "10.1.2.3", "10.1.0.0/16", "10.1.2.3-10.1.2.40" and the
// same with IPv6 addresses, any of them followed by " via " and the same for a
// proxy.
func ParseSource(text string) (s Source, err error) {
	from, via, proxied := strings.Cut(text, " via ")
	s.proxied = proxied
	if s.from, err = parseAddresses(from); err != nil || !proxied {
		return s, err
	}
	if strings.Contains(via, " via ") {
		return s, fmt.Errorf("%q has more than one proxy, and Panama can only tell what the last one says", text)
	}
	s.via, err = parseAddresses(via)
	return s, err
}

func parseAddresses(text string) (a addresses, err error) {
	text = strings.TrimSpace(text)
	if strings.Contains(text, "%") {
		return a, fmt.Errorf("%q has a zone; leave out what begins with %%", text)
	}
	if strings.Contains(text, "/") {
		p, err := netip.ParsePrefix(text)
		if err != nil {
			return a, fmt.Errorf("%q is not a network, such as 10.1.0.0/16 or 2001:db8::/64", text)
		}
		if p != p.Masked() {
			return a, fmt.Errorf("%s has bits set beyond its length; did you mean %s?", p, p.Masked())
		}
		a = addresses{p.Addr(), last(p)}
	} else {
		first, second, both := strings.Cut(text, "-")
		if !both {
			second = first
		}
		for _, x := range []struct {
			text string
			to   *netip.Addr
		}{{first, &a.first}, {second, &a.last}} {
			if *x.to, err = netip.ParseAddr(strings.TrimSpace(x.text)); err != nil {
				return a, fmt.Errorf("%q is not an address, such as 10.1.2.3 or 2001:db8::1; names are not looked up", strings.TrimSpace(x.text))
			}
		}
	}
	// An IPv4 address can also be written as an IPv6 one.
	a = addresses{a.first.Unmap(), a.last.Unmap()}
	switch {
	case a.first.BitLen() != a.last.BitLen():
		return a, fmt.Errorf("%q goes from one kind of address to another", text)
	case a.last.Less(a.first):
		return a, fmt.Errorf("%q ends before it begins", text)
	case !a.first.Prev().IsValid() && !a.last.Next().IsValid():
		return a, fmt.Errorf("%q is every address there is", text)
	}
	return a, nil
}

// last returns the last address of a network.
func last(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}
