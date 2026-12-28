package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

// seen is how much of a film counts as all of it: the rest is credits.
const seen = 0.92

// keepHistory notes who watches what together, until ctx ends.
func (s *Server) keepHistory(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s.noteHistory()
	}
}

func (s *Server) noteHistory() {
	for id, x := range s.store.Parties() {
		st := x.State()
		if st.Media == nil || !st.Running {
			continue
		}
		people, known := []room.Guest{}, map[string]bool{}
		add := func(user, name string) {
			if !known[user] {
				known[user] = true
				people = append(people, room.Guest{User: user, Name: name})
			}
		}
		if st.Media.Kind == "jellyfin" {
			if s.films == nil {
				continue
			}
			for _, seat := range s.films.Seats(id) {
				if seat.Status == "joined" {
					add(seat.User, seat.Name)
				}
			}
		} else {
			for _, m := range st.Members {
				if m.State != "watching" {
					add(m.User, m.Name)
				}
			}
		}
		s.store.Watch(id, st.Name, people, *st.Media, x.Position())
	}
}

type evening struct {
	ID    string       `json:"id"`
	Name  string       `json:"name"`
	With  []string     `json:"with"`
	Media []room.Media `json:"media"`
	Last  int64        `json:"last"`
	Began int64        `json:"began"`
}

// history is what someone watched, and with whom.
func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	me, out := person(r).Subject, []evening{}
	for _, e := range s.store.History(me, 30) {
		v := evening{ID: e.ID, Name: e.Name, With: []string{}, Media: []room.Media{}, Last: e.Last.UnixMilli(), Began: e.Began.UnixMilli()}
		for _, p := range e.People {
			if p.User != me {
				v.With = append(v.With, p.Name)
			}
		}
		for _, m := range e.Media {
			v.Media = append(v.Media, m.Media)
		}
		out = append(out, v)
	}
	reply(w, http.StatusOK, map[string]any{"history": out})
}

// forget takes an evening out of someone's own history.
func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	s.store.ForgetEvening(person(r).Subject, r.PathValue("id"))
	s.save()
	s.history(w, r)
}

// again makes a party that goes on where an evening stopped, or with the next
// episode, and asks the same people to come.
func (s *Server) again(w http.ResponseWriter, r *http.Request) {
	p := person(r)
	e, ok := s.store.Evening(p.Subject, r.PathValue("id"))
	if !ok || len(e.Media) == 0 {
		fail(w, http.StatusNotFound, "This evening isn't in your history any more.")
		return
	}
	last := e.Media[len(e.Media)-1]
	m, at := last.Media, last.At
	if m.Length > 0 && at > m.Length*seen {
		at = 0
		if m.Kind == "jellyfin" {
			next, err := s.following(r.Context(), p.Subject, m)
			switch {
			case errors.Is(err, jellyfin.ErrNoAccount):
				noAccount(w)
				return
			case errors.Is(err, jellyfin.ErrNone):
				fail(w, http.StatusConflict, "You finished it: Jellyfin has no episode after this one.")
				return
			case err != nil:
				s.log.Warn("find the next episode", "error", err)
				fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
				return
			}
			m = next
		}
	}
	x, id, err := s.store.NewParty(short(e.Name, p.Name+"'s party", 60), p.Subject)
	if err != nil {
		fail(w, http.StatusTooManyRequests, "You already have many parties. End one of them first.")
		return
	}
	_, _ = x.Add(p.Subject, p.Name, m)
	if at > 0 {
		_ = x.Seek(p.Subject, at)
	}
	others := []room.Guest{}
	for _, g := range e.People {
		if g.User != p.Subject {
			others = append(others, g)
		}
	}
	x.Invite(others)
	s.save()
	reply(w, http.StatusOK, map[string]any{"id": id})
}

// following is the episode after m, for someone.
func (s *Server) following(ctx context.Context, user string, m room.Media) (room.Media, error) {
	if s.films == nil {
		return room.Media{}, jellyfin.ErrNone
	}
	a, err := s.films.Account(ctx, user)
	if err != nil {
		return room.Media{}, err
	}
	f, err := s.films.Client.After(ctx, a.ID, m.ID, m.By)
	if err != nil {
		return room.Media{}, err
	}
	return f.Media(s.cfg.JellyfinPublic), nil
}
