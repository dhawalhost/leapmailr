package provider

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/dhawalhost/leapmailr/utils"
)

// Config holds SMTP settings.
type Config struct {
	Host     string
	Port     int
	Username string
	Password string
	UseTLS   bool
	UseSSL   bool
}

// Open returns a sender for a provider stored by a customer.
func Open(kind, stored string) (Sender, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	plain, err := enc.Decrypt(stored)
	if err != nil {
		if !strings.HasPrefix(strings.TrimSpace(stored), "{") {
			return nil, errors.New("provider credentials can't be decrypted; enter them again")
		}
		plain = stored // rows written before encryption was added
	}
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(plain), &raw); err != nil {
		return nil, errors.New("provider configuration is not readable; enter it again")
	}
	return New(kind, raw)
}

// New returns a sender for provider settings that aren't stored yet.
func New(kind string, settings map[string]interface{}) (Sender, error) {
	if kind == Gmail {
		return newGmail(settings)
	}
	cfg, err := smtpConfig(kind, settings)
	if err != nil {
		return nil, err
	}
	if err := CheckPort(cfg.Port); err != nil {
		return nil, err
	}
	return smtpSender{cfg}, nil
}

// SMTP returns a sender for plain SMTP settings.
func SMTP(cfg Config) Sender { return smtpSender{cfg} }

// smtpConfig finds the SMTP settings. Providers set up with an API key are
// reached through their SMTP relay.
func smtpConfig(kind string, raw map[string]interface{}) (Config, error) {
	str := func(key string) string { s, _ := raw[key].(string); return s }

	if str("host") == "" {
		cfg := Config{Port: 587, UseTLS: true}
		switch kind {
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
			return Config{}, errors.New("missing SMTP host")
		}
		return cfg, nil
	}

	cfg := Config{Host: str("host"), Port: 587, Username: str("username"), Password: str("password"), UseTLS: true}
	if region := str("region"); region != "" && strings.HasPrefix(cfg.Host, "email-smtp.") && strings.HasSuffix(cfg.Host, ".amazonaws.com") {
		// The dashboard fills in one region's server and asks for the region separately.
		cfg.Host = "email-smtp." + region + ".amazonaws.com"
	}
	switch p := raw["port"].(type) {
	case float64:
		cfg.Port = int(p)
	case int:
		cfg.Port = p
	case string:
		n, err := strconv.Atoi(p)
		if err != nil {
			return Config{}, errors.New("port must be a number")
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

// Host returns the server that a stored provider sends through, or "".
func Host(kind, stored string) string {
	host, _ := Login(kind, stored)
	return host
}

// Login returns the server and username of a stored provider. The username is
// empty if it sends without signing in.
func Login(kind, stored string) (host, username string) {
	if s, err := Open(kind, stored); err == nil {
		if g, ok := s.(gmailSender); ok {
			return "smtp.gmail.com", g.address
		}
		if smtp, ok := s.(smtpSender); ok {
			if smtp.cfg.Password != "" {
				username = smtp.cfg.Username
			}
			return smtp.cfg.Host, username
		}
	}
	return "", ""
}
