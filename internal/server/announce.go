package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/RPCU/party/internal/discord"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

// posted remembers who told Discord about a party lately.
type posted struct {
	mu   sync.Mutex
	last map[string]time.Time
}

const quiet = time.Minute // between two messages of the same person

// may says whether user can post now, and counts it.
func (d *posted) may(user string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	maps.DeleteFunc(d.last, func(_ string, at time.Time) bool { return now.Sub(at) >= quiet })
	if _, recent := d.last[user]; recent {
		return false
	}
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	d.last[user] = now
	return true
}

// announce posts the invitation and says whether it arrived. The party goes on
// without it.
func (s *Server) announce(ctx context.Context, p store.Person, id string, st room.State, more int) bool {
	if s.discord == nil || !s.posted.may(p.Subject, time.Now()) {
		return false
	}
	d := s.message(p.Name, id, st)
	d.More += more
	m, err := s.discord.Started(ctx, d)
	if err != nil {
		s.log.Warn("tell Discord", "error", err)
		return false
	}
	s.store.SetPost(id, store.Post{Message: m, Shown: d})
	s.save()
	return true
}

func (s *Server) message(host, id string, st room.State) discord.Party {
	d := discord.Party{Name: st.Name, Host: host, URL: s.cfg.PublicURL + "/p/" + id, More: len(st.Queue)}
	if st.Starts > 0 {
		d.Starts, d.Soon = st.Starts, time.Until(time.UnixMilli(st.Starts)) <= reminder
		names := []string{}
		for _, g := range st.Going {
			names = append(names, g.Name)
		}
		if n := len(names); n > 12 {
			names = append(names[:12], fmt.Sprintf("%d more", n-12))
		}
		d.Coming = strings.Join(names, ", ")
	}
	if m := st.Media; m != nil {
		d.Title, d.By, d.Art = m.Title, m.By, m.Art
	}
	if len(st.Queue) > 0 {
		d.Next = st.Queue[0].Title
		d.More--
	}
	return d
}

const (
	reminder = 15 * time.Minute // before a planned party
	refresh  = 3 * time.Second  // Discord allows more, but a skipped song needs no message
	patience = time.Minute      // after Discord refused
	giveUp   = 10               // tries to delete the message of a party that is over
)

type trouble struct {
	until time.Time
	tries int
}

// keepPosts makes the messages say what their parties play, until ctx ends, and
// deletes them with their parties.
func (s *Server) keepPosts(ctx context.Context) {
	tick := time.NewTicker(refresh)
	defer tick.Stop()
	troubles := map[string]trouble{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.refreshPosts(ctx, now, troubles)
		}
	}
}

func (s *Server) refreshPosts(ctx context.Context, now time.Time, troubles map[string]trouble) {
	for id, p := range s.store.Posts() {
		x, d, bad := s.store.Party(id), p.Shown, troubles[id]
		if x != nil {
			d = s.message(d.Host, id, x.State())
			if d == p.Shown || s.discord == nil {
				continue
			}
		}
		if now.Before(bad.until) {
			continue
		}
		// Nobody hears of a message that only changes: the reminder is a new one.
		if x != nil && d.Soon && !p.Shown.Soon {
			m, err := s.discord.Started(ctx, d)
			if err != nil {
				s.log.Warn("remind on Discord", "error", err)
				troubles[id] = trouble{now.Add(patience), bad.tries + 1}
				continue
			}
			s.store.SetPost(id, store.Post{Message: m, Shown: d})
			delete(troubles, id)
			if err := s.discord.Delete(ctx, p.Message); err != nil && !errors.Is(err, discord.ErrGone) {
				s.log.Warn("delete the message before the reminder", "error", err)
			}
			continue
		}
		err := discord.ErrGone // Discord was switched off
		switch {
		case s.discord == nil:
		case x == nil:
			err = s.discord.Delete(ctx, p.Message)
		default:
			err = s.discord.Update(ctx, p.Message, d)
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && x != nil:
			s.store.SetPost(id, store.Post{Message: p.Message, Shown: d})
			delete(troubles, id)
		case err == nil, errors.Is(err, discord.ErrGone), x == nil && bad.tries >= giveUp:
			s.store.DropPost(id)
			delete(troubles, id)
		default:
			if bad.tries == 0 {
				s.log.Warn("update the Discord message", "error", err)
			}
			troubles[id] = trouble{now.Add(patience), bad.tries + 1}
		}
	}
}
