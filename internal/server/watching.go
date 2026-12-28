package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

func (s *Server) mine(ctx context.Context, p store.Person) ([]jellyfin.Watched, error) {
	a, err := s.films.Account(ctx, p.Subject)
	if err != nil {
		return nil, err
	}
	return s.films.Client.Watching(ctx, a.ID)
}

// watching is what the person's own Jellyfin apps play, for a party to go on with.
func (s *Server) watching(w http.ResponseWriter, r *http.Request) {
	type app struct {
		Screen   string     `json:"screen"`
		App      string     `json:"app"`
		Media    room.Media `json:"media"`
		Position float64    `json:"position"`
	}
	out := []app{}
	if s.films != nil {
		list, err := s.mine(r.Context(), person(r))
		if err != nil && !errors.Is(err, jellyfin.ErrNone) {
			s.log.Info("ask what someone watches", "error", err)
		}
		for _, x := range list {
			out = append(out, app{x.Name, x.App, x.Item.Media(s.cfg.JellyfinPublic), x.At})
		}
	}
	reply(w, http.StatusOK, map[string]any{"watching": out})
}

// take makes the party go on with what the person watches in one of their apps,
// and puts that app in it. The app loads again, at the same place.
func (s *Server) take(ctx context.Context, id string, x *room.Room, p store.Person, screen string) error {
	list, err := s.mine(ctx, p)
	if err != nil {
		return err
	}
	for _, w := range list {
		if w.Name != screen {
			continue
		}
		if err := x.Take(p.Subject, w.Item.Media(s.cfg.JellyfinPublic), w.At, !w.Paused); err != nil {
			return err
		}
		s.films.Choose(ctx, id, x, p.Subject, p.Name, w.Name)
		return nil
	}
	return jellyfin.ErrNone
}

// tested is how the test of the person's own player goes.
func (s *Server) tested(w http.ResponseWriter, r *http.Request) {
	if s.films != nil {
		if t, ok := s.films.Tested(person(r).Subject); ok {
			reply(w, http.StatusOK, t)
			return
		}
	}
	fail(w, http.StatusNotFound, "No test was made.")
}
