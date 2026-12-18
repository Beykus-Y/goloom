package goloom

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

var deniedIPs = func() []netip.Prefix {
	raw := []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"}
	out := make([]netip.Prefix, 0, len(raw))
	for _, p := range raw {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()
var globalV6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalV6.Contains(ip) {
		return false
	}
	for _, p := range deniedIPs {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

var errNonPublic = errors.New("Non-public destination denied")

// Reject the whole answer before dialing a literal IP. A second DNS lookup
// by the transport would allow a hostname to change its answer in between.
func checkDestination(ips []netip.Addr) error {
	if len(ips) == 0 {
		return errors.New("DNS lookup failed")
	}
	for _, ip := range ips {
		if !publicIP(ip) || ip.Zone() != "" {
			return errNonPublic
		}
	}
	return nil
}

func newPublicClient() *http.Client {
	t := &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConns: 16, MaxIdleConnsPerHost: 2, MaxConnsPerHost: 8, IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 6 * time.Second, ResponseHeaderTimeout: 15 * time.Second, DisableCompression: true}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, p, e := net.SplitHostPort(addr)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("DNS lookup failed")
		}
		if e := checkDestination(ips); e != nil {
			return nil, e
		}
		d := net.Dialer{Timeout: 4 * time.Second, KeepAlive: 25 * time.Second}
		for _, ip := range ips {
			c, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), p))
			if e == nil {
				return c, nil
			}
		}
		return nil, fmt.Errorf("Provider connection failed")
	}
	return &http.Client{Transport: t, Timeout: 65 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
