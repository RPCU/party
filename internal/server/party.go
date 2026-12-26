package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

const maxHosted = 20 // parties per person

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
	}
	p, parties := person(r), []party{}
	for id, x := range s.store.Parties() {
		st := x.State()
		v := party{ID: id, Name: st.Name, Media: st.Media, People: []string{}}
		for _, m := range st.Members {
			v.Here = v.Here || m.User == p.Subject
			if !slices.Contains(v.People, m.Name) {
				v.People = append(v.People, m.Name)
			}
		}
		if v.Here || st.Host == p.Subject {
			parties = append(parties, v)
		}
	}
	slices.SortFunc(parties, func(a, b party) int {
		return cmp.Or(len(b.People)-len(a.People), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	reply(w, http.StatusOK, map[string]any{
		"id": p.Subject, "name": p.Name, "demo": s.cfg.Demo, "jellyfin": s.films != nil, "jellyfinUrl": s.cfg.JellyfinPublic,
		"url": s.cfg.PublicURL, "parties": parties, "devices": s.store.Devices(p.Subject),
	})
}

type wanted struct {
	Link string `json:"link"`
	Item string `json:"item"`
}

// find turns what someone asked for into a media, or answers why not.
func (s *Server) find(w http.ResponseWriter, r *http.Request, in wanted) (room.Media, bool) {
	if in.Item != "" {
		m, err := s.film(r.Context(), person(r), in.Item)
		if err != nil {
			fail(w, http.StatusBadRequest, "Jellyfin doesn't have this film for you.")
		}
		return m, err == nil
	}
	m, err := s.youtube.Lookup(r.Context(), in.Link)
	switch {
	case errors.Is(err, media.ErrLink):
		fail(w, http.StatusBadRequest, "That isn't a YouTube or YouTube Music link.")
	case errors.Is(err, media.ErrGone):
		fail(w, http.StatusBadRequest, "YouTube doesn't let other sites play this one, or it doesn't exist.")
	case err != nil:
		fail(w, http.StatusBadGateway, "YouTube didn't answer. Try again.")
	}
	return m, err == nil
}

func (s *Server) film(ctx context.Context, p store.Person, id string) (room.Media, error) {
	if s.films == nil || !itemID.MatchString(id) {
		return room.Media{}, jellyfin.ErrNone
	}
	a, err := s.films.Client.Account(ctx, s.cfg.Issuer, p.Subject)
	if err != nil {
		return room.Media{}, err
	}
	f, err := s.films.Client.Item(ctx, a.ID, id)
	return f.Media(s.cfg.JellyfinPublic), err
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		wanted
		Name     string  `json:"name"`
		Position float64 `json:"position"` // where the first media starts
	}
	if !read(w, r, &in) {
		return
	}
	p := person(r)
	hosted := 0
	for _, x := range s.store.Parties() {
		if x.State().Host == p.Subject {
			hosted++
		}
	}
	if hosted >= maxHosted {
		fail(w, http.StatusTooManyRequests, "You already have many parties. Use one of them.")
		return
	}
	var first *room.Media
	if in.Link != "" || in.Item != "" {
		m, ok := s.find(w, r, in.wanted)
		if !ok {
			return
		}
		first = &m
	}
	x, id, err := s.store.NewParty(short(in.Name, p.Name+"'s party", 60), p.Subject)
	if err != nil {
		fail(w, http.StatusTooManyRequests, "Too many parties are open. Try again later.")
		return
	}
	if first != nil {
		_ = x.Add(p.Subject, p.Name, *first)
		if in.Position > 0 {
			_ = x.Seek(p.Subject, in.Position)
		}
	}
	s.save()
	reply(w, http.StatusOK, map[string]string{"id": id})
}

func (s *Server) party(w http.ResponseWriter, r *http.Request) *room.Room {
	x := s.store.Party(r.PathValue("id"))
	if x == nil {
		fail(w, http.StatusNotFound, "This party is over.")
	}
	return x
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
	if s.films != nil {
		c.send("films", s.view(s.films.Seats(id), p.Subject))
	}
	s.hub.serve(w, r, c)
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
	case "add":
		if m, ok := s.find(w, r, in.wanted); ok {
			err = x.Add(p.Subject, p.Name, m)
			break
		}
		return
	case "vote":
		err = x.Vote(p.Subject, in.Key)
	case "remove":
		err = x.Remove(p.Subject, in.Key)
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
		reply(w, http.StatusOK, map[string]string{})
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
