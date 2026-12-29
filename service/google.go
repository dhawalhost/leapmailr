package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/utils"
)

// What a trip to Google's sign-in page is for.
const (
	GoogleSignIn = "signin"
	GoogleLink   = "link"
	GoogleDrive  = "drive"
)

const (
	driveScope    = "https://www.googleapis.com/auth/drive.file" // only the files LeapMailr creates
	googleTripMax = 10 * time.Minute
)

var (
	// ErrGoogleOff means the server has no Google client ID and secret.
	ErrGoogleOff = errors.New("google sign-in is not set up on this server")
	// errGoogleRevoked means the customer has to connect their Google account again.
	errGoogleRevoked = errors.New("google no longer accepts this connection")
	googleHTTP       = &http.Client{Timeout: time.Minute}
)

// googleURL returns a Google address. Tests point it at a fake server.
func googleURL(host, path string) string {
	if test := os.Getenv("GOOGLE_TEST_URL"); test != "" && config.GetConfig().IsDevelopment() {
		return test + path
	}
	return "https://" + host + path
}

func googleClient() (id, secret string, err error) {
	id, secret = os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET")
	if id == "" || secret == "" {
		return "", "", ErrGoogleOff
	}
	return id, secret, nil
}

// GoogleEnabled reports whether customers can use Google on this server.
func GoogleEnabled() bool {
	_, _, err := googleClient()
	return err == nil
}

func googleRedirect() string {
	return strings.TrimSuffix(os.Getenv("BASE_URL"), "/") + "/api/v1/auth/google/callback"
}

// GoogleTrip is kept in an encrypted cookie while someone is on Google's page,
// so the answer only counts in the browser that asked.
type GoogleTrip struct {
	Purpose  string    `json:"purpose"`
	UserID   uuid.UUID `json:"user_id"`
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	Expires  time.Time `json:"expires"`
}

const tripPrefix = "google-trip:"

// StartGoogle returns Google's address to open and the cookie to set first.
func StartGoogle(purpose string, userID uuid.UUID) (address, cookie string, err error) {
	id, _, err := googleClient()
	if err != nil {
		return "", "", err
	}
	trip := GoogleTrip{Purpose: purpose, UserID: userID, Expires: time.Now().Add(googleTripMax)}
	for _, field := range []*string{&trip.State, &trip.Nonce, &trip.Verifier} {
		if *field, err = generateRandomKey(32); err != nil {
			return "", "", err
		}
	}
	raw, err := json.Marshal(trip)
	if err != nil {
		return "", "", err
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return "", "", err
	}
	if cookie, err = enc.Encrypt(tripPrefix + string(raw)); err != nil {
		return "", "", err
	}
	challenge := sha256.Sum256([]byte(trip.Verifier))
	q := url.Values{
		"client_id": {id}, "redirect_uri": {googleRedirect()}, "response_type": {"code"}, "scope": {"openid email profile"},
		"state": {trip.State}, "nonce": {trip.Nonce}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	if purpose == GoogleDrive {
		q.Set("scope", "openid email "+driveScope)
		q.Set("access_type", "offline")
		q.Set("prompt", "consent") // without this Google may leave out the lasting token
	}
	return googleURL("accounts.google.com", "/o/oauth2/v2/auth") + "?" + q.Encode(), cookie, nil
}

// ReadTrip opens the cookie set by StartGoogle and checks that it belongs to this answer.
func ReadTrip(cookie, state string) (*GoogleTrip, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	plain, err := enc.Decrypt(cookie)
	raw, ok := strings.CutPrefix(plain, tripPrefix)
	var trip GoogleTrip
	if err != nil || !ok || json.Unmarshal([]byte(raw), &trip) != nil {
		return nil, invalid("this sign-in was not started here")
	}
	if state == "" || state != trip.State || time.Now().After(trip.Expires) {
		return &trip, invalid("this sign-in has expired")
	}
	return &trip, nil
}

// GooglePerson is who signed in on Google's page.
type GooglePerson struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Domain        string `json:"hd"` // set for Google Workspace accounts
	FirstName     string `json:"given_name"`
	LastName      string `json:"family_name"`
	Nonce         string `json:"nonce"`
	jwt.RegisteredClaims
}

// ownsAddress reports whether Google itself runs this mailbox. For other
// addresses it only knows that the person could read them at some point.
func (p GooglePerson) ownsAddress() bool {
	return p.EmailVerified && (p.Domain != "" || strings.HasSuffix(strings.ToLower(p.Email), "@gmail.com"))
}

type googleTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

func googleToken(ctx context.Context, form url.Values) (*googleTokens, error) {
	id, secret, err := googleClient()
	if err != nil {
		return nil, err
	}
	form.Set("client_id", id)
	form.Set("client_secret", secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleURL("oauth2.googleapis.com", "/token"), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := googleHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google did not answer: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	var t googleTokens
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t); err != nil {
		return nil, fmt.Errorf("google token answer (%d): %w", res.StatusCode, err)
	}
	if t.Error == "invalid_grant" {
		return nil, errGoogleRevoked
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google refused the token request (%d): %s", res.StatusCode, t.Error)
	}
	return &t, nil
}

// finishGoogle swaps the code from Google for tokens and reads who signed in.
func finishGoogle(ctx context.Context, trip *GoogleTrip, code string) (*googleTokens, *GooglePerson, error) {
	id, _, err := googleClient()
	if err != nil {
		return nil, nil, err
	}
	t, err := googleToken(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {googleRedirect()}, "code_verifier": {trip.Verifier}})
	if err != nil {
		return nil, nil, err
	}
	// The ID token came straight from Google over HTTPS, so its signature adds
	// nothing (OpenID Connect Core 3.1.3.7). Its contents still have to match.
	var p GooglePerson
	if _, _, err := jwt.NewParser().ParseUnverified(t.IDToken, &p); err != nil {
		return nil, nil, fmt.Errorf("google ID token: %w", err)
	}
	if err := jwt.NewValidator(jwt.WithAudience(id), jwt.WithExpirationRequired()).Validate(p); err != nil {
		return nil, nil, fmt.Errorf("google ID token: %w", err)
	}
	if p.Issuer != "https://accounts.google.com" && p.Issuer != "accounts.google.com" || p.Nonce != trip.Nonce || p.Sub == "" {
		return nil, nil, errors.New("google ID token does not match this sign-in")
	}
	return t, &p, nil
}
