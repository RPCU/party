package server

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/RPCU/party/internal/discord"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

const maxThen = 50 // links queued at once

var (
	memberID = regexp.MustCompile(`^[A-Za-z0-9-]{8,40}$`)
	itemID   = regexp.MustCompile(`^[0-9a-fA-F-]{32,36}$`)
)

// me is the home page: who you are, your parties and your programs.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	type party struct {
		ID     string      `json:"id"`
		Name   string      `json:"name"`
		Media  *room.Media `json:"media"`
		People []string    `json:"people"`
		Here   bool        `json:"here"`
		Mine   bool        `json:"mine"`
	}
	p, parties := person(r), []party{}
	for id, x := range s.store.Parties() {
		st := x.State()
		v := party{ID: id, Name: st.Name, Media: st.Media, People: []string{}, Mine: st.Host == p.Subject}
		for _, m := range st.Members {
			v.Here = v.Here || m.User == p.Subject
			if !slices.Contains(v.People, m.Name) {
				v.People = append(v.People, m.Name)
			}
		}
		if v.Here || v.Mine {
			parties = append(parties, v)
		}
	}
	slices.SortFunc(parties, func(a, b party) int {
		return cmp.Or(len(b.People)-len(a.People), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	reply(w, http.StatusOK, map[string]any{
		"id": p.Subject, "name": p.Name, "demo": s.cfg.Demo, "jellyfin": s.films != nil, "jellyfinUrl": s.cfg.JellyfinPublic,
		"discord": s.discord != nil,
		"url":     s.cfg.PublicURL, "parties": parties, "devices": s.store.Devices(p.Subject),
	})
}

type wanted struct {
	Link string `json:"link"`
	Item string `json:"item"`
}

// find turns what someone asked for into something to play, or answers why not.
func (s *Server) find(w http.ResponseWriter, r *http.Request, in wanted) ([]room.Media, bool) {
	if id, ok := media.Film(in.Link); ok && s.films != nil {
		in.Item = id
	}
	if in.Item != "" {
		list, err := s.film(r.Context(), person(r), in.Item)
		if err != nil {
			fail(w, http.StatusBadRequest, "Jellyfin doesn't have this one for you.")
		}
		return list, err == nil
	}
	m, err := s.youtube.Lookup(r.Context(), in.Link)
	switch {
	case errors.Is(err, media.ErrLink) && s.films != nil:
		fail(w, http.StatusBadRequest, "That isn't a YouTube link, or the link of a film or show's page in Jellyfin.")
	case errors.Is(err, media.ErrLink):
		fail(w, http.StatusBadRequest, "That isn't a YouTube or YouTube Music link.")
	case errors.Is(err, media.ErrGone):
		fail(w, http.StatusBadRequest, "YouTube doesn't let other sites play this one, or it doesn't exist.")
	case err != nil:
		fail(w, http.StatusBadGateway, "YouTube didn't answer. Try again.")
	}
	return []room.Media{m}, err == nil
}

// film is a film or an episode, or every episode of a show or a season.
func (s *Server) film(ctx context.Context, p store.Person, id string) ([]room.Media, error) {
	if s.films == nil || !itemID.MatchString(id) {
		return nil, jellyfin.ErrNone
	}
	a, err := s.films.Client.Account(ctx, s.cfg.Issuer, p.Subject)
	if err != nil {
		return nil, err
	}
	f, err := s.films.Client.Item(ctx, a.ID, id)
	list := []jellyfin.Found{f}
	if errors.Is(err, jellyfin.ErrNone) {
		list, err = s.films.Client.Episodes(ctx, a.ID, id)
	}
	if err == nil && len(list) == 0 {
		err = jellyfin.ErrNone
	}
	out := []room.Media{}
	for _, f := range list {
		out = append(out, f.Media(s.cfg.JellyfinPublic))
	}
	return out, err
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		wanted
		Name     string   `json:"name"`
		Position float64  `json:"position"` // where the first media starts
		Play     bool     `json:"play"`     // without waiting for a click
		Then     []string `json:"then"`     // YouTube links to queue after it
		Announce bool     `json:"announce"` // tell the Discord channel
	}
	if !read(w, r, &in) {
		return
	}
	p := person(r)
	var first []room.Media
	if in.Link != "" || in.Item != "" {
		var ok bool
		if first, ok = s.find(w, r, in.wanted); !ok {
			return
		}
	}
	x, id, err := s.store.NewParty(short(in.Name, p.Name+"'s party", 60), p.Subject)
	if errors.Is(err, store.ErrMany) {
		fail(w, http.StatusTooManyRequests, "You already have many parties. End one of them first.")
		return
	}
	if err != nil {
		fail(w, http.StatusTooManyRequests, "Too many parties are open. Try again later.")
		return
	}
	if first != nil {
		_, _ = x.Add(p.Subject, p.Name, first...)
		if in.Position > 0 {
			_ = x.Seek(p.Subject, in.Position)
		}
	}
	if in.Play {
		x.Begin()
	}
	if len(in.Then) > 0 {
		go s.queue(x, p, in.Then[:min(len(in.Then), maxThen)])
	}
	s.save()
	out := map[string]any{"id": id}
	if in.Announce {
		out["announced"] = s.announce(r.Context(), p, id, x.State(), len(in.Then))
	}
	reply(w, http.StatusOK, out)
}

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
	d := discord.Party{Name: st.Name, Host: p.Name, URL: s.cfg.PublicURL + "/p/" + id, More: len(st.Queue) + more}
	if m := st.Media; m != nil {
		d.Title, d.By, d.Art = m.Title, m.By, m.Art
	}
	if err := s.discord.Started(ctx, d); err != nil {
		s.log.Warn("tell Discord", "error", err)
		return false
	}
	return true
}

// queue adds many links, in their order. Those YouTube refuses are left out.
func (s *Server) queue(x *room.Room, p store.Person, links []string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	list, few := make([]room.Media, len(links)), make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, link := range links {
		wg.Go(func() {
			few <- struct{}{}
			defer func() { <-few }()
			if m, err := s.youtube.Lookup(ctx, link); err == nil {
				list[i] = m
			}
		})
	}
	wg.Wait()
	list = slices.DeleteFunc(list, func(m room.Media) bool { return m.ID == "" })
	_, _ = x.Add(p.Subject, p.Name, list...)
}

func (s *Server) party(w http.ResponseWriter, r *http.Request) *room.Room {
	x := s.store.Party(r.PathValue("id"))
	if x == nil {
		fail(w, http.StatusNotFound, "This party is over.")
	}
	return x
}

// end closes the party for everyone. Only its host can.
func (s *Server) end(w http.ResponseWriter, r *http.Request) {
	x := s.party(w, r)
	if x == nil {
		return
	}
	if x.State().Host != person(r).Subject {
		fail(w, http.StatusForbidden, "Only the host can end this party.")
		return
	}
	id := r.PathValue("id")
	s.store.End(id)
	s.hub.end(id)
	s.save()
	s.me(w, r)
}

// events joins the party and streams it. The member leaves with the connection.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	x := s.party(w, r)
	if x == nil {
		return
	}
	q, p, id := r.URL.Query(), person(r), r.PathValue("id")
	member := q.Get("member")
	if !memberID.MatchString(member) {
		fail(w, http.StatusBadRequest, "The page sent something unexpected. Reload it.")
		return
	}
	c := s.hub.open(id, member, p.Subject)
	if c == nil {
		fail(w, http.StatusTooManyRequests, "The party is open in too many places. Close some.")
		return
	}
	x.Join(member, p.Subject, p.Name, short(q.Get("device"), "Browser", 40), q.Get("plays") == "1")
	if s.store.Party(id) != x { // it ended just now, before this connection was known
		s.hub.end(id)
	}
	if s.films != nil {
		c.send("films", s.view(s.films.Seats(id), p.Subject))
	}
	s.hub.serve(w, r, c, func() bool { _, ok := s.who(r); return ok })
	time.AfterFunc(comeback, func() {
		if s.hub.drop(c) {
			x.Leave(member)
		}
	})
}

// do is every command of a page or a program.
func (s *Server) do(w http.ResponseWriter, r *http.Request) {
	x := s.party(w, r)
	if x == nil {
		return
	}
	var in struct {
		wanted
		Do       string  `json:"do"`
		Member   string  `json:"member"`
		Rev      int     `json:"rev"`
		Ready    bool    `json:"ready"`
		Length   float64 `json:"length"`
		Position float64 `json:"position"`
		Key      string  `json:"key"`
		On       bool    `json:"on"`
		Name     string  `json:"name"`
		Screen   string  `json:"screen"`
	}
	if !read(w, r, &in) {
		return
	}
	p, id := person(r), r.PathValue("id")
	mine := s.hub.owns(id, in.Member, p.Subject)
	if mine == nil {
		fail(w, http.StatusConflict, "Not connected to the party any more.")
		return
	}
	var err error
	out := map[string]any{}
	st := x.State()
	film := s.films != nil && st.Media != nil && st.Media.Kind == "jellyfin"
	switch in.Do {
	case "ready":
		x.Length(in.Member, in.Rev, in.Length)
		err = x.Report(in.Member, in.Rev, in.Ready)
	case "ended":
		if !film {
			err = x.Next(p.Subject, in.Rev, true)
		}
	case "leave":
		if s.hub.drop(mine) {
			close(mine.gone)
			x.Leave(in.Member)
		}
	case "play", "pause", "seek":
		if film {
			if err = x.May(p.Subject); err == nil {
				what := in.Do
				if what == "play" {
					what = "resume"
				}
				err = s.films.Control(r.Context(), id, x, what, max(0, min(in.Position, 24*3600)))
			}
			break
		}
		switch in.Do {
		case "play":
			err = x.Play(p.Subject)
		case "pause":
			err = x.Pause(p.Subject)
		default:
			err = x.Seek(p.Subject, in.Position)
		}
	case "next":
		err = x.Next(p.Subject, in.Rev, false)
	case "stop":
		err = x.Stop(p.Subject)
	case "add":
		list, ok := s.find(w, r, in.wanted)
		if !ok {
			return
		}
		out["found"] = len(list)
		out["added"], err = x.Add(p.Subject, p.Name, list...)
	case "clear":
		err = x.Clear(p.Subject)
	case "vote":
		err = x.Vote(p.Subject, in.Key)
	case "remove":
		err = x.Remove(p.Subject, in.Key)
	case "rename":
		err = x.Rename(p.Subject, short(in.Name, p.Name+"'s party", 60))
	case "share":
		err = x.Share(p.Subject, in.On)
	case "screen":
		if s.films != nil {
			s.films.Choose(r.Context(), id, x, p.Subject, p.Name, short(in.Screen, "", 80))
		}
	default:
		fail(w, http.StatusBadRequest, "The page sent something unexpected. Reload it.")
		return
	}
	switch {
	case err == nil:
		reply(w, http.StatusOK, out)
	case errors.Is(err, room.ErrNotAllowed):
		fail(w, http.StatusForbidden, "Only the host controls this party.")
	case errors.Is(err, room.ErrFull):
		fail(w, http.StatusConflict, "The queue is full.")
	case errors.Is(err, room.ErrNothing):
		fail(w, http.StatusConflict, "Nothing is playing.")
	case errors.Is(err, room.ErrUnknown):
		fail(w, http.StatusConflict, "Not connected to the party any more.")
	default:
		s.log.Warn("command failed", "do", in.Do, "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
	}
}

type films struct {
	Seats []jellyfin.Seat `json:"seats"`
	Mine  screens         `json:"mine"`
}

type screens struct {
	Status string   `json:"status"`
	Want   string   `json:"want"`
	Open   []screen `json:"open"`
}

type screen struct {
	Name string `json:"name"`
	App  string `json:"app"`
}

// view is what one person sees: everyone's status, and only their own apps.
func (s *Server) view(seats []jellyfin.Seat, user string) films {
	v := films{Seats: seats, Mine: screens{Status: "none", Open: []screen{}}}
	for _, x := range seats {
		if x.User != user {
			continue
		}
		v.Mine.Status, v.Mine.Want = x.Status, x.Want
		for _, d := range x.Devices {
			v.Mine.Open = append(v.Mine.Open, screen{d.Name, d.App})
		}
	}
	return v
}

func (s *Server) seats(id string, seats []jellyfin.Seat) {
	s.hub.each(id, func(c *stream) { c.send("films", s.view(seats, c.user)) })
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	if s.films == nil {
		fail(w, http.StatusNotFound, "Jellyfin isn't connected.")
		return
	}
	a, err := s.films.Client.Account(r.Context(), s.cfg.Issuer, person(r).Subject)
	if errors.Is(err, jellyfin.ErrNone) {
		fail(w, http.StatusConflict, "Sign in to Jellyfin once with your RPCU account, then search again.")
		return
	}
	var found []jellyfin.Found
	q := r.URL.Query()
	if series := q.Get("series"); err == nil && itemID.MatchString(series) {
		found, err = s.films.Client.Episodes(r.Context(), a.ID, series)
	} else if err == nil {
		found, err = s.films.Client.Search(r.Context(), a.ID, short(q.Get("q"), "a", 80))
	}
	if err != nil {
		s.log.Warn("search Jellyfin", "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
		return
	}
	type result struct {
		room.Media
		Series bool `json:"series"`
	}
	out := []result{}
	for _, f := range found {
		out = append(out, result{f.Media(s.cfg.JellyfinPublic), f.Type == "Series"})
	}
	reply(w, http.StatusOK, map[string]any{"found": out})
}
