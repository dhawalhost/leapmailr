package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"strings"

	"github.com/spf13/viper"
)

var (
	appConfig *AppConfig
)

type AppConfig struct {
	Port              string `mapstructure:"PORT"`
	DefaultSenderMail string `mapstructure:"DEFAULT_SENDER_MAIL"`
	CompanyName       string `mapstructure:"COMPANY_NAME"`
	EnvMode           string `mapstructure:"ENV_MODE"`
	ContactMail       string `mapstructure:"CONTACT_MAIL"`
	LogoURL           string `mapstructure:"LOGO_URL"`

	// Database Configuration
	DBHost     string `mapstructure:"DB_HOST"`
	DBUser     string `mapstructure:"DB_USER"`
	DBPassword string `mapstructure:"DB_PASSWORD"`
	DBName     string `mapstructure:"DB_NAME"`
	DBPort     int    `mapstructure:"DB_PORT"`
	DBSSLMode  string `mapstructure:"DB_SSLMODE"`
	DBTimezone string `mapstructure:"DB_TIMEZONE"`

	// JWT Configuration
	JWTSecret          string `mapstructure:"JWT_SECRET"`
	JWTExpirationHours int    `mapstructure:"JWT_EXPIRATION_HOURS"`
	JWTRefreshDays     int    `mapstructure:"JWT_REFRESH_DAYS"`

	// Encryption
	EncryptionKey         string
	EncryptionKeyPrevious string // the old key, while rotating

	AllowedOrigins []string // dashboard origins for CORS
	TrustedProxies []string // proxies whose X-Forwarded-For is believed
	MetricsToken   string

	// Rate Limiting
	RateLimit int `mapstructure:"RATE_LIMIT"`

	// External Services
	NRLicense string `mapstructure:"NR_LICENSE_KEY"`
}

// Load configuration from environment file using Viper
func LoadConfig() *AppConfig {
	viper.SetConfigFile(".env")
	// Try to read .env file, but don't panic if it doesn't exist
	// Environment variables will be used instead (e.g., in Docker)
	_ = viper.ReadInConfig() // Ignore error if .env doesn't exist
	viper.AutomaticEnv()
	// Some settings are read with os.Getenv, so make .env values visible there.
	for _, k := range viper.AllKeys() {
		name := strings.ToUpper(k)
		if _, set := os.LookupEnv(name); !set {
			_ = os.Setenv(name, viper.GetString(k))
		}
	}
	appConfig = &AppConfig{
		Port:              viper.GetString("PORT"),
		DefaultSenderMail: viper.GetString("DEFAULT_SENDER_MAIL"),
		CompanyName:       viper.GetString("COMPANY_NAME"),
		EnvMode:           viper.GetString("ENV_MODE"),
		ContactMail:       viper.GetString("CONTACT_MAIL"),
		LogoURL:           viper.GetString("LOGO_URL"),

		// Database
		DBHost:     viper.GetString("DB_HOST"),
		DBUser:     viper.GetString("DB_USER"),
		DBPassword: viper.GetString("DB_PASSWORD"),
		DBName:     viper.GetString("DB_NAME"),
		DBPort:     viper.GetInt("DB_PORT"),
		DBSSLMode:  viper.GetString("DB_SSLMODE"),
		DBTimezone: viper.GetString("DB_TIMEZONE"),

		// JWT
		JWTSecret:          viper.GetString("JWT_SECRET"),
		JWTExpirationHours: viper.GetInt("JWT_EXPIRATION_HOURS"),
		JWTRefreshDays:     viper.GetInt("JWT_REFRESH_DAYS"),

		// Encryption
		EncryptionKey:         viper.GetString("ENCRYPTION_KEY"),
		EncryptionKeyPrevious: viper.GetString("ENCRYPTION_KEY_PREVIOUS"),

		AllowedOrigins: splitList(viper.GetString("ALLOWED_ORIGINS")),
		TrustedProxies: splitList(viper.GetString("TRUSTED_PROXIES")),
		MetricsToken:   viper.GetString("METRICS_TOKEN"),

		// Rate Limiting & Services
		RateLimit: viper.GetInt("RATE_LIMIT"),
		NRLicense: viper.GetString("NR_LICENSE_KEY"),
	}
	if len(appConfig.AllowedOrigins) == 0 && appConfig.IsDevelopment() {
		appConfig.AllowedOrigins = []string{"http://localhost:3000", "http://127.0.0.1:3000"}
	}
	return appConfig
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// IsDevelopment reports whether the app runs on a developer's machine
func (c *AppConfig) IsDevelopment() bool { return c.EnvMode == "development" || c.EnvMode == "dev" }

// publishedSecrets are SHA-256 hashes of secrets that were once committed to
// this repository. Anyone can look them up, so they must never be used.
var publishedSecrets = map[string]bool{
	"31682f8221b4d0b07321ec11cda000f05ac94fb0e128c484519e4c8a378eff7a": true,
	"39b612a58c20b1bb419d84a899b32ec4e7cb250f61c79abfe23f8009c8c19bf5": true,
}

func isPublished(secret string) bool {
	sum := sha256.Sum256([]byte(secret))
	return publishedSecrets[hex.EncodeToString(sum[:])]
}

// Validate stops the server from starting with missing or unsafe secrets
func (c *AppConfig) Validate() error {
	if len(c.JWTSecret) < 32 {
		return errors.New("JWT_SECRET must be at least 32 characters (create one with: openssl rand -base64 48)")
	}
	if key, err := base64.StdEncoding.DecodeString(c.EncryptionKey); err != nil || len(key) != 32 {
		return errors.New("ENCRYPTION_KEY must be 32 bytes in base64 (create one with: openssl rand -base64 32)")
	}
	if isPublished(c.JWTSecret) {
		return errors.New("JWT_SECRET was published in the public repository; create a new one")
	}
	if isPublished(c.EncryptionKey) {
		return errors.New("ENCRYPTION_KEY was published in the public repository; set a new one and move the old value to ENCRYPTION_KEY_PREVIOUS")
	}
	if !c.IsDevelopment() && len(c.AllowedOrigins) == 0 {
		return errors.New("ALLOWED_ORIGINS must list the dashboard address, for example https://app.example.com")
	}
	return nil
}

func GetConfig() *AppConfig {
	return appConfig
}
