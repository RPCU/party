package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/RPCU/party/internal/config"
)

// memory is Sessions without a file.
type memory struct {
	refresh string
	ended   map[string]bool
}

func (m *memory) SignedIn(_, refresh string)                { m.refresh = refresh }
func (m *memory) Valid(_, session string, _ time.Time) bool { return !m.ended[session] }
func (m *memory) EndSession(session string, _ time.Time)    { m.ended[session] = true }

// idp is a provider whose ID token carries the given claims.
func idp(t *testing.T, claims map[string]any) *Auth {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token", "userinfo_endpoint": srv.URL + "/me",
		})
	})
	mux.HandleFunc("/me", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"sub": "u1", "name": "From userinfo", "preferred_username": "khoa"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("grant_type") == "refresh_token" {
			answer := map[string]string{"access_token": "at", "refresh_token": "rt2"}
			if e, ok := claims["refuse"].([2]string); ok {
				w.WriteHeader(http.StatusBadRequest)
				answer = map[string]string{"error": e[0], "error_description": e[1]}
			} else if r.FormValue("refresh_token") != "rt1" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			json.NewEncoder(w).Encode(answer)
			return
		}
		if id, secret, _ := r.BasicAuth(); id != "client" || secret != "secret" || r.FormValue("code_verifier") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		c := map[string]any{
			"iss":   srv.URL,
			"sub":   "u1",
			"aud":   "client",
			"exp":   time.Now().Add(time.Hour).Unix(),
			"nonce": r.FormValue("code"),
			"name":  "Admin",
		}
		for k, v := range claims {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
		b, _ := json.Marshal(c)
		json.NewEncoder(w).
			Encode(map[string]string{"id_token": "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig", "access_token": "at", "refresh_token": "rt1"})
	})
	a, err := New(
		config.Config{PublicURL: "https://app.test", Issuer: srv.URL, ClientID: "client", ClientSecret: "secret"},
		slog.New(slog.DiscardHandler), &memory{ended: map[string]bool{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	a.http = srv.Client()
	return a
}

// signIn goes through the login. The fake provider uses the code as the nonce.
func signIn(t *testing.T, a *Auth, tamper func(q url.Values)) (*httptest.ResponseRecorder, error) {
	t.Helper()
	start := httptest.NewRecorder()
	if err := a.Login(start, httptest.NewRequest("GET", "/auth/login", nil), "/p/abc"); err != nil {
		t.Fatal(err)
	}
	to, _ := url.Parse(start.Header().Get("Location"))
	q := url.Values{"state": {to.Query().Get("state")}, "code": {to.Query().Get("nonce")}}
	if tamper != nil {
		tamper(q)
	}
	r := httptest.NewRequest("GET", "/auth/callback?"+q.Encode(), nil)
	for _, c := range start.Result().Cookies() {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	next, err := a.Callback(w, r)
	if next != "/p/abc" { // after an error too: the invite link isn't lost
		t.Errorf("sent to %q", next)
	}
	return w, err
}

func session(a *Auth, w *httptest.ResponseRecorder) (User, bool) {
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge > 0 {
			r.AddCookie(c)
		}
	}
	return a.User(r)
}

func TestSignIn(t *testing.T) {
	a := idp(t, nil)
	w, err := signIn(t, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := session(a, w); !ok || u.Name != "Admin" || u.Subject != "u1" {
		t.Errorf("session: %+v, %v", u, ok)
	}
	for _, c := range w.Result().Cookies() {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("weak cookie: %+v", c)
		}
	}
	// Another client secret can't read the session.
	b := idp(t, nil)
	b.aead = func() *Auth {
		n, _ := New(config.Config{ClientSecret: "rotated"}, slog.New(slog.DiscardHandler), nil)
		return n
	}().aead
	if _, ok := session(b, w); ok {
		t.Error("the session outlived the client secret")
	}
}

func TestUsernameFromUserinfo(t *testing.T) {
	a := idp(t, nil)
	w, err := signIn(t, a, nil)
	if u, _ := session(a, w); err != nil || u.Username != "khoa" || u.Name != "Admin" {
		t.Errorf("%+v, %v", u, err)
	}
}

func TestReturnsOnlyHere(t *testing.T) {
	for path, want := range map[string]string{
		"/p/abc?x=1": "/p/abc?x=1", "": "/", "https://evil.test": "/", "//evil.test": "/", "/\\evil.test": "/", "javascript:alert(1)": "/", "p": "/",
	} {
		if got := Local(path); got != want {
			t.Errorf("%q: %q", path, got)
		}
	}
}

func TestRefused(t *testing.T) {
	for name, claims := range map[string]map[string]any{
		"other audience": {"aud": []string{"else"}},
		"other issuer":   {"iss": "https://evil.test"},
		"expired":        {"exp": time.Now().Add(-time.Hour).Unix()},
		"other nonce":    {"nonce": "x"},
	} {
		a := idp(t, claims)
		w, err := signIn(t, a, nil)
		if err == nil {
			t.Errorf("%s: got in", name)
		}
		if _, ok := session(a, w); ok {
			t.Errorf("%s: has a session", name)
		}
	}
	a := idp(t, nil)
	if _, err := signIn(t, a, func(q url.Values) { q.Set("state", "x") }); err == nil {
		t.Error("another state got in")
	}
}

func TestCookiesAreNotInterchangeable(t *testing.T) {
	a := idp(t, nil)
	w := httptest.NewRecorder()
	a.seal(w, loginCookie, User{Subject: "x", Expires: time.Now().Add(time.Hour)}, time.Hour)
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: strings.TrimSpace(w.Result().Cookies()[0].Value)})
	if _, ok := a.User(r); ok {
		t.Error("the login cookie works as a session")
	}
}

func TestSignOutEndsEveryCopy(t *testing.T) {
	a := idp(t, nil)
	stolen, _ := signIn(t, a, nil)
	other, _ := signIn(t, a, nil)
	r := httptest.NewRequest("POST", "/auth/logout", nil)
	for _, c := range stolen.Result().Cookies() {
		r.AddCookie(c)
	}
	a.Logout(httptest.NewRecorder(), r)
	if _, ok := session(a, stolen); ok {
		t.Error("a copy of the cookie still works")
	}
	if _, ok := session(a, other); !ok {
		t.Error("another browser was signed out too")
	}
}

func TestRefresh(t *testing.T) {
	for name, x := range map[string]struct {
		refuse any
		want   error
	}{
		"works":            {},
		"disabled account": {[2]string{"invalid_request", "Errors.User.NotActive"}, ErrBlocked},
		"too old":          {[2]string{"invalid_request", "Errors.OIDCSession.RefreshTokenInvalid"}, ErrSignInOver},
		"standard answer":  {[2]string{"invalid_grant", ""}, ErrSignInOver},
	} {
		a := idp(t, map[string]any{"refuse": x.refuse})
		if _, err := signIn(t, a, nil); err != nil {
			t.Fatal(err)
		}
		first := a.sessions.(*memory).refresh
		if first == "" || strings.Contains(first, "rt1") {
			t.Fatalf("kept %q", first)
		}
		next, err := a.Refresh(t.Context(), first)
		if !errors.Is(err, x.want) || (x.want == nil && (err != nil || next == "" || next == first)) {
			t.Errorf("%s: %q, %v", name, next, err)
		}
	}
	// A wrong registration of this app must not cut everyone off.
	a := idp(t, map[string]any{"refuse": [2]string{"unauthorized_client", ""}})
	signIn(t, a, nil)
	if _, err := a.Refresh(t.Context(), a.sessions.(*memory).refresh); err == nil || errors.Is(err, ErrBlocked) || errors.Is(err, ErrSignInOver) {
		t.Errorf("wrong registration: %v", err)
	}
}
