// Package auth signs users in with OpenID Connect or Jellyfin, and keeps the session in an
// encrypted cookie.
package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/jellyfin"
)

const (
	sessionCookie = "__Host-party-session"
	loginCookie   = "__Host-party-login"
	// Long, so that joining a party rarely starts with a sign-in.
	sessionTTL = 14 * 24 * time.Hour
	loginTTL   = time.Hour // someone new makes an account first, and reads an email
	clockSkew  = time.Minute
)

// User is who is signed in.
type User struct {
	Subject  string `json:"sub"`
	Name     string `json:"name"`
	Username string `json:"username"`
	// ID and Started let a sign-out end this session, wherever its cookie went.
	ID      string    `json:"id"`
	Started time.Time `json:"iat"`
	Expires time.Time `json:"exp"`
}

type login struct {
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	Next     string    `json:"next"`
	Expires  time.Time `json:"exp"`
}

type provider struct {
	Issuer   string `json:"issuer"`
	Auth     string `json:"authorization_endpoint"`
	Token    string `json:"token_endpoint"`
	UserInfo string `json:"userinfo_endpoint"`
}

// Sessions remembers who signed in and which sessions are over.
type Sessions interface {
	// SignedIn is told of each sign-in, with what Refresh needs, maybe empty.
	SignedIn(subject, refresh string)
	// Valid tells whether a session may still be used.
	Valid(subject, session string, started time.Time) bool
	// EndSession is told of a sign-out. The session would last until then.
	EndSession(session string, until time.Time)
}

// Why Refresh got no answer that the account still works.
var (
	// ErrBlocked means the provider refuses the account.
	ErrBlocked = errors.New("the account can't be used any more")
	// ErrSignInOver means the provider forgot the sign-in: too old, or signed out there.
	ErrSignInOver = errors.New("the sign-in at the provider is over")
)

// Auth is the OpenID Connect client.
type Auth struct {
	sessions Sessions
	cfg      config.Config
	log      *slog.Logger
	aead     cipher.AEAD
	http     *http.Client

	mu       sync.Mutex
	provider *provider
}

// New derives the cookie key from the client secret, or from the bridge's key when
// there is no provider: rotating it signs everyone out, and there is no second
// secret to manage.
func New(cfg config.Config, log *slog.Logger, sessions Sessions) (*Auth, error) {
	secret := cfg.ClientSecret
	if !cfg.HasOpenID() {
		secret = cfg.JellyfinKey
	}
	if secret == "" {
		return nil, errors.New("no secret to encrypt the sessions with")
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "party session cookie", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Auth{sessions: sessions, cfg: cfg, log: log, aead: aead, http: &http.Client{Timeout: 10 * time.Second}}, nil
}

func (a *Auth) seal(w http.ResponseWriter, name string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// The name is authenticated too, so one cookie can't stand in for the other.
	value := base64.RawURLEncoding.EncodeToString(a.aead.Seal(nil, nil, b, []byte(name)))
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func (a *Auth) open(r *http.Request, name string, v any) bool {
	c, err := r.Cookie(name)
	if err != nil {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return false
	}
	b, err = a.aead.Open(nil, nil, b, []byte(name))
	return err == nil && json.Unmarshal(b, v) == nil
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// User returns the signed-in user, if any.
func (a *Auth) User(r *http.Request) (User, bool) {
	var u User
	if !a.open(r, sessionCookie, &u) || time.Now().After(u.Expires) || u.ID == "" || !a.Allowed(u.Subject) || !a.sessions.Valid(u.Subject, u.ID, u.Started) {
		return User{}, false
	}
	return u, true
}

// Logout ends the session, for every copy of its cookie.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	clearCookie(w, sessionCookie)
	if u, ok := a.User(r); ok {
		a.sessions.EndSession(u.ID, u.Expires)
	}
}

func (a *Auth) discover(ctx context.Context) (*provider, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provider != nil {
		return a.provider, nil
	}
	var p provider
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	if err := a.json(req, &p); err != nil {
		return nil, err
	}
	if p.Issuer != a.cfg.Issuer {
		return nil, fmt.Errorf("the provider calls itself %q", p.Issuer)
	}
	for _, u := range []string{p.Auth, p.Token, p.UserInfo} {
		if !strings.HasPrefix(u, "https://") {
			return nil, fmt.Errorf("the provider's address %q is not https", u)
		}
	}
	a.provider = &p
	return a.provider, nil
}

func (a *Auth) json(req *http.Request, out any) error {
	res, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL.Path, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

func (a *Auth) redirectURI() string { return a.cfg.PublicURL + "/auth/callback" }

// Local keeps a path of this site, and turns anything else into the home page.
func Local(path string) string {
	u, err := url.Parse(path)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.ContainsAny(path, "\\\r\n") {
		return "/"
	}
	return path
}

// Login sends the browser to the provider. next is where to come back to.
func (a *Auth) Login(w http.ResponseWriter, r *http.Request, next string) error {
	p, err := a.discover(r.Context())
	if err != nil {
		return err
	}
	l := login{State: rand.Text(), Nonce: rand.Text(), Verifier: rand.Text() + rand.Text(), Next: Local(next), Expires: time.Now().Add(loginTTL)}
	if err := a.seal(w, loginCookie, l, loginTTL); err != nil {
		return err
	}
	challenge := sha256.Sum256([]byte(l.Verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {a.cfg.ClientID},
		"redirect_uri":          {a.redirectURI()},
		"scope":                 {"openid profile email offline_access"},
		"state":                 {l.State},
		"nonce":                 {l.Nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, p.Auth+"?"+q.Encode(), http.StatusFound)
	return nil
}

type claims struct {
	Issuer   string   `json:"iss"`
	Subject  string   `json:"sub"`
	Audience audience `json:"aud"`
	Expires  int64    `json:"exp"`
	Nonce    string   `json:"nonce"`
	Name     string   `json:"name"`
	Username string   `json:"preferred_username"`
}

// audience is a string or a list of strings.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// Callback finishes the sign-in, starts the session and tells where to go. After
// an error that is where to go once signed in: an invite link isn't lost.
func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) (string, error) {
	var l login
	ok := a.open(r, loginCookie, &l) && time.Now().Before(l.Expires)
	clearCookie(w, loginCookie)
	next := Local(l.Next)
	q := r.URL.Query()
	if !ok || l.State == "" || subtle.ConstantTimeCompare([]byte(l.State), []byte(q.Get("state"))) != 1 {
		return next, errors.New("the sign-in expired or was started elsewhere")
	}
	if e := q.Get("error"); e != "" {
		return next, fmt.Errorf("the provider refused: %.60q", e)
	}
	p, err := a.discover(r.Context())
	if err != nil {
		return next, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {q.Get("code")},
		"redirect_uri":  {a.redirectURI()},
		"code_verifier": {l.Verifier},
	}
	tok, err := a.token(r.Context(), p, form)
	if err != nil {
		return next, err
	}
	c, err := a.check(tok.ID, l.Nonce)
	if err != nil {
		return next, err
	}
	if c.Name == "" || c.Username == "" {
		if err := a.userInfo(r.Context(), p, tok.Access, &c); err != nil {
			return next, err
		}
	}
	u := newUser(c.Subject, c.Name, c.Username)
	a.sessions.SignedIn(u.Subject, a.hide(tok.Refresh))
	return next, a.seal(w, sessionCookie, u, sessionTTL)
}

func newUser(subject, name, username string) User {
	return User{
		Subject: subject, Name: cmpOr(name, username, "Someone"), Username: username,
		ID: rand.Text(), Started: time.Now(), Expires: time.Now().Add(sessionTTL),
	}
}

type tokens struct {
	ID      string `json:"id_token"`
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

// refusal is the provider's own answer, as opposed to a failure to reach it.
type refusal struct{ Code, Description string }

func (e *refusal) Error() string {
	return fmt.Sprintf("the provider refused: %.60q %.100q", e.Code, e.Description)
}

func (a *Auth) token(ctx context.Context, p *provider, form url.Values) (tokens, error) {
	var tok tokens
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return tok, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(a.cfg.ClientID), url.QueryEscape(a.cfg.ClientSecret))
	res, err := a.http.Do(req)
	if err != nil {
		return tok, err
	}
	defer res.Body.Close()
	body := json.NewDecoder(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusOK {
		return tok, body.Decode(&tok)
	}
	var e struct {
		Code        string `json:"error"`
		Description string `json:"error_description"`
	}
	if res.StatusCode == http.StatusBadRequest && body.Decode(&e) == nil && e.Code != "" {
		return tok, &refusal{e.Code, e.Description}
	}
	return tok, fmt.Errorf("%s answered %s", req.URL.Path, res.Status)
}

// refreshLabel keeps a stored refresh token from being read as a cookie.
const refreshLabel = "refresh token"

func (a *Auth) hide(token string) string {
	if token == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(a.aead.Seal(nil, nil, []byte(token), []byte(refreshLabel)))
}

// Refresh asks the provider whether the account behind a sign-in still works.
// It returns what to use the next time: each refresh token works once.
func (a *Auth) Refresh(ctx context.Context, hidden string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(hidden)
	if err != nil {
		return "", ErrSignInOver
	}
	old, err := a.aead.Open(nil, nil, b, []byte(refreshLabel))
	if err != nil {
		return "", ErrSignInOver // the client secret was changed
	}
	p, err := a.discover(ctx)
	if err != nil {
		return "", err
	}
	tok, err := a.token(ctx, p, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {string(old)}})
	var no *refusal
	switch {
	case errors.As(err, &no):
		return "", no.meaning()
	case err != nil:
		return "", err
	case tok.Access == "":
		return "", errors.New("the provider sent no token")
	case tok.Refresh == "":
		return hidden, nil // it may be used again
	}
	return a.hide(tok.Refresh), nil
}

// meaning tells a refused account from a sign-in that is merely over. Zitadel
// answers both with invalid_request, and names the refresh token in the second.
func (e *refusal) meaning() error {
	switch {
	case e.Code == "invalid_grant" || (e.Code == "invalid_request" && strings.Contains(strings.ToLower(e.Description), "refresh")):
		return fmt.Errorf("%w: %w", ErrSignInOver, e)
	case e.Code == "invalid_request":
		return fmt.Errorf("%w: %w", ErrBlocked, e)
	}
	return e // this app's own registration is wrong: nobody's fault
}

func (a *Auth) userInfo(ctx context.Context, p *provider, token string, c *claims) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.UserInfo, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var info claims
	if err := a.json(req, &info); err != nil {
		return err
	}
	if info.Subject != c.Subject {
		return errors.New("userinfo is about someone else")
	}
	c.Name = cmpOr(c.Name, info.Name)
	c.Username = cmpOr(c.Username, info.Username)
	return nil
}

// check validates the ID token's claims. It came straight from the token
// endpoint over TLS, which OpenID Connect Core 3.1.3.7 (6) accepts in place of
// checking its signature.
func (a *Auth) check(token, nonce string) (claims, error) {
	var c claims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, errors.New("the ID token is malformed")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c, errors.New("the ID token is malformed")
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("the ID token is malformed: %w", err)
	}
	switch {
	case c.Issuer != a.cfg.Issuer:
		return c, errors.New("the ID token is from another issuer")
	case !slices.Contains(c.Audience, a.cfg.ClientID):
		return c, errors.New("the ID token is for another app")
	case time.Now().After(time.Unix(c.Expires, 0).Add(clockSkew)):
		return c, errors.New("the ID token expired")
	case nonce == "" || c.Nonce != nonce:
		return c, errors.New("the ID token is from another sign-in")
	case c.Subject == "":
		return c, errors.New("the ID token names nobody")
	case jellyfin.IsSubject(c.Subject):
		return c, errors.New("the ID token uses a name kept for Jellyfin accounts")
	}
	return c, nil
}

func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
