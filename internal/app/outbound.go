package app

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const (
	outboundTimeout      = 12 * time.Second
	outboundMaxRedirects = 3
	outboundMaxBody      = 1 << 20
)

// publicIPv6 is the only IPv6 range in use on the public internet. Everything
// outside it (loopback, link-local, unique local, NAT64) is refused.
var publicIPv6 = netip.MustParsePrefix("2000::/3")

var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// NewOutboundClient returns the HTTP client for every request whose URL comes
// from a user or a remote server. The address check runs on each dial, after
// name resolution, so DNS names and redirects cannot reach private addresses.
// Environment proxies are ignored on purpose: the check would only see the
// proxy's own address.
func NewOutboundClient() *http.Client {
	return newOutboundClient(refusePrivateAddress)
}

func newOutboundClient(checkDial func(network, address string, conn syscall.RawConn) error) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.DialContext = (&net.Dialer{
		Timeout: 5 * time.Second,
		Control: checkDial,
	}).DialContext
	return &http.Client{
		Timeout:       outboundTimeout,
		Transport:     cappedTransport{transport},
		CheckRedirect: checkOutboundRedirect,
	}
}

func refusePrivateAddress(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !publicAddress(addrPort.Addr()) {
		return fmt.Errorf("refusing to connect to non-public address %s", addrPort.Addr())
	}
	return nil
}

func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	if addr.Is6() && !publicIPv6.Contains(addr) {
		return false
	}
	for _, prefix := range refusedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func checkOutboundRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > outboundMaxRedirects {
		return errors.New("too many redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refusing redirect from https to " + req.URL.Scheme)
	}
	return nil
}

// cappedTransport fails reads past outboundMaxBody.
type cappedTransport struct {
	base http.RoundTripper
}

func (t cappedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, outboundMaxBody)
	return resp, nil
}
