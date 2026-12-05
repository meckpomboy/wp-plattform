package sites

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// CheckDNS makes sure every address of the domains points to this server.
// The server addresses are those of the admin domain and of the local interfaces.
func CheckDNS(ctx context.Context, adminDomain string, domains []string) error {
	own, err := net.DefaultResolver.LookupNetIP(ctx, "ip", adminDomain)
	if err != nil {
		return fmt.Errorf("Admin-Domain nicht auflösbar: %w", err)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().IsGlobalUnicast() && !p.Addr().IsPrivate() {
				own = append(own, p.Addr())
			}
		}
	}
	for i := range own {
		own[i] = own[i].Unmap()
	}
	for _, d := range domains {
		got, err := net.DefaultResolver.LookupNetIP(ctx, "ip", d)
		if err != nil {
			return fmt.Errorf("%s hat keinen DNS-Eintrag", d)
		}
		for _, ip := range got {
			if !slices.Contains(own, ip.Unmap()) {
				return fmt.Errorf("%s zeigt auf %s, erwartet %s", d, ip.Unmap(), join(own))
			}
		}
	}
	return nil
}

func join(ips []netip.Addr) string {
	var s []string
	for _, ip := range ips {
		if !slices.Contains(s, ip.String()) {
			s = append(s, ip.String())
		}
	}
	return strings.Join(s, ", ")
}

// CheckCert returns a check that waits until Caddy serves a certificate for the
// domain. The chain of the ACME staging CA is not trusted, so with staging only
// the name is verified.
func CheckCert(staging bool) func(context.Context, string) error {
	return func(ctx context.Context, domain string) error {
		dialer := tls.Dialer{Config: &tls.Config{ServerName: domain, InsecureSkipVerify: staging}}
		for {
			conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:443")
			if err == nil {
				defer conn.Close()
				return conn.(*tls.Conn).ConnectionState().PeerCertificates[0].VerifyHostname(domain)
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("kein gültiges Zertifikat für %s: %v", domain, err)
			case <-time.After(3 * time.Second):
			}
		}
	}
}
