package provider

import "testing"

func TestSESUsesTheChosenRegion(t *testing.T) {
	for _, c := range []struct{ host, region, want string }{
		{"email-smtp.us-east-1.amazonaws.com", "ap-south-1", "email-smtp.ap-south-1.amazonaws.com"},
		{"email-smtp.us-east-1.amazonaws.com", "", "email-smtp.us-east-1.amazonaws.com"},
		{"mail.example.com", "ap-south-1", "mail.example.com"},
	} {
		cfg, err := smtpConfig("smtp", map[string]interface{}{"host": c.host, "region": c.region, "username": "u", "password": "p"})
		if err != nil || cfg.Host != c.want {
			t.Errorf("%+v: got %q, %v", c, cfg.Host, err)
		}
	}
}
