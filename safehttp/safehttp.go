// Package safehttp builds an http.Client suitable for fetching from
// untrusted hosts. The transport applies three defences in concert:
//
//  1. Dial-time IP gate. DNS is resolved once per dial; each resolved
//     address is checked against the block list (loopback, RFC1918,
//     CGNAT 100.64.0.0/10, link-local, multicast, unspecified, and IPv6
//     addresses that carry such an IPv4 address: NAT64, 6to4 and
//     IPv4-compatible) before
//     any TCP connect. The connection then dials the resolved IP
//     directly, so a rebind between check and connect cannot escape
//     the gate.
//
//     When the transport sends a request through a forward proxy (for
//     example from HTTP_PROXY or HTTPS_PROXY), the dial reaches the
//     forward proxy, so the destination is checked before the request
//     is handed over: it is resolved and every address must pass the
//     same gate. A name that cannot be resolved locally is passed to
//     the forward proxy, since some networks resolve public names only
//     there, unless it ends in a number (see CheckNumericHost).
//
//  2. Redirect cap. Go's default ignores chain length and re-trusts
//     each hop. CheckRedirect caps at 10 and re-validates every
//     redirect target.
//
//  3. Scheme gate on redirect. file://, gopher://, ftp://, data:// are
//     rejected — the only reason a registry would 30x to those is to
//     exfiltrate something.
//
// Threat model: a compromised registry, CDN, or maliciously-crafted
// URL that returns a 30x to http://localhost or an RFC1918 address
// should not be able to use this transport to probe internal services
// or exfiltrate local files. The gate is on every dial including
// redirect targets.
package safehttp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// MaxRedirects bounds the redirect chain length.
	MaxRedirects = 10

	defaultTimeout = 30 * time.Second
	dialTimeout    = 30 * time.Second
)

// Options configures a safehttp client. The zero value gives the
// production-strict gate; tests and explicit operator allowlists can
// opt parts of it off.
type Options struct {
	// AllowLoopback disables the loopback (127.0.0.0/8, ::1) check.
	// Only set for tests or explicit operator allowlists.
	AllowLoopback bool

	// AllowPrivate disables the RFC1918 / ULA / CGNAT checks.
	// Only set for tests or explicit operator allowlists.
	AllowPrivate bool

	// AllowPrivateHosts permits named hosts and IP literals to resolve or
	// connect to RFC1918, ULA, or CGNAT addresses. Loopback and link-local
	// addresses remain blocked. Host matching is case-insensitive and ignores
	// ports and trailing dots.
	AllowPrivateHosts []string
}

// testInsecure flips both AllowLoopback and AllowPrivate on at the
// gate. Set via EnableLoopbackForTesting from a test binary's TestMain
// so existing httptest-based test suites don't have to thread an
// Options flag through every constructor.
var testInsecure bool

// EnableLoopbackForTesting flips the SSRF dial gate's loopback and
// private-IP checks off for the calling test binary. Use in TestMain;
// never call from production code.
func EnableLoopbackForTesting() { testInsecure = true }

// New returns an http.Client that applies the SSRF defences described
// in the package doc. base may be nil; if non-nil its Timeout, Jar,
// and other non-Transport fields are preserved.
// Under TinyGo, requests return errors.ErrUnsupported.
func New(base *http.Client, opts Options) *http.Client {
	return newClient(base, opts)
}

// CheckIP reports whether an IP is acceptable to dial under the
// supplied options. Exported so other transports (e.g. registries/
// fetch, which manages its own DialContext for DNS caching) can apply
// the same gate without wiring through a full safehttp client.
func CheckIP(ip net.IP, opts Options) error {
	return newGate(opts).check(ip)
}

// CheckHostIP reports whether an IP is acceptable for the named host
// under the supplied options. It applies AllowPrivateHosts in addition
// to the checks performed by CheckIP. Use NewHostIPChecker when checking
// multiple addresses with the same options.
func CheckHostIP(host string, ip net.IP, opts Options) error {
	return NewHostIPChecker(opts).Check(host, ip)
}

// CheckNumericHost rejects a host that net.ParseIP does not accept but that
// ends in a number, such as 2852039166, 0xa9fea9fe or 169.254.43518.
// inet_aton and many forward proxies read these as IPv4 addresses, while
// the Go resolver fails to look them up, so they cannot be checked by
// address.
func CheckNumericHost(host string) error {
	if net.ParseIP(host) != nil || !endsInNumber(host) {
		return nil
	}
	return fmt.Errorf("safehttp: refusing to connect to %s (numeric host)", host)
}

// endsInNumber reports whether the last label of host, ignoring one
// trailing dot, is decimal digits or 0x followed by hex digits, following
// the WHATWG URL "ends in a number" rule.
func endsInNumber(host string) bool {
	host = strings.TrimSuffix(host, ".")
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last == "" {
		return false
	}
	digits, isDigit := last, func(c byte) bool { return '0' <= c && c <= '9' }
	if len(last) >= 2 && last[0] == '0' && (last[1] == 'x' || last[1] == 'X') {
		digits = last[2:]
		isDigit = func(c byte) bool {
			return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
		}
	}
	for i := 0; i < len(digits); i++ {
		if !isDigit(digits[i]) {
			return false
		}
	}
	return true
}

// HostIPChecker checks resolved IP addresses against a normalized host
// allowlist. It can be reused across dials without rebuilding the allowlist.
type HostIPChecker struct {
	gate *ipGate
}

// NewHostIPChecker creates a reusable checker from opts.
func NewHostIPChecker(opts Options) *HostIPChecker {
	return &HostIPChecker{gate: newGate(opts)}
}

// Check reports whether ip is acceptable for host.
func (c *HostIPChecker) Check(host string, ip net.IP) error {
	return c.gate.checkHost(host, ip)
}

type ipGate struct {
	allowLoopback     bool
	allowPrivate      bool
	allowPrivateHosts map[string]bool
}

func newGate(opts Options) *ipGate {
	g := &ipGate{
		allowLoopback: opts.AllowLoopback,
		allowPrivate:  opts.AllowPrivate,
	}
	if len(opts.AllowPrivateHosts) > 0 {
		g.allowPrivateHosts = make(map[string]bool, len(opts.AllowPrivateHosts))
		for _, host := range opts.AllowPrivateHosts {
			if host = normalizeHost(host); host != "" {
				g.allowPrivateHosts[host] = true
			}
		}
	}
	return g
}

func (g *ipGate) dial(ctx context.Context, network, addr string, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}

	if ip := net.ParseIP(host); ip != nil {
		if err := g.checkHost(host, ip); err != nil {
			return nil, err
		}
		return dial(ctx, network, addr)
	}

	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		if err := g.checkHost(host, ip.IP); err != nil {
			lastErr = err
			continue
		}
		conn, derr := dial(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("safehttp: no addresses resolved for %s", host)
}

var (
	cgnat = mustCIDR("100.64.0.0/10")
	// nat64 is the NAT64 well-known prefix (RFC 6052): a gateway forwards
	// 64:ff9b::a.b.c.d to the IPv4 address a.b.c.d.
	nat64 = mustCIDR("64:ff9b::/96")
	// nat64Local is the local-use NAT64 prefix (RFC 8215). Where the IPv4
	// address sits in it depends on the network, so it is treated as
	// private.
	nat64Local = mustCIDR("64:ff9b:1::/48")
	// sixToFour is the 6to4 prefix (RFC 3056): 2002:AABB:CCDD::/48 is
	// relayed to the IPv4 address AA.BB.CC.DD.
	sixToFour = mustCIDR("2002::/16")
	// ipv4Compatible holds the deprecated IPv4-compatible addresses
	// ::a.b.c.d (RFC 4291).
	ipv4Compatible = mustCIDR("::/96")
)

// embeddedIPv4 returns the IPv4 address that ip reaches through a NAT64
// gateway or a 6to4 relay, or as an IPv4-compatible address, and nil for
// any other address. IPv4-mapped addresses are already IPv4 to net.IP.
func embeddedIPv4(ip net.IP) net.IP {
	if ip.To4() != nil {
		return nil
	}
	ip16 := ip.To16()
	switch {
	case ip16 == nil:
		return nil
	case nat64.Contains(ip16):
		return net.IPv4(ip16[12], ip16[13], ip16[14], ip16[15])
	case sixToFour.Contains(ip16):
		return net.IPv4(ip16[2], ip16[3], ip16[4], ip16[5])
	case ipv4Compatible.Contains(ip16) && ip16[12] != 0:
		// ::/104, which holds :: and ::1, embeds no routable address.
		return net.IPv4(ip16[12], ip16[13], ip16[14], ip16[15])
	}
	return nil
}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func (g *ipGate) check(ip net.IP) error {
	return g.checkHost("", ip)
}

func (g *ipGate) checkHost(host string, ip net.IP) error {
	allowLoopback := g.allowLoopback || testInsecure
	allowPrivate := g.allowPrivate || g.allowPrivateHosts[normalizeHost(host)] || testInsecure

	if ip.IsUnspecified() {
		return blockedErr(ip, "unspecified")
	}
	if ip.IsLoopback() && !allowLoopback {
		return blockedErr(ip, "loopback")
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return blockedErr(ip, "link-local")
	}
	if ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return blockedErr(ip, "multicast")
	}
	if !allowPrivate {
		if ip.IsPrivate() {
			return blockedErr(ip, "private")
		}
		if cgnat.Contains(ip) {
			return blockedErr(ip, "CGNAT")
		}
		if nat64Local.Contains(ip) {
			return blockedErr(ip, "private")
		}
	}
	if embedded := embeddedIPv4(ip); embedded != nil {
		if err := g.checkHost(host, embedded); err != nil {
			return fmt.Errorf("%w, embedded in %s", err, ip)
		}
	}
	return nil
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	host = strings.TrimSuffix(host, ".")
	if mapped, err := asciiHost(host); err == nil {
		host = mapped
	}
	return strings.ToLower(host)
}

func blockedErr(ip net.IP, kind string) error {
	return fmt.Errorf("safehttp: refusing to connect to %s (%s)", ip, kind)
}

func validateRedirect(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("safehttp: refusing redirect to scheme %q", u.Scheme)
	}
	return nil
}
