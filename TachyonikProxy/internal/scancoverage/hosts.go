// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Reading a scan target's host list and taking its excluded hosts out of it.
//
// A scanner names the hosts it scans as a list mixing single addresses, CIDR
// networks, address ranges — in full ("10.0.0.1-10.0.0.9", also with spaces
// around the dash as InsightVM writes it) or, as GMP allows, with only the last
// IPv4 octet ("10.0.0.1-9") — and hostnames. The coverage table wants one
// target per row, in as few forms as possible: an address, a CIDR network, a
// full range, or a hostname.

package scancoverage

import (
	"net/netip"
	"strconv"
	"strings"
)

// Spec is one entry of a host list: an address span, or a hostname.
type Spec struct {
	lo, hi netip.Addr // the span, for an address, network or range
	// prefix is the network the span was given as, when it was; a span cut
	// by an exclusion is written as a range instead.
	prefix netip.Prefix
	name   string // the hostname, lowercased, when not an address
}

func (h Spec) IsAddr() bool { return h.lo.IsValid() }

// String writes the spec in the table's forms.
func (h Spec) String() string {
	switch {
	case !h.IsAddr():
		return h.name
	case h.lo == h.hi:
		return h.lo.String()
	case h.prefix.IsValid() && h.prefix.Addr() == h.lo && lastAddr(h.prefix) == h.hi:
		return h.prefix.String()
	default:
		return h.lo.String() + "-" + h.hi.String()
	}
}

// ParseList splits a host list at commas and line breaks. Entries that are neither an address
// form nor a plausible hostname come back in invalid rather than being
// guessed at.
func ParseList(list string) (specs []Spec, invalid []string) {
	for _, raw := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if spec, ok := Parse(entry); ok {
			specs = append(specs, spec)
		} else {
			invalid = append(invalid, entry)
		}
	}
	return specs, invalid
}

func Parse(entry string) (Spec, bool) {
	if strings.Contains(entry, "/") {
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			return Spec{}, false
		}
		p = p.Masked()
		return Spec{lo: p.Addr(), hi: lastAddr(p), prefix: p}, true
	}
	if a, err := netip.ParseAddr(entry); err == nil {
		a = a.WithZone("")
		return Spec{lo: a, hi: a}, true
	}
	// A dash is a range only when what precedes it is an address — hostnames
	// contain dashes too.
	if i := strings.Index(entry, "-"); i > 0 {
		if lo, err := netip.ParseAddr(strings.TrimSpace(entry[:i])); err == nil {
			rest := strings.TrimSpace(entry[i+1:])
			hi, err := netip.ParseAddr(rest)
			if err != nil && lo.Is4() {
				// The short form: only the last octet of the end.
				if n, nerr := strconv.Atoi(rest); nerr == nil && n >= 0 && n <= 255 {
					b := lo.As4()
					b[3] = byte(n)
					hi, err = netip.AddrFrom4(b), nil
				}
			}
			if err != nil || hi.Is4() != lo.Is4() || hi.Less(lo) {
				return Spec{}, false
			}
			return Spec{lo: lo, hi: hi}, true
		}
	}
	if isHostname(entry) {
		return Spec{name: strings.ToLower(entry)}, true
	}
	return Spec{}, false
}

// isHostname accepts the characters a DNS name is made of. Anything else —
// a "|" above all, which would break the table — is refused.
func isHostname(s string) bool {
	if len(s) > 253 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return false
		}
	}
	return true
}

// lastAddr is the highest address of a network.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().As16()
	bits := p.Bits()
	if p.Addr().Is4() {
		bits += 96
	}
	for i := bits; i < 128; i++ {
		b[i/8] |= 1 << (7 - uint(i%8))
	}
	a := netip.AddrFrom16(b)
	if p.Addr().Is4() {
		a = a.Unmap()
	}
	return a
}

// Subtract takes the excluded hosts out of the included ones. An address span
// loses every excluded address in it and may fall apart into several; a
// hostname goes when the same name is excluded. Excluded hostnames cannot be
// taken out of an address span — which addresses they stand for is not known
// here — and are left alone.
func Subtract(include, exclude []Spec) []Spec {
	var out []Spec
	for _, inc := range include {
		if !inc.IsAddr() {
			excluded := false
			for _, ex := range exclude {
				if !ex.IsAddr() && ex.name == inc.name {
					excluded = true
					break
				}
			}
			if !excluded {
				out = append(out, inc)
			}
			continue
		}
		pieces := []Spec{inc}
		for _, ex := range exclude {
			if !ex.IsAddr() || ex.lo.Is4() != inc.lo.Is4() {
				continue
			}
			var next []Spec
			for _, p := range pieces {
				next = append(next, cut(p, ex.lo, ex.hi)...)
			}
			pieces = next
		}
		out = append(out, pieces...)
	}
	return out
}

// cut removes lo..hi from the span p.
func cut(p Spec, lo, hi netip.Addr) []Spec {
	if hi.Less(p.lo) || p.hi.Less(lo) {
		return []Spec{p}
	}
	var out []Spec
	if p.lo.Less(lo) {
		out = append(out, Spec{lo: p.lo, hi: lo.Prev()})
	}
	if hi.Less(p.hi) {
		out = append(out, Spec{lo: hi.Next(), hi: p.hi})
	}
	return out
}
