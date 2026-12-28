package store

import (
	"crypto/rand"
	"slices"
	"time"

	"github.com/RPCU/party/internal/room"
)

const (
	remember    = 365 * 24 * time.Hour
	sameEvening = 6 * time.Hour // a longer break makes another evening
	maxEvenings = 5000
	maxWatched  = 100 // in one evening
)

// Watched is something that was played, and how far.
type Watched struct {
	room.Media
	At float64 `json:"at"`
}

// Evening is what people watched together. Only they can see it.
type Evening struct {
	// ID is its own: the party's is an invitation.
	ID     string       `json:"id"`
	Party  string       `json:"party"`
	Name   string       `json:"name"`
	People []room.Guest `json:"people"`
	Media  []Watched    `json:"media"`
	Began  time.Time    `json:"began"`
	Last   time.Time    `json:"last"`
}

func (e *Evening) has(user string) bool {
	return slices.ContainsFunc(e.People, func(g room.Guest) bool { return g.User == user })
}

func (e *Evening) copy() Evening {
	c := *e
	c.People, c.Media = slices.Clone(e.People), slices.Clone(e.Media)
	return c
}

// Watch notes that people watch something in a party, now at a position.
func (s *Store) Watch(party, name string, people []room.Guest, m room.Media, at float64) {
	if len(people) < 2 { // alone isn't together
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.evenings = slices.DeleteFunc(s.evenings, func(e Evening) bool { return now.Sub(e.Last) > remember })
	i := slices.IndexFunc(s.evenings, func(e Evening) bool { return e.Party == party && now.Sub(e.Last) < sameEvening })
	if i < 0 {
		if len(s.evenings) >= maxEvenings {
			s.evenings = s.evenings[1:]
		}
		s.evenings = append(s.evenings, Evening{ID: rand.Text(), Party: party, Began: now})
		i = len(s.evenings) - 1
	}
	e := &s.evenings[i]
	e.Name, e.Last = name, now
	for _, p := range people {
		if !e.has(p.User) {
			e.People = append(e.People, p)
		}
	}
	if n := len(e.Media); n > 0 && e.Media[n-1].Kind == m.Kind && e.Media[n-1].ID == m.ID {
		e.Media[n-1].At = at
		return
	}
	if len(e.Media) >= maxWatched {
		e.Media = e.Media[1:]
	}
	e.Media = append(e.Media, Watched{m, at})
}

// History is what someone watched with others, the latest first.
func (s *Store) History(user string, most int) []Evening {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Evening{}
	for i := range s.evenings {
		if s.evenings[i].has(user) {
			out = append(out, s.evenings[i].copy())
		}
	}
	slices.SortFunc(out, func(a, b Evening) int { return b.Last.Compare(a.Last) })
	return out[:min(len(out), most)]
}

// Evening is one of someone's own.
func (s *Store) Evening(user, id string) (Evening, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.evenings {
		if e := &s.evenings[i]; e.ID == id && e.has(user) {
			return e.copy(), true
		}
	}
	return Evening{}, false
}

// ForgetEvening takes someone out of one: it is gone for them, and once for all
// but one person, for good.
func (s *Store) ForgetEvening(user, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.evenings {
		if e := &s.evenings[i]; e.ID == id {
			e.People = slices.DeleteFunc(e.People, func(g room.Guest) bool { return g.User == user })
		}
	}
	s.evenings = slices.DeleteFunc(s.evenings, func(e Evening) bool { return len(e.People) == 0 })
}
