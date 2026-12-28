// Package server is the HTTP side: the page, the sign-in and the API that the
// page and linked programs share.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/RPCU/party/internal/auth"
	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/discord"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
	"github.com/RPCU/party/web"
)

// Server serves the app.
type Server struct {
	cfg     config.Config
	log     *slog.Logger
	store   *store.Store
	auth    *auth.Auth // nil in demo mode
	youtube *media.YouTube
	films   *jellyfin.Supervisor // nil without Jellyfin
	discord poster               // nil without a webhook
	posted  posted
	hub     *hub
	chat    talk
	assets  map[string]asset
	notice  *template.Template
	signIn  *template.Template
	// previewPage is the card.
	previewPage *template.Template
	csp         string
}

type poster interface {
	Started(ctx context.Context, p discord.Party) (string, error)
	Update(ctx context.Context, message string, p discord.Party) error
	Delete(ctx context.Context, message string) error
}

type asset struct {
	body []byte
	etag string
}

type userKey struct{}

// New prepares the server. a may be nil only in demo mode.
func New(cfg config.Config, log *slog.Logger, st *store.Store, a *auth.Auth, y *media.YouTube) (*Server, error) {
	if a == nil && !cfg.Demo {
		return nil, errors.New("sign-in is required outside demo mode")
	}
	s := &Server{cfg: cfg, log: log, store: st, auth: a, youtube: y, hub: newHub(), assets: map[string]asset{}}
	st.Changed = s.changed
	if c := jellyfin.NewClient(cfg.JellyfinURL, cfg.JellyfinKey); c != nil {
		s.films = &jellyfin.Supervisor{Client: c, Issuer: cfg.Issuer, Linked: st.Jellyfin, Log: log, Changed: s.seats, Taste: st.Taste, Keep: st.KeepTaste}
	}
	if cfg.Discord != "" {
		// Parties work without it: a wrong address must not stop them.
		if d, err := discord.New(cfg.Discord); err != nil {
			log.Warn("Discord is off", "error", err)
		} else {
			s.discord = d
		}
	}
	err := fs.WalkDir(web.FS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := web.FS.ReadFile(p)
		sum := sha256.Sum256(b)
		s.assets[strings.TrimPrefix(p, "static/")] = asset{b, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return err
	})
	if err != nil {
		return nil, err
	}
	images := "'self' https://i.ytimg.com"
	if u, err := url.Parse(cfg.JellyfinPublic); err == nil && u.Host != "" {
		images += " " + u.Scheme + "://" + u.Host
	}
	// YouTube's player needs its script and its frame, nothing else does.
	s.csp = "default-src 'none'; script-src 'self' https://www.youtube.com; frame-src https://www.youtube.com https://www.youtube-nocookie.com; " +
		"style-src 'self'; connect-src 'self'; img-src " + images + "; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	if s.previewPage, err = template.ParseFS(web.FS, "card.html"); err != nil {
		return nil, err
	}
	if s.signIn, err = template.ParseFS(web.FS, "signin.html"); err != nil {
		return nil, err
	}
	s.notice, err = template.ParseFS(web.FS, "notice.html")
	return s, err
}

// Run follows Jellyfin and saves the parties until ctx ends.
func (s *Server) Run(ctx context.Context) {
	if s.films != nil {
		go s.films.Run(ctx, s.store.Parties)
	}
	if s.auth != nil {
		go s.checkAccounts(ctx)
	}
	go s.keepPosts(ctx)
	go s.keepPlans(ctx)
	go s.keepHistory(ctx)
	if s.films != nil {
		go s.keepNext(ctx)
		go s.keepApps(ctx)
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := s.store.Save(); err != nil {
			s.log.Error("save the parties", "error", err)
		}
		s.chat.keep(func(id string) bool { return s.store.Party(id) != nil })
	}
}

// keepPlans begins the planned parties when it is time, until ctx ends.
func (s *Server) keepPlans(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, x := range s.store.Parties() {
			if x.Due() {
				s.save()
			}
		}
	}
}

// Close ends the open connections, so that the program can stop.
func (s *Server) Close() { s.hub.close() }

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	page := s.private(func(w http.ResponseWriter, r *http.Request) { s.asset(w, r, "index.html") })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("file") == "index.html" {
			http.NotFound(w, r)
			return
		}
		s.asset(w, r, r.PathValue("file"))
	})
	mux.HandleFunc("GET /auth/login", s.login)
	mux.HandleFunc("GET /auth/openid", s.openID)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/jellyfin", s.askSignIn)
	mux.HandleFunc("POST /auth/jellyfin/check", s.checkSignIn)
	mux.HandleFunc("GET /auth/signed-out", s.signedOut)
	mux.HandleFunc("POST /auth/logout", s.logout)

	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /p/{id}", page)
	mux.HandleFunc("GET /link", page)

	mux.HandleFunc("GET /api/time", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]float64{"now": float64(time.Now().UnixMicro()) / 1000})
	})
	mux.HandleFunc("GET /api/me", s.private(s.me))
	mux.HandleFunc("GET /api/parties", s.private(s.list))
	mux.HandleFunc("POST /api/parties", s.private(s.create))
	mux.HandleFunc("GET /api/parties/{id}/events", s.private(s.events))
	mux.HandleFunc("POST /api/parties/{id}/do", s.private(s.do))
	mux.HandleFunc("DELETE /api/parties/{id}", s.private(s.end))
	mux.HandleFunc("GET /api/parties/{id}/tracks", s.private(s.tracks))
	mux.HandleFunc("GET /api/test", s.private(s.tested))
	mux.HandleFunc("GET /api/history", s.private(s.history))
	mux.HandleFunc("POST /api/history/{id}/again", s.private(s.again))
	mux.HandleFunc("DELETE /api/history/{id}", s.private(s.forget))
	mux.HandleFunc("GET /api/films", s.private(s.search))
	mux.HandleFunc("GET /api/watching", s.private(s.watching))
	mux.HandleFunc("POST /api/jellyfin", s.browser(s.askLink))
	mux.HandleFunc("POST /api/jellyfin/check", s.browser(s.checkLink))
	mux.HandleFunc("DELETE /api/jellyfin", s.browser(s.dropLink))

	// Jellyfin asks for someone who uses the button in its pages.
	mux.HandleFunc("POST /api/app/{what}", s.app)

	// A program asks for a code, its owner approves it here, the program gets a token.
	mux.HandleFunc("POST /api/link", s.newLink)
	mux.HandleFunc("POST /api/link/claim", s.claim)
	mux.HandleFunc("GET /api/link/{code}", s.browser(s.linkName))
	mux.HandleFunc("POST /api/link/{code}", s.browser(s.approve))
	mux.HandleFunc("DELETE /api/devices/{id}", s.browser(s.unlink))

	// Refuses writes coming from another site, on top of the SameSite cookie.
	return s.headers(http.NewCrossOriginProtection().Handler(mux))
}

// checkAccounts asks the sign-in provider now and then about everyone who is
// signed in or has a linked program, until ctx ends.
func (s *Server) checkAccounts(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, c := range s.store.Checks() {
			next, err := s.confirm(ctx, c)
			switch {
			case err == nil:
				s.store.Confirm(c, next)
			case errors.Is(err, auth.ErrBlocked):
				s.log.Warn("audit", "action", "cut off", "user", c.Subject, "reason", err)
				s.store.Block(c)
			case errors.Is(err, auth.ErrSignInOver):
				s.log.Info("can't check an account until its next sign-in", "user", c.Subject, "reason", err)
				s.store.Forget(c)
			case ctx.Err() == nil:
				s.log.Warn("check an account", "error", err)
			}
			s.save() // the old refresh token is used up
		}
	}
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", s.csp)
		h.Set("X-Content-Type-Options", "nosniff")
		// YouTube refuses to play without knowing the site; it never gets the path,
		// which is the invitation.
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) asset(w http.ResponseWriter, r *http.Request, name string) {
	a, ok := s.assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", a.etag)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(a.body))
}

// who is the person behind a request: a browser's session or a linked program.
func (s *Server) who(r *http.Request) (store.Person, bool) {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		d, ok := s.store.Token(token)
		return d.Who, ok && (s.auth == nil || s.auth.Allowed(d.Who.Subject))
	}
	if s.auth == nil {
		name := r.URL.Query().Get("as")
		if c, err := r.Cookie("demo"); name == "" && err == nil {
			name = c.Value
		}
		if name == "" {
			name = "Demo"
		}
		return store.Person{Subject: "demo-" + name, Name: name, Username: name}, true
	}
	u, ok := s.auth.User(r)
	return store.Person{Subject: u.Subject, Name: u.Name, Username: u.Username}, ok
}

// private lets only signed-in people and linked programs through.
func (s *Server) private(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.who(r)
		switch {
		case ok:
			next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, p)))
		case !strings.HasPrefix(r.URL.Path, "/api/") && fromChat(r):
			s.card(w, r)
		case !strings.HasPrefix(r.URL.Path, "/api/"):
			http.Redirect(w, r, "/auth/login?"+url.Values{"next": {r.URL.RequestURI()}}.Encode(), http.StatusFound)
		default:
			fail(w, http.StatusUnauthorized, "Your session ended. Sign in again.")
		}
	}
}

// browser is private without linked programs: they can't approve others.
func (s *Server) browser(next http.HandlerFunc) http.HandlerFunc {
	return s.private(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			fail(w, http.StatusForbidden, "Do this in the browser.")
			return
		}
		next(w, r)
	})
}

type notice struct {
	Title, Text, Button string
	Next                string // where to go after the sign-in
}

func (s *Server) showNotice(w http.ResponseWriter, code int, n notice) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := s.notice.Execute(w, n); err != nil {
		s.log.Warn("render page", "error", err)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	next := auth.Local(r.URL.Query().Get("next"))
	if s.cfg.HasJellyfin() {
		s.showSignIn(w, next)
		return
	}
	s.openID(w, r)
}

// openID sends the browser to the provider.
func (s *Server) openID(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || !s.cfg.HasOpenID() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	next := r.URL.Query().Get("next")
	if err := s.auth.Login(w, r, next); err != nil {
		s.log.Warn("start sign-in", "error", err)
		n := notice{"Sign-in is unavailable", "The login server did not answer. Try again in a minute.", "Try again", next}
		s.showNotice(w, http.StatusBadGateway, n)
	}
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || !s.cfg.HasOpenID() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	next, err := s.auth.Callback(w, r)
	if _, in := s.auth.User(r); err != nil && in { // the page of a finished sign-in was opened again
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	if err != nil {
		s.log.Warn("sign-in failed", "reason", err)
		s.showNotice(w, http.StatusBadRequest, notice{"Sign-in didn't finish", "It took too long or was started in another tab.", "Sign in again", next})
		return
	}
	http.Redirect(w, r, next, http.StatusFound)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		s.auth.Logout(w, r)
		s.save()
	}
	http.Redirect(w, r, "/auth/signed-out", http.StatusSeeOther)
}

func (s *Server) signedOut(w http.ResponseWriter, _ *http.Request) {
	s.showNotice(w, http.StatusOK, notice{"You're signed out", "See you at the next party.", "Sign in", ""})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

func person(r *http.Request) store.Person {
	p, _ := r.Context().Value(userKey{}).(store.Person)
	return p
}

func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "The page sent something unexpected. Reload it.")
		return false
	}
	return true
}

func (s *Server) newLink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !read(w, r, &in) {
		return
	}
	code, secret := s.store.NewLink(short(in.Name, "A program", 40))
	reply(w, http.StatusOK, map[string]string{"code": code, "secret": secret, "url": s.cfg.PublicURL + "/link?code=" + code})
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Secret string `json:"secret"`
	}
	if !read(w, r, &in) {
		return
	}
	token, err := s.store.Claim(in.Secret)
	switch {
	case errors.Is(err, store.ErrPending):
		reply(w, http.StatusAccepted, map[string]string{})
	case err != nil:
		fail(w, http.StatusNotFound, "This code is wrong or too old.")
	default:
		s.save()
		reply(w, http.StatusOK, map[string]string{"token": token})
	}
}

func (s *Server) linkName(w http.ResponseWriter, r *http.Request) {
	name, err := s.store.Link(r.PathValue("code"))
	if err != nil {
		fail(w, http.StatusNotFound, "This code is wrong or too old. Start again from the program.")
		return
	}
	reply(w, http.StatusOK, map[string]string{"name": name})
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Approve(r.PathValue("code"), person(r)); err != nil {
		fail(w, http.StatusNotFound, "This code is wrong or too old. Start again from the program.")
		return
	}
	s.log.Info("audit", "action", "link a program", "user", person(r).Subject)
	reply(w, http.StatusOK, map[string]string{})
}

func (s *Server) unlink(w http.ResponseWriter, r *http.Request) {
	s.store.Unlink(person(r).Subject, r.PathValue("id"))
	s.save()
	s.me(w, r)
}

func (s *Server) save() {
	if err := s.store.Save(); err != nil {
		s.log.Error("save", "error", err)
	}
}

func short(text, fallback string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit])
	}
	if text == "" {
		return fallback
	}
	return text
}

// changed tells everyone in a party. It is called with the room locked.
func (s *Server) changed(id string, st room.State) {
	if b, err := json.Marshal(st); err == nil {
		s.hub.each(id, func(c *stream) { c.put("state", b) })
	}
}
