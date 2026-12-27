package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/RPCU/party/internal/auth"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/store"
)

// noAccount answers someone whose Jellyfin account isn't known. The page offers
// to link it.
func noAccount(w http.ResponseWriter) {
	reply(w, http.StatusConflict, map[string]any{
		"error": "RPCU Party doesn't know your Jellyfin account yet.", "link": true,
	})
}

// confirm asks whether an account still works, where it signs in.
func (s *Server) confirm(ctx context.Context, c store.Check) (string, error) {
	if !jellyfin.IsSubject(c.Subject) {
		return s.auth.Refresh(ctx, c.Refresh)
	}
	a, ok := s.store.Jellyfin(c.Subject)
	if !ok || s.films == nil {
		return "", auth.ErrSignInOver
	}
	_, works, err := s.films.Client.User(ctx, a.ID)
	switch {
	case errors.Is(err, jellyfin.ErrNone):
		return "", auth.ErrSignInOver // a bridge too old to know
	case err != nil:
		return "", err
	case !works:
		return "", auth.ErrBlocked
	}
	return c.Refresh, nil
}

func (s *Server) showSignIn(w http.ResponseWriter, next string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	in := struct {
		Next, Jellyfin string
		OpenID         bool
	}{next, s.cfg.JellyfinPublic, s.cfg.HasOpenID()}
	if err := s.signIn.Execute(w, in); err != nil {
		s.log.Warn("render page", "error", err)
	}
}

// ask shows a new code, for a sign-in or for someone who links their account.
func (s *Server) ask(w http.ResponseWriter, r *http.Request, who, next string) {
	code, secret, err := s.films.Client.Ask(r.Context())
	if err == nil {
		err = s.auth.KeepQuick(w, auth.Quick{Secret: secret, For: who, Next: next})
	}
	switch {
	case errors.Is(err, jellyfin.ErrQuickOff):
		fail(w, http.StatusConflict, "Quick Connect is off in Jellyfin. Its administrator can turn it on.")
	case err != nil:
		s.log.Warn("ask Jellyfin for a code", "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
	default:
		reply(w, http.StatusOK, map[string]string{"code": code})
	}
}

// accepted returns who accepted the browser's code. It answers when nobody did.
func (s *Server) accepted(w http.ResponseWriter, r *http.Request, who string) (jellyfin.Account, string, bool) {
	q, err := s.auth.Quick(r, who)
	var a jellyfin.Account
	if err == nil {
		a, err = s.films.Client.Accepted(r.Context(), q.Secret)
	}
	switch {
	case err == nil:
		s.auth.DropQuick(w)
		return a, q.Next, true
	case errors.Is(err, jellyfin.ErrWaiting):
		reply(w, http.StatusAccepted, map[string]string{})
	case errors.Is(err, auth.ErrNoQuick), errors.Is(err, jellyfin.ErrNone):
		fail(w, http.StatusGone, "This code is too old. Get a new one.")
	default:
		s.log.Warn("ask Jellyfin who accepted a code", "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
	}
	return a, "", false
}

func (s *Server) canSignIn(w http.ResponseWriter) bool {
	if s.auth == nil || s.films == nil || !s.cfg.HasJellyfin() {
		fail(w, http.StatusNotFound, "Signing in with Jellyfin is off here.")
		return false
	}
	return true
}

func (s *Server) askSignIn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Next string `json:"next"`
	}
	if s.canSignIn(w) && read(w, r, &in) {
		s.ask(w, r, "", in.Next)
	}
}

func (s *Server) checkSignIn(w http.ResponseWriter, r *http.Request) {
	if !s.canSignIn(w) {
		return
	}
	a, next, ok := s.accepted(w, r, "")
	if !ok {
		return
	}
	u, err := s.auth.Enter(w, a)
	if err != nil {
		s.log.Warn("start a session", "error", err)
		fail(w, http.StatusInternalServerError, "That didn't work. Try again.")
		return
	}
	s.store.SetJellyfin(u.Subject, a)
	s.save()
	reply(w, http.StatusOK, map[string]string{"next": next})
}

// canLink refuses those who sign in with Jellyfin: that is their account.
func (s *Server) canLink(w http.ResponseWriter, r *http.Request) bool {
	if s.auth == nil || s.films == nil || jellyfin.IsSubject(person(r).Subject) {
		fail(w, http.StatusNotFound, "There is no Jellyfin account to link here.")
		return false
	}
	return true
}

func (s *Server) askLink(w http.ResponseWriter, r *http.Request) {
	if s.canLink(w, r) {
		s.ask(w, r, person(r).Subject, "")
	}
}

func (s *Server) checkLink(w http.ResponseWriter, r *http.Request) {
	if !s.canLink(w, r) {
		return
	}
	who := person(r).Subject
	a, _, ok := s.accepted(w, r, who)
	if !ok {
		return
	}
	before := s.store.SetJellyfin(who, a)
	s.save()
	s.log.Info("audit", "action", "link a Jellyfin account", "user", who)
	s.films.Forget(r.Context(), who)
	if before != "" {
		s.films.Forget(r.Context(), before)
	}
	reply(w, http.StatusOK, map[string]string{"name": a.Name})
}

func (s *Server) dropLink(w http.ResponseWriter, r *http.Request) {
	if !s.canLink(w, r) {
		return
	}
	s.store.DropJellyfin(person(r).Subject)
	s.save()
	s.films.Forget(r.Context(), person(r).Subject)
	s.me(w, r)
}
