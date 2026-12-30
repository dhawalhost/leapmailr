// Package netguard keeps connections that customers configure away from the
// server's own network.
package netguard

import (
	"errors"
	"net/netip"
	"os"
	"syscall"
)

// AllowPrivate is for development and tests only.
func AllowPrivate() bool { return os.Getenv("ALLOW_PRIVATE_SMTP") == "true" }

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// Control is a net.Dialer.Control function that refuses private addresses. It
// runs after DNS resolution, so DNS rebinding does not bypass it.
func Control(_, address string, _ syscall.RawConn) error {
	if AllowPrivate() {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip) {
		return errors.New("connections to private network addresses are not allowed")
	}
	return nil
}
