package adblock

import (
	"strings"

	"golang.org/x/net/publicsuffix"
)

// domains is a filter's list of sites: hostnames (each with its
// subdomains), or entities like "google.*" (that name under any public
// suffix), and the ones it's not for (~).
type domains struct {
	include, exclude []string
}

// parseDomains reads a list separated by sep; ok is false for an empty list
// or one with regular expressions, which this package doesn't read.
func parseDomains(value, sep string) (*domains, bool) {
	d := &domains{}
	for part := range strings.SplitSeq(value, sep) {
		part = strings.ToLower(strings.TrimSpace(part))
		negated := strings.HasPrefix(part, "~")
		part = strings.TrimPrefix(part, "~")
		if part == "" || strings.HasPrefix(part, "/") {
			return nil, false
		}
		if negated {
			d.exclude = append(d.exclude, part)
		} else {
			d.include = append(d.include, part)
		}
	}
	return d, true
}

// merge is both lists in one; either may be nil.
func (d *domains) merge(o *domains) *domains {
	if d == nil {
		return o
	}
	return &domains{include: append(d.include, o.include...), exclude: append(d.exclude, o.exclude...)}
}

// matches tells whether the list is for host, whose entity name (host
// without its public suffix) is entityHost.
func (d *domains) matches(host, entityHost string) bool {
	if len(d.include) > 0 && !anyDomain(d.include, host, entityHost) {
		return false
	}
	return !anyDomain(d.exclude, host, entityHost)
}

func anyDomain(list []string, host, entityHost string) bool {
	for _, d := range list {
		if name, ok := strings.CutSuffix(d, ".*"); ok {
			if underDomain(entityHost, name) {
				return true
			}
		} else if underDomain(host, d) {
			return true
		}
	}
	return false
}

// underDomain tells whether host is domain or one of its subdomains.
func underDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, domain) && host[len(host)-len(domain)-1] == '.'
}

// site is the registrable domain of host ("news.example.co.uk" is
// "example.co.uk"), which first and third parties are told apart by.
func site(host string) string {
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host
}

// entityHost is host without its public suffix.
func entityHost(host string) string {
	suffix, _ := publicsuffix.PublicSuffix(host)
	if name, ok := strings.CutSuffix(host, "."+suffix); ok {
		return name
	}
	return host
}

// domainKeys are the keys site-specific filters for host are indexed
// under: host and its parent domains, and its entity names ("www.google.*",
// "google.*").
func domainKeys(host string) []string {
	var keys []string
	for h := host; h != ""; {
		keys = append(keys, h)
		_, rest, ok := strings.Cut(h, ".")
		if !ok {
			break
		}
		h = rest
	}
	if e := entityHost(host); e != host {
		for h := e; h != ""; {
			keys = append(keys, h+".*")
			_, rest, ok := strings.Cut(h, ".")
			if !ok {
				break
			}
			h = rest
		}
	}
	return keys
}
