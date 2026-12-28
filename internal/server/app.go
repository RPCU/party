package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

// whose finds who has a Jellyfin account here. Jellyfin vouches for the account.
func (s *Server) whose(ctx context.Context, account, name string) (store.Person, error) {
	p := store.Person{Name: name, Username: name}
	if s.cfg.HasOpenID() {
		subject, err := s.films.Client.Subject(ctx, s.cfg.Issuer, account)
		if err != nil && !errors.Is(err, jellyfin.ErrNone) {
			return p, err
		}
		if err != nil {
			subject, _ = s.store.Owner(account)
		}
		p.Subject = subject
	}
	if p.Subject == "" && s.cfg.HasJellyfin() {
		p.Subject = jellyfin.Subject(account)
		s.store.SetJellyfin(p.Subject, jellyfin.Account{ID: account, Name: name})
	}
	if p.Subject == "" || s.store.Cut(p.Subject) {
		return p, jellyfin.ErrNoAccount
	}
	return p, nil
}

// app does what someone asks for in Jellyfin's own pages: the plugin there tells
// who it is, with the bridge's key. The app they use joins without our page.
func (s *Server) app(w http.ResponseWriter, r *http.Request) {
	if s.films == nil || !s.films.Client.Is(r.Header.Get("X-Party-Key")) {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Account  string `json:"account"`
		Name     string `json:"name"`
		Screen   string `json:"screen"`
		Session  string `json:"session"`
		Item     string `json:"item"`
		Party    string `json:"party"`
		Open     bool   `json:"open"`
		Announce bool   `json:"announce"`
		Starts   int64  `json:"starts"`
	}
	if !read(w, r, &in) {
		return
	}
	p, err := s.whose(r.Context(), in.Account, short(in.Name, "Someone", 60))
	if errors.Is(err, jellyfin.ErrNoAccount) {
		// Our page helps from there, with the film already filled in.
		reply(w, http.StatusConflict, map[string]string{
			"error": "RPCU Party doesn't know your Jellyfin account yet.", "url": s.cfg.PublicURL + "/?" + url.Values{"film": {in.Item}}.Encode(),
		})
		return
	}
	if err != nil {
		s.log.Warn("find who uses Jellyfin", "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
		return
	}
	what := r.PathValue("what")
	if what == "list" {
		own, open := s.parties(p.Subject)
		reply(w, http.StatusOK, map[string]any{"parties": own, "open": open, "discord": s.discord != nil})
		return
	}
	at, ok := planned(in.Starts)
	if in.Starts != 0 && !ok {
		fail(w, http.StatusBadRequest, badTime)
		return
	}
	var x *room.Room
	if what != "start" {
		if x = s.store.Party(in.Party); x == nil {
			fail(w, http.StatusNotFound, "This party is over.")
			return
		}
	}
	var list []room.Media
	if what != "join" {
		if list, err = s.film(r.Context(), p, in.Item); err != nil {
			fail(w, http.StatusBadRequest, "Jellyfin doesn't have this one for you.")
			return
		}
	}
	id := in.Party
	out := map[string]any{}
	switch what {
	case "start":
		if x, id, err = s.store.NewParty(short(p.Name+"'s party", "Party", 60), p.Subject); err != nil {
			fail(w, http.StatusTooManyRequests, "You already have many parties. End one of them first.")
			return
		}
		_ = x.Reveal(p.Subject, in.Open)
		_, _ = x.Add(p.Subject, p.Name, list...)
		if in.Starts != 0 {
			_ = x.Plan(p.Subject, at)
			_ = x.Coming(p.Subject, p.Name, true)
		} else {
			x.Begin() // they are in their app: there is no other button to press
			s.sitIn(r.Context(), id, x, p, in.Screen, in.Session)
		}
		if in.Announce {
			out["announced"] = s.announce(r.Context(), p, id, x.State(), 0)
		}
	case "add":
		if out["added"], err = x.Add(p.Subject, p.Name, list...); err != nil {
			fail(w, http.StatusConflict, "The queue is full.")
			return
		}
	case "join":
		s.sitIn(r.Context(), id, x, p, in.Screen, in.Session)
	default:
		http.NotFound(w, r)
		return
	}
	s.save()
	st := x.State()
	out["name"], out["starts"], out["url"] = st.Name, st.Starts, s.cfg.PublicURL+"/p/"+id
	reply(w, http.StatusOK, out)
}

// member is the one that stands for someone's app.
func member(subject string) string { return "app-" + subject }

// sitIn puts someone's app in a party. They count as there while the app is.
func (s *Server) sitIn(ctx context.Context, id string, x *room.Room, p store.Person, screen, session string) {
	for _, a := range s.store.Apps() {
		if y := s.store.Party(a.Party); a.Who.Subject == p.Subject && a.Party != id && y != nil {
			y.Leave(member(p.Subject))
		}
	}
	screen = short(screen, "Jellyfin", 80)
	x.Join(member(p.Subject), p.Subject, p.Name, screen, false)
	s.films.ChooseSession(ctx, id, x, p.Subject, p.Name, screen, session)
	s.store.SetApp(store.App{Party: id, Who: p, Screen: screen})
}

const (
	absent  = 90 * time.Second // an app that closed may come back
	gone    = 15 * time.Second // its owner left with it
	pausing = 3 * time.Hour    // its owner closed the film, and may go on later
)

// keepApps lets go of people whose app left the party, until ctx ends. After a
// restart it puts the apps back first.
func (s *Server) keepApps(ctx context.Context) {
	last := map[string]time.Time{}
	for _, a := range s.store.Apps() {
		if x := s.store.Party(a.Party); x != nil {
			x.Join(member(a.Who.Subject), a.Who.Subject, a.Who.Name, a.Screen, false)
			s.films.Choose(ctx, a.Party, x, a.Who.Subject, a.Who.Name, a.Screen)
			x.Begin()
		}
	}
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.checkApps(now, last)
		}
	}
}

func (s *Server) checkApps(now time.Time, last map[string]time.Time) {
	for _, a := range s.store.Apps() {
		who, x := a.Who.Subject, s.store.Party(a.Party)
		status := ""
		for _, seat := range s.films.Seats(a.Party) {
			if seat.User == who {
				status = seat.Status
			}
		}
		key := a.Party + "/" + who
		if last[key].IsZero() || status == "joined" {
			last[key] = now
		}
		limit := absent
		if status == "left" || status == "none" {
			limit = gone
		} else if status == "shut" {
			limit = pausing
		}
		if x != nil && now.Sub(last[key]) < limit && !s.store.Cut(who) {
			continue
		}
		delete(last, key)
		s.store.DropApp(who)
		if x != nil {
			x.Leave(member(who))
		}
	}
}
