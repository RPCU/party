package store

import (
	"maps"
	"slices"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
)

const (
	// trust is how long a sign-in counts without news from the provider. It is
	// also the longest that a browser stays signed in.
	trust      = 14 * 24 * time.Hour
	checkEvery = time.Hour
)

// account is what is known about someone's account at the provider.
type account struct {
	// Refresh asks the provider about the account. Encrypted, empty if there is none.
	Refresh string `json:"refresh,omitempty"`
	// Confirmed is when the provider last said that the account works.
	Confirmed time.Time `json:"confirmed"`
	SignedIn  time.Time `json:"signedIn"`
	// Blocked is when the provider refused it. Older sessions stay over, even
	// after a new sign-in.
	Blocked time.Time `json:"blocked,omitzero"`

	tried time.Time
}

func (a *account) works() bool {
	return a != nil && !a.Blocked.After(a.SignedIn) && time.Since(a.Confirmed) < trust
}

// SignedIn notes a sign-in: linked programs work again.
func (s *Store) SignedIn(subject, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	a := s.accounts[subject]
	if a == nil {
		a = &account{}
		s.accounts[subject] = a
	}
	a.Refresh, a.Confirmed, a.SignedIn, a.tried = refresh, now, now, now
}

// Valid tells whether a browser's session may still be used.
func (s *Store) Valid(subject, session string, started time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.accounts[subject]
	_, over := s.ended[session]
	return !over && a.works() && started.After(a.Blocked)
}

// EndSession signs a session out.
func (s *Store) EndSession(session string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended[session] = until
}

// Check is an account to ask the provider about.
type Check struct{ Subject, Refresh string }

// Checks returns the accounts whose turn has come.
func (s *Store) Checks() []Check {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []Check
	for subject, a := range s.accounts {
		if a.Refresh != "" && a.works() && time.Since(a.tried) >= checkEvery {
			a.tried = time.Now()
			due = append(due, Check{subject, a.Refresh})
		}
	}
	return due
}

// current returns the account unless someone signed in during the check.
func (s *Store) current(c Check) *account {
	if a := s.accounts[c.Subject]; a != nil && a.Refresh == c.Refresh {
		return a
	}
	return nil
}

// Confirm notes that the account works. refresh is for the next time.
func (s *Store) Confirm(c Check, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.current(c); a != nil {
		a.Refresh, a.Confirmed = refresh, time.Now()
	}
}

// Forget notes that the provider can't be asked any more: the last answer counts
// for a while, then the person signs in again.
func (s *Store) Forget(c Check) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.current(c); a != nil {
		a.Refresh = ""
	}
}

// Block cuts an account's browsers and programs off until it signs in again.
func (s *Store) Block(c Check) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.current(c); a != nil {
		a.Refresh, a.Blocked = "", time.Now()
	}
}

// tidy drops what no longer matters. A blocked account with programs stays, or
// they would look like ones from before accounts were known.
func (s *Store) tidy() {
	maps.DeleteFunc(s.ended, func(_ string, until time.Time) bool { return time.Now().After(until) })
	linked := map[string]bool{}
	for _, d := range s.devices {
		linked[d.Who.Subject] = true
	}
	maps.DeleteFunc(s.accounts, func(subject string, a *account) bool {
		return !linked[subject] && time.Since(a.SignedIn) > trust
	})
	// A link stays however long its owner is away. A sign-in goes with its account.
	watch := map[string]bool{} // in a party from Jellyfin, maybe without ever signing in here
	for _, a := range s.apps {
		watch[a.Who.Subject] = true
	}
	maps.DeleteFunc(s.jellyfin, func(subject string, _ jellyfin.Account) bool {
		return jellyfin.IsSubject(subject) && s.accounts[subject] == nil && !watch[subject]
	})
}

// Jellyfin returns the Jellyfin account that someone linked or signs in with.
func (s *Store) Jellyfin(subject string) (jellyfin.Account, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.jellyfin[subject]
	return a, ok
}

// SetJellyfin links an account. Who proved last that it is theirs keeps it: it
// returns the person who had it before, if any.
func (s *Store) SetJellyfin(subject string, a jellyfin.Account) (before string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !jellyfin.IsSubject(subject) {
		for other, x := range s.jellyfin {
			if other != subject && !jellyfin.IsSubject(other) && x.ID == a.ID {
				delete(s.jellyfin, other)
				before = other
			}
		}
	}
	s.jellyfin[subject] = a
	return before
}

// DropJellyfin forgets it.
func (s *Store) DropJellyfin(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jellyfin, subject)
}

// Owner is who linked a Jellyfin account, if anyone.
func (s *Store) Owner(account string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for subject, a := range s.jellyfin {
		if !jellyfin.IsSubject(subject) && jellyfin.Subject(a.ID) == jellyfin.Subject(account) {
			return subject, true
		}
	}
	return "", false
}

// Cut tells whether the provider refuses someone's account.
func (s *Store) Cut(subject string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.accounts[subject]
	return a != nil && a.Blocked.After(a.SignedIn)
}

// Apps are the Jellyfin apps in a party on their own.
func (s *Store) Apps() []App {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.apps)
}

// SetApp remembers one. A person has one at a time.
func (s *Store) SetApp(a App) {
	s.DropApp(a.Who.Subject)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps = append(s.apps, a)
}

// DropApp forgets someone's.
func (s *Store) DropApp(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apps = slices.DeleteFunc(s.apps, func(a App) bool { return a.Who.Subject == subject })
}
