package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dhawalhost/leapmailr/utils"
)

type smtpConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	UseTLS   bool
	UseSSL   bool
}

// Delivery outcomes. They decide whether to fail over, retry or stop.
const (
	outcomeSent        = "sent"
	outcomeProvider    = "provider_error" // nothing was accepted: safe to try another provider or retry
	outcomeRejected    = "rejected"       // the message or recipient was refused for good
	outcomeUnconfirmed = "unconfirmed"    // the body was sent but no answer came back: retrying could duplicate it
)

// deliveryError carries the outcome of a failed delivery.
type deliveryError struct {
	outcome string
	stage   string
	err     error
}

func (e *deliveryError) Error() string { return e.stage + ": " + e.err.Error() }
func (e *deliveryError) Unwrap() error { return e.err }

func outcomeOf(err error) string {
	if err == nil {
		return outcomeSent
	}
	var de *deliveryError
	if errors.As(err, &de) {
		return de.outcome
	}
	return outcomeProvider
}

// isUnknownRecipient reports whether the server said the mailbox does not exist.
func isUnknownRecipient(err error) bool {
	var de *deliveryError
	if !errors.As(err, &de) || de.stage != "recipient" || de.outcome != outcomeRejected {
		return false
	}
	return strings.Contains(err.Error(), "5.1.1") || strings.Contains(err.Error(), "5.1.10")
}

func allowPrivateSMTP() bool { return os.Getenv("ALLOW_PRIVATE_SMTP") == "true" }

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// blockPrivateAddress stops customers pointing a "mail server" at our own
// network. It runs after DNS resolution, so DNS rebinding does not bypass it.
func blockPrivateAddress(_, address string, _ syscall.RawConn) error {
	if allowPrivateSMTP() {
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

func validateSMTPPort(port int) error {
	switch port {
	case 25, 465, 587, 2465, 2525, 2587:
		return nil
	}
	if allowPrivateSMTP() {
		return nil
	}
	return fmt.Errorf("port %d is not an SMTP port (use 25, 465, 587 or 2525)", port)
}

const (
	smtpDialTimeout = 10 * time.Second
	smtpSendTimeout = 60 * time.Second
)

// deliverSMTP sends one message. onTransmit runs just before the body is sent.
func deliverSMTP(cfg smtpConfig, from, to string, message []byte, onTransmit func() error) error {
	fail := func(stage string, err error) error {
		return &deliveryError{outcome: outcomeProvider, stage: stage, err: err}
	}
	if cfg.Host == "" || cfg.Port == 0 {
		return fail("configuration", errors.New("missing SMTP host or port"))
	}
	if err := validateSMTPPort(cfg.Port); err != nil {
		return fail("configuration", err)
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: smtpDialTimeout, Control: blockPrivateAddress}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return fail("connect", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(smtpSendTimeout)); err != nil {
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
	if err := client.Mail(from); err != nil {
		return fail("sender", err)
	}
	if err := client.Rcpt(to); err != nil {
		return replyError("recipient", err, outcomeProvider)
	}
	w, err := client.Data()
	if err != nil {
		return replyError("message", err, outcomeProvider)
	}
	if onTransmit != nil {
		if err := onTransmit(); err != nil {
			return fail("message", err)
		}
	}
	if _, err := w.Write(message); err != nil {
		return replyError("message", err, outcomeUnconfirmed)
	}
	// The server accepts or refuses the message here, so this error matters.
	if err := w.Close(); err != nil {
		return replyError("message", err, outcomeUnconfirmed)
	}
	_ = client.Quit()
	return nil
}

// replyError classifies an SMTP reply: 5xx is final, 4xx is temporary, and
// anything that is not a reply gets the given outcome.
func replyError(stage string, err error, noReply string) error {
	outcome := noReply
	var reply *textproto.Error
	if errors.As(err, &reply) {
		outcome = outcomeProvider
		if reply.Code >= 500 {
			outcome = outcomeRejected
		}
	}
	return &deliveryError{outcome: outcome, stage: stage, err: err}
}

// parseSMTPConfig turns a stored provider configuration into SMTP settings.
// Providers configured with an API key are reached through their SMTP relay.
func parseSMTPConfig(provider, stored string) (smtpConfig, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return smtpConfig{}, err
	}
	plain, err := enc.Decrypt(stored)
	if err != nil {
		if !strings.HasPrefix(strings.TrimSpace(stored), "{") {
			return smtpConfig{}, errors.New("provider credentials can't be decrypted; enter them again")
		}
		plain = stored // rows written before encryption was added
	}
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(plain), &raw); err != nil {
		return smtpConfig{}, errors.New("provider configuration is not readable; enter it again")
	}
	return smtpConfigFor(provider, raw)
}

func smtpConfigFor(provider string, raw map[string]interface{}) (smtpConfig, error) {
	str := func(key string) string { s, _ := raw[key].(string); return s }

	if str("host") == "" {
		cfg := smtpConfig{Port: 587, UseTLS: true}
		switch provider {
		case "sendgrid":
			cfg.Host, cfg.Username, cfg.Password = "smtp.sendgrid.net", "apikey", str("api_key")
		case "resend":
			cfg.Host, cfg.Username, cfg.Password = "smtp.resend.com", "resend", str("api_key")
		case "postmark":
			cfg.Host, cfg.Username, cfg.Password = "smtp.postmarkapp.com", str("server_token"), str("server_token")
		case "ses":
			cfg.Host = "email-smtp." + str("region") + ".amazonaws.com"
			cfg.Username = str("access_key")
			cfg.Password = sesSMTPPassword(str("secret_key"), str("region"))
		default:
			return smtpConfig{}, errors.New("missing SMTP host")
		}
		return cfg, nil
	}

	cfg := smtpConfig{Host: str("host"), Port: 587, Username: str("username"), Password: str("password"), UseTLS: true}
	switch p := raw["port"].(type) {
	case float64:
		cfg.Port = int(p)
	case int:
		cfg.Port = p
	case string:
		n, err := strconv.Atoi(p)
		if err != nil {
			return smtpConfig{}, errors.New("port must be a number")
		}
		cfg.Port = n
	}
	if v, ok := raw["use_tls"].(bool); ok {
		cfg.UseTLS = v
	}
	if v, ok := raw["use_ssl"].(bool); ok {
		cfg.UseSSL = v
	}
	return cfg, nil
}

// sesSMTPPassword derives an SES SMTP password from an IAM secret key, using
// the algorithm AWS documents for SMTP credentials.
func sesSMTPPassword(secret, region string) string {
	sign := func(key []byte, msg string) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	sig := []byte("AWS4" + secret)
	for _, part := range []string{"11111111", region, "ses", "aws4_request", "SendRawEmail"} {
		sig = sign(sig, part)
	}
	return base64.StdEncoding.EncodeToString(append([]byte{0x04}, sig...))
}
