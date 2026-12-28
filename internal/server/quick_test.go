package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RPCU/party/internal/auth"
	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

// quickJellyfin is a Jellyfin with Quick Connect, and one account that shares
// its sign-in with the provider.
type quickJellyfin struct {
	mu       sync.Mutex
	off      bool
	accepted string // who accepted the code
	gone     bool   // the code is too old
	out      int    // ended sign-ins
	blocked  bool
	oldPlug  bool
}

func (j *quickJellyfin) set(f func()) { j.mu.Lock(); defer j.mu.Unlock(); f() }

func (j *quickJellyfin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	j.mu.Lock()
	defer j.mu.Unlock()
	q := r.URL.Query()
	switch path := r.URL.Path; {
	case path == "/QuickConnect/Initiate" && j.off:
		w.WriteHeader(http.StatusUnauthorized)
	case path == "/QuickConnect/Initiate" && strings.Contains(r.Header.Get("Authorization"), "DeviceId="):
		io.WriteString(w, `{"Code":"123456","Secret":"s3cret"}`)
	case path == "/QuickConnect/Connect" && (q.Get("secret") != "s3cret" || j.gone):
		w.WriteHeader(http.StatusNotFound)
	case path == "/QuickConnect/Connect":
		json.NewEncoder(w).Encode(map[string]bool{"Authenticated": j.accepted != ""})
	case path == "/Users/AuthenticateWithQuickConnect" && j.accepted != "":
		json.NewEncoder(w).Encode(map[string]any{"AccessToken": "tok", "User": map[string]string{"Id": "id-" + j.accepted, "Name": j.accepted}})
	case path == "/Sessions/Logout" && strings.Contains(r.Header.Get("Authorization"), `Token="tok"`):
		j.out++
		w.WriteHeader(http.StatusNoContent)
	case r.Header.Get("X-Party-Key") == "":
		w.WriteHeader(http.StatusTeapot)
	case path == "/PartyBridge/Account" && q.Get("subject") == "sso":
		io.WriteString(w, `{"Id":"id-sso","Name":"sso"}`)
	case path == "/PartyBridge/Subject" && q.Get("user") == "id-sso":
		io.WriteString(w, `{"Subject":"sso"}`)
	case strings.HasPrefix(path, "/PartyBridge/Users/") && !j.oldPlug:
		json.NewEncoder(w).Encode(map[string]any{"Name": strings.TrimPrefix(path, "/PartyBridge/Users/id-"), "Works": !j.blocked})
	case path == "/PartyBridge/Items":
		json.NewEncoder(w).Encode([]jellyfin.Found{{ID: "f", Type: "Movie", Title: "Of " + q.Get("user")}})
	case path == "/PartyBridge/Devices":
		io.WriteString(w, "[]")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type browser struct {
	*testing.T
	h    http.Handler
	jar  map[string]string
	last *httptest.ResponseRecorder
}

func (b *browser) call(method, path, body string) (int, map[string]any) {
	b.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range b.jar {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	b.last = w
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c.Value
		}
	}
	out := map[string]any{}
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (b *browser) want(code int, method, path, body string) map[string]any {
	b.Helper()
	got, out := b.call(method, path, body)
	if got != code {
		b.Fatalf("%s %s answered %d, not %d: %v", method, path, got, code, out)
	}
	return out
}

type quickSite struct {
	*testing.T
	jf     *quickJellyfin
	srv    *Server
	st     *store.Store
	auth   *auth.Auth
	file   string
	become func(subject string)
}

func newQuickSite(t *testing.T, signIn string) *quickSite {
	t.Helper()
	q := &quickSite{T: t, jf: &quickJellyfin{}, file: filepath.Join(t.TempDir(), "party.json")}
	jf := httptest.NewServer(q.jf)
	t.Cleanup(jf.Close)
	idp, become := provider(t)
	q.become = become
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		SignIn: signIn, PublicURL: "https://party", Issuer: idp.URL, ClientID: "c", ClientSecret: "secret",
		JellyfinURL: jf.URL, JellyfinPublic: "https://jf.example", JellyfinKey: strings.Repeat("k", config.MinKey),
	}
	if signIn == config.Jellyfin {
		cfg.Issuer, cfg.ClientID, cfg.ClientSecret = "", "", ""
	}
	var err error
	if q.st, err = store.Open(q.file, func(string, room.State) {}); err != nil {
		t.Fatal(err)
	}
	if q.auth, err = auth.New(cfg, log, q.st); err != nil {
		t.Fatal(err)
	}
	if q.srv, err = New(cfg, log, q.st, q.auth, media.NewYouTube()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.srv.Close)
	return q
}

func (q *quickSite) browser() *browser {
	return &browser{T: q.T, h: q.srv.Handler(), jar: map[string]string{}}
}

// provider is an OpenID provider where everyone who comes is subject.
func provider(t *testing.T) (*httptest.Server, func(subject string)) {
	t.Helper()
	var mu sync.Mutex
	subject, mux := "", http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token", "userinfo_endpoint": srv.URL + "/me",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(map[string]any{
			"iss": srv.URL, "sub": subject, "aud": "c", "exp": time.Now().Add(time.Hour).Unix(),
			"nonce": r.FormValue("code"), "name": subject, "preferred_username": subject,
		})
		json.NewEncoder(w).Encode(map[string]string{"id_token": "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig", "access_token": "at"})
	})
	before := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport // it trusts srv
	t.Cleanup(func() { http.DefaultTransport = before })
	return srv, func(who string) { mu.Lock(); defer mu.Unlock(); subject = who }
}

// as signs someone in at the provider.
func (q *quickSite) as(subject string) *browser {
	q.Helper()
	q.become(subject)
	b := q.browser()
	start := "/auth/login"
	if q.srv.cfg.HasJellyfin() {
		start = "/auth/openid"
	}
	b.want(http.StatusFound, "GET", start+"?next=/p/abc", "")
	to, err := url.Parse(b.last.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(to.String(), q.srv.cfg.Issuer+"/authorize?") {
		q.Fatal(to, err)
	}
	b.want(http.StatusFound, "GET", "/auth/callback?"+url.Values{"state": {to.Query().Get("state")}, "code": {to.Query().Get("nonce")}}.Encode(), "")
	if b.last.Header().Get("Location") != "/p/abc" {
		q.Fatal(b.last.Header())
	}
	return b
}

func TestSignInWithJellyfin(t *testing.T) {
	q := newQuickSite(t, config.Jellyfin)
	b := q.browser()
	b.want(http.StatusFound, "GET", "/p/abc", "")
	b.want(http.StatusOK, "GET", "/auth/login?next=/p/abc", "")
	if page := b.last.Body.String(); !strings.Contains(page, `data-next="/p/abc"`) || strings.Contains(page, "/auth/openid") {
		t.Fatal(page)
	}
	b.want(http.StatusGone, "POST", "/auth/jellyfin/check", "{}")
	if r := b.want(http.StatusOK, "POST", "/auth/jellyfin", `{"next":"https://evil"}`); r["code"] != "123456" || len(r) != 1 {
		t.Fatalf("%v", r)
	}
	b.want(http.StatusOK, "POST", "/auth/jellyfin", `{"next":"/p/abc"}`)
	b.want(http.StatusAccepted, "POST", "/auth/jellyfin/check", "{}")
	b.want(http.StatusUnauthorized, "GET", "/api/me", "")
	q.jf.set(func() { q.jf.accepted = "Ann" })
	q.browser().want(http.StatusGone, "POST", "/auth/jellyfin/check", "{}") // another browser gets nothing
	if r := b.want(http.StatusOK, "POST", "/auth/jellyfin/check", "{}"); r["next"] != "/p/abc" || q.jf.out != 1 {
		t.Fatalf("%v, %d sign-ins ended", r, q.jf.out)
	}
	b.want(http.StatusGone, "POST", "/auth/jellyfin/check", "{}") // once
	if me := b.want(http.StatusOK, "GET", "/api/me", ""); me["id"] != "jellyfin:idann" || me["name"] != "Ann" || me["linked"] != "" {
		t.Fatalf("%v", me)
	}
	r := b.want(http.StatusOK, "GET", "/api/films?q=x", "")
	if r["found"].([]any)[0].(map[string]any)["title"] != "Of id-Ann" {
		t.Fatalf("%v", r)
	}
	b.want(http.StatusNotFound, "POST", "/api/jellyfin", "{}") // nothing to link
	b.want(http.StatusNotFound, "DELETE", "/api/jellyfin", "")

	// It survives a restart, and an account that is switched off is cut off.
	b.want(http.StatusOK, "GET", "/api/me", "")
	if again, err := store.Open(q.file, nil); err != nil {
		t.Fatal(err)
	} else if a, ok := again.Jellyfin("jellyfin:idann"); !ok || a.Name != "Ann" {
		t.Fatalf("%v", a)
	}
	check := store.Check{Subject: "jellyfin:idann", Refresh: auth.JellyfinRefresh}
	if next, err := q.srv.confirm(t.Context(), check); err != nil || next != auth.JellyfinRefresh {
		t.Fatal(next, err)
	}
	q.jf.set(func() { q.jf.oldPlug = true })
	if _, err := q.srv.confirm(t.Context(), check); err != auth.ErrSignInOver { //nolint:errorlint // exactly this
		t.Fatal(err)
	}
	b.want(http.StatusOK, "GET", "/api/films?q=x", "") // without the plugin's answer too
	q.jf.set(func() { q.jf.oldPlug, q.jf.blocked = false, true })
	if _, err := q.srv.confirm(t.Context(), check); err != auth.ErrBlocked { //nolint:errorlint // exactly this
		t.Fatal(err)
	}
	b.want(http.StatusConflict, "GET", "/api/films?q=x", "")
	b.want(http.StatusSeeOther, "POST", "/auth/logout", "")
	b.want(http.StatusUnauthorized, "GET", "/api/me", "")
}

func TestOpenIDStaysAsItWas(t *testing.T) {
	q := newQuickSite(t, config.OpenID)
	b := q.browser()
	b.want(http.StatusNotFound, "POST", "/auth/jellyfin", `{"next":"/"}`)
	b.want(http.StatusNotFound, "POST", "/auth/jellyfin/check", "{}")
	sso := q.as("sso")
	r := sso.want(http.StatusOK, "GET", "/api/films?q=x", "")
	if r["found"].([]any)[0].(map[string]any)["title"] != "Of id-sso" {
		t.Fatalf("%v", r)
	}
	q.st.SetJellyfin("sso", jellyfin.Account{ID: "id-other", Name: "other"}) // the shared sign-in wins
	if a, err := q.srv.films.Account(t.Context(), "sso"); err != nil || a.ID != "id-sso" {
		t.Fatal(a, err)
	}
	// Someone who came in with Jellyfin is out once that way is closed.
	w := httptest.NewRecorder()
	if _, err := q.auth.Enter(w, jellyfin.Account{ID: "x", Name: "x"}); err != nil {
		t.Fatal(err)
	}
	b.jar[w.Result().Cookies()[0].Name] = w.Result().Cookies()[0].Value
	b.want(http.StatusUnauthorized, "GET", "/api/me", "")
}

func TestLinkAnAccount(t *testing.T) {
	q := newQuickSite(t, config.OpenID)
	q.browser().want(http.StatusUnauthorized, "POST", "/api/jellyfin", "{}")
	ann, eve := q.as("ann"), q.as("eve")
	if r := ann.want(http.StatusConflict, "GET", "/api/films?q=x", ""); r["link"] != true {
		t.Fatalf("%v", r)
	}
	if r := ann.want(http.StatusConflict, "POST", "/api/parties", `{"item":"0123456789abcdef0123456789abcdef"}`); r["link"] != true {
		t.Fatalf("%v", r)
	}
	q.jf.set(func() { q.jf.off = true })
	ann.want(http.StatusConflict, "POST", "/api/jellyfin", "{}")
	q.jf.set(func() { q.jf.off = false })
	ann.want(http.StatusOK, "POST", "/api/jellyfin", "{}")
	q.jf.set(func() { q.jf.accepted = "Ann" })
	for k, v := range ann.jar { // a code is for the person who asked
		if strings.HasSuffix(k, "quick") {
			eve.jar[k] = v
		}
	}
	eve.want(http.StatusGone, "POST", "/api/jellyfin/check", "{}")
	if r := ann.want(http.StatusOK, "POST", "/api/jellyfin/check", "{}"); r["name"] != "Ann" {
		t.Fatalf("%v", r)
	}
	if me := ann.want(http.StatusOK, "GET", "/api/me", ""); me["linked"] != "Ann" || me["id"] != "ann" {
		t.Fatalf("%v", me)
	}
	ann.want(http.StatusOK, "GET", "/api/films?q=x", "")

	// Who proves last that an account is theirs has it.
	eve.want(http.StatusOK, "POST", "/api/jellyfin", "{}")
	eve.want(http.StatusOK, "POST", "/api/jellyfin/check", "{}")
	ann.want(http.StatusConflict, "GET", "/api/films?q=x", "")
	if me := eve.want(http.StatusOK, "DELETE", "/api/jellyfin", ""); me["linked"] != "" {
		t.Fatalf("%v", me)
	}
	eve.want(http.StatusConflict, "GET", "/api/films?q=x", "")

	eve.want(http.StatusOK, "POST", "/api/jellyfin", "{}")
	q.jf.set(func() { q.jf.gone = true })
	eve.want(http.StatusGone, "POST", "/api/jellyfin/check", "{}")
}

func TestBothWays(t *testing.T) {
	q := newQuickSite(t, config.Both)
	b := q.browser()
	b.want(http.StatusOK, "GET", "/auth/login?next=/p/abc", "")
	if !strings.Contains(b.last.Body.String(), `href="/auth/openid?next=%2fp%2fabc"`) {
		t.Fatal(b.last.Body.String())
	}
	q.as("ann").want(http.StatusOK, "GET", "/api/me", "")
}
