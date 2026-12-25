// Package scope tells which hosts the owner works on, and spaces the requests
// sent to each. Both are optional, and neither judges a request.
package scope

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"golang.org/x/net/idna"
)

// A Scope is two lists of hosts: exact names, or "*.example.com" for the
// subdomains of a name. The zero value has every host in scope.
type Scope struct {
	Allowed  []string `json:"allowed"`
	Excluded []string `json:"excluded"`
}

// New checks the patterns and writes them in one form.
func New(allowed, excluded []string) (Scope, error) {
	a, err := normalize(allowed)
	if err != nil {
		return Scope{}, err
	}
	e, err := normalize(excluded)
	return Scope{Allowed: a, Excluded: e}, err
}

func normalize(patterns []string) ([]string, error) {
	all := []string{}
	for _, p := range patterns {
		name, wildcard := strings.CutPrefix(strings.TrimSpace(p), "*.")
		host := Host(name)
		_, notAddress := netip.ParseAddr(host)
		switch {
		case host == "" || strings.ContainsAny(host, "*/ @?#") || notAddress != nil && strings.Contains(host, ":"):
			return nil, fmt.Errorf(`%q is not a host: give a name such as "lab.test", an address, or "*.lab.test" for its subdomains, without scheme, port or path`, p)
		case wildcard && notAddress == nil:
			return nil, fmt.Errorf("%q: an address has no subdomain", p)
		case wildcard:
			host = "*." + host
		}
		if !slices.Contains(all, host) {
			all = append(all, host)
		}
	}
	return all, nil
}

// Host writes a host in the form used to compare: lower case, in Punycode,
// without a trailing dot, and an address in its usual form.
func Host(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Unmap().String()
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ascii, err := idna.Punycode.ToASCII(host); err == nil {
		host = strings.ToLower(ascii)
	}
	return host
}

// Empty reports whether no list was given.
func (s Scope) Empty() bool { return len(s.Allowed) == 0 && len(s.Excluded) == 0 }

// Contains reports whether a connection to host is in scope.
func (s Scope) Contains(host string) bool {
	host = Host(host)
	return (len(s.Allowed) == 0 || matches(s.Allowed, host)) && !matches(s.Excluded, host)
}

// Match reports whether host is what a pattern of [New] describes.
func Match(pattern, host string) bool { return matches([]string{pattern}, Host(host)) }

func matches(patterns []string, host string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		if parent, wildcard := strings.CutPrefix(p, "*"); wildcard {
			return strings.HasSuffix(host, parent) && len(host) > len(parent)
		}
		return host == p
	})
}

// Refusal says why a host is out of scope.
func (s Scope) Refusal(host string) string {
	var lists []string
	if len(s.Allowed) > 0 {
		lists = append(lists, "allowed: "+strings.Join(s.Allowed, ", "))
	}
	if len(s.Excluded) > 0 {
		lists = append(lists, "excluded: "+strings.Join(s.Excluded, ", "))
	}
	return fmt.Sprintf("host %q is outside the scope of Voight (%s)", Host(host), strings.Join(lists, "; "))
}
