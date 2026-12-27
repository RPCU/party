package auth

import (
	"errors"
	"net/http"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
)

const (
	quickCookie = "__Host-party-quick"
	quickTTL    = 10 * time.Minute // Jellyfin's own limit
)

// JellyfinRefresh marks an account that Jellyfin is asked about, not the provider.
const JellyfinRefresh = "jellyfin"

// ErrNoQuick means that this browser asked for no code, or too long ago.
var ErrNoQuick = errors.New("no code was asked for here")

// Quick is a Jellyfin code that waits to be accepted. The browser that asked
// keeps it, encrypted: nobody else can use the answer.
type Quick struct {
	Secret string `json:"secret"`
	// For is who links their account, empty for a sign-in.
	For     string    `json:"for"`
	Next    string    `json:"next"`
	Expires time.Time `json:"exp"`
}

// KeepQuick remembers a code in the browser.
func (a *Auth) KeepQuick(w http.ResponseWriter, q Quick) error {
	q.Next, q.Expires = Local(q.Next), time.Now().Add(quickTTL)
	return a.seal(w, quickCookie, q, quickTTL)
}

// Quick returns what the browser waits for. who is the person signed in, empty
// for a sign-in: one can't stand in for the other.
func (a *Auth) Quick(r *http.Request, who string) (Quick, error) {
	var q Quick
	if !a.open(r, quickCookie, &q) || time.Now().After(q.Expires) || q.For != who || q.Secret == "" {
		return Quick{}, ErrNoQuick
	}
	return q, nil
}

// DropQuick forgets it.
func (a *Auth) DropQuick(w http.ResponseWriter) { clearCookie(w, quickCookie) }

// Enter starts the session of someone Jellyfin vouched for.
func (a *Auth) Enter(w http.ResponseWriter, who jellyfin.Account) (User, error) {
	u := newUser(jellyfin.Subject(who.ID), who.Name, who.Name)
	a.sessions.SignedIn(u.Subject, JellyfinRefresh)
	return u, a.seal(w, sessionCookie, u, sessionTTL)
}

// Allowed tells whether someone's way to sign in is still open.
func (a *Auth) Allowed(subject string) bool {
	if jellyfin.IsSubject(subject) {
		return a.cfg.HasJellyfin()
	}
	return a.cfg.HasOpenID()
}
