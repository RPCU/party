package server

import (
	"context"
	"errors"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

// asked is the media a party was last given the next episode for: whoever
// removes that episode doesn't get it back.
type asked struct {
	media string
	retry time.Time
}

// keepNext queues the next episode of what plays, until ctx ends.
func (s *Server) keepNext(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	done := map[string]asked{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.suggest(ctx, now, done)
		}
	}
}

func (s *Server) suggest(ctx context.Context, now time.Time, done map[string]asked) {
	parties := s.store.Parties()
	for id := range done {
		if parties[id] == nil {
			delete(done, id)
		}
	}
	for id, x := range parties {
		st := x.State()
		if st.Media == nil || st.Media.Kind != "jellyfin" {
			delete(done, id)
			continue
		}
		was := done[id]
		if was.media == st.Media.ID || now.Before(was.retry) {
			continue
		}
		if len(st.Queue) == 0 {
			next, err := s.after(ctx, st)
			if err != nil && !errors.Is(err, jellyfin.ErrNone) {
				s.log.Info("find the next episode", "error", err)
				done[id] = asked{was.media, now.Add(time.Minute)}
				continue
			}
			if err == nil {
				x.Suggest(st.Media.ID, next)
			}
			s.log.Info("next episode", "found", err == nil)
		}
		done[id] = asked{media: st.Media.ID}
	}
}

// after is the next episode for the host, or else for someone who is there.
func (s *Server) after(ctx context.Context, st room.State) (room.Media, error) {
	people := []string{st.Host}
	for _, m := range st.Members {
		people = append(people, m.User)
	}
	for _, user := range people {
		a, err := s.films.Client.Account(ctx, s.cfg.Issuer, user)
		if errors.Is(err, jellyfin.ErrNone) {
			continue // never signed in to Jellyfin
		}
		if err != nil {
			return room.Media{}, err
		}
		f, err := s.films.Client.After(ctx, a.ID, st.Media.ID, st.Media.By)
		if errors.Is(err, jellyfin.ErrNone) {
			continue
		}
		return f.Media(s.cfg.JellyfinPublic), err
	}
	return room.Media{}, jellyfin.ErrNone
}
