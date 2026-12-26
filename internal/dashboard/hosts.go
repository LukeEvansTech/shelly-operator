package dashboard

import (
	"net"
	"slices"
	"strings"
)

// ParseHosts splits a comma-separated list of host names and drops empty
// entries.
func ParseHosts(list string) []string {
	var hosts []string
	for h := range strings.SplitSeq(list, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// hostAllowed reports whether the dashboard answers a request with this Host
// header. An empty list turns the check off; otherwise loopback and the
// listed names pass.
func hostAllowed(host string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	host = hostName(host)
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return slices.ContainsFunc(allowed, func(a string) bool { return hostName(a) == host })
}

// hostName reduces a Host header or a list entry to the bare name: lower
// case, without port, IPv6 brackets or trailing dot.
func hostName(s string) string {
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	return strings.ToLower(strings.TrimSuffix(s, "."))
}
