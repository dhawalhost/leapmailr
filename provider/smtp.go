package provider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/smtp"
	"os"
	"strconv"
	"syscall"
	"time"
)

func allowPrivate() bool { return os.Getenv("ALLOW_PRIVATE_SMTP") == "true" }

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// blockPrivateAddress stops customers pointing a "mail server" at our own
// network. It runs after DNS resolution, so DNS rebinding does not bypass it.
func blockPrivateAddress(_, address string, _ syscall.RawConn) error {
	if allowPrivate() {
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

// CheckPort refuses ports that are not used for SMTP.
func CheckPort(port int) error {
	switch port {
	case 25, 465, 587, 2465, 2525, 2587:
		return nil
	}
	if allowPrivate() {
		return nil
	}
	return fmt.Errorf("port %d is not an SMTP port (use 25, 465, 587 or 2525)", port)
}

const (
	dialTimeout = 10 * time.Second
	sendTimeout = 60 * time.Second
)

type smtpSender struct{ cfg Config }

func (s smtpSender) Send(ctx context.Context, m Envelope) error {
	cfg := s.cfg
	fail := func(stage string, err error) error { return &Error{Outcome: Unavailable, Stage: stage, Err: err} }
	if cfg.Host == "" || cfg.Port == 0 {
		return fail("configuration", errors.New("missing SMTP host or port"))
	}
	if err := CheckPort(cfg.Port); err != nil {
		return fail("configuration", err)
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: dialTimeout, Control: blockPrivateAddress}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fail("connect", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(sendTimeout)); err != nil {
		return fail("connect", err)
	}

	tlsConfig := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}
	if cfg.UseSSL {
		conn = tls.Client(conn, tlsConfig)
	}
	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fail("connect", err)
	}
	if !cfg.UseSSL && cfg.UseTLS {
		if err := client.StartTLS(tlsConfig); err != nil {
			return fail("tls", err)
		}
	}
	if cfg.Username != "" && cfg.Password != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return fail("authentication", err)
		}
	}
	// A refused sender means this account can't send for that domain, which
	// another provider may be able to do.
	if err := client.Mail(m.From); err != nil {
		return fail("sender", err)
	}
	if err := client.Rcpt(m.To); err != nil {
		return replyError("recipient", err, Unavailable)
	}
	w, err := client.Data()
	if err != nil {
		return replyError("message", err, Unavailable)
	}
	if m.OnTransmit != nil {
		if err := m.OnTransmit(); err != nil {
			return fail("message", err)
		}
	}
	if _, err := w.Write(m.Data); err != nil {
		return replyError("message", err, Unconfirmed)
	}
	// The server accepts or refuses the message here, so this error matters.
	if err := w.Close(); err != nil {
		return replyError("message", err, Unconfirmed)
	}
	_ = client.Quit()
	return nil
}
