package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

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

type card struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Media  *room.Media `json:"media"`
	People []string    `json:"people"`
	Here   bool        `json:"here"`
	Mine   bool        `json:"mine"`
	Starts int64       `json:"starts,omitempty"`
	Coming []string    `json:"coming"`
	Going  bool        `json:"going"`
	// Invited is set when someone asked this person to come.
	Invited bool `json:"invited"`
}

// planned reads a time to begin at. It must be ahead, and not for ever.
func planned(ms int64) (time.Time, bool) {
	t := time.UnixMilli(ms)
	d := time.Until(t)
	return t, d > 0 && d <= 90*24*time.Hour
}

const badTime = "Choose a time ahead, within three months."

// parties are someone's own ones, and the others that are open to everyone.
func (s *Server) parties(who string) (own, open []card) {
	own, open = []card{}, []card{}
	for id, x := range s.store.Parties() {
		st := x.State()
		v := card{ID: id, Name: st.Name, Media: st.Media, People: []string{}, Mine: st.Host == who, Starts: st.Starts, Coming: []string{}}
		for _, g := range st.Going {
			v.Going = v.Going || g.User == who
			v.Coming = append(v.Coming, g.Name)
		}
		v.Invited = slices.ContainsFunc(st.Invited, func(g room.Guest) bool { return g.User == who })
		for _, m := range st.Members {
			v.Here = v.Here || m.User == who
			if !slices.Contains(v.People, m.Name) {
				v.People = append(v.People, m.Name)
			}
		}
		switch {
		case v.Here || v.Mine || v.Invited || (v.Going && (v.Starts > 0 || len(v.People) > 0)):
			own = append(own, v)
		case st.Open && (len(v.People) > 0 || v.Starts > 0):
			open = append(open, v)
		}
	}
	for _, l := range [][]card{own, open} {
		slices.SortFunc(l, func(a, b card) int {
			return cmp.Or(len(b.People)-len(a.People), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
	}
	return own, open
}

// list is what the home page asks for again and again.
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	own, open := s.parties(person(r).Subject)
	reply(w, http.StatusOK, map[string]any{"parties": own, "open": open})
}

// me is the home page: who you are, your parties and your programs.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := person(r)
	own, open := s.parties(p.Subject)
	// Only a linked account can be unlinked: not the one someone signs in with.
	linked, _ := s.store.Jellyfin(p.Subject)
	if jellyfin.IsSubject(p.Subject) {
		linked.Name = ""
	}
	reply(w, http.StatusOK, map[string]any{
		"linked": linked.Name,
		"id":     p.Subject, "name": p.Name, "demo": s.cfg.Demo, "jellyfin": s.films != nil, "jellyfinUrl": s.cfg.JellyfinPublic,
		"discord": s.discord != nil,
		"url":     s.cfg.PublicURL, "parties": own, "open": open, "devices": s.store.Devices(p.Subject),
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
		switch {
		case errors.Is(err, jellyfin.ErrNoAccount):
			noAccount(w)
		case err != nil:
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
	a, err := s.films.Account(ctx, p.Subject)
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
		Open     bool     `json:"open"`     // everyone signed in can see it
		Starts   int64    `json:"starts"`   // when it begins, if planned
	}
	if !read(w, r, &in) {
		return
	}
	starts, ok := planned(in.Starts)
	if in.Starts != 0 && !ok {
		fail(w, http.StatusBadRequest, badTime)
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
	if in.Starts != 0 {
		_ = x.Plan(p.Subject, starts)
		_ = x.Coming(p.Subject, p.Name, true)
	}
	if in.Open {
		_ = x.Reveal(p.Subject, true)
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
	s.chat.keep(func(id string) bool { return s.store.Party(id) != nil })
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
	if !memberID.MatchString(member) || strings.HasPrefix(member, "app-") { // see sitIn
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
	s.chat.catchUp(id, func(all []line) { c.send("chat", all) })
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
		Starts   int64   `json:"starts"`
		Index    int     `json:"index"`
		Text     string  `json:"text"`
		Line     int64   `json:"line"`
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
		if film && st.Starts == 0 {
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
	case "open":
		err = x.Reveal(p.Subject, in.On)
	case "plan":
		var at time.Time // now
		if in.Starts != 0 {
			var ok bool
			if at, ok = planned(in.Starts); !ok {
				fail(w, http.StatusBadRequest, badTime)
				return
			}
		}
		err = x.Plan(p.Subject, at)
	case "coming":
		err = x.Coming(p.Subject, p.Name, in.On)
	case "react":
		if !slices.Contains(reactions, in.Name) {
			fail(w, http.StatusBadRequest, "The page sent something unexpected. Reload it.")
			return
		}
		if mine.maySpeak() {
			s.hub.each(id, func(c *stream) { c.add("react", map[string]string{"emoji": in.Name, "name": p.Name}) })
			if film {
				s.films.React(id, in.Name, p.Name)
			}
		}
	case "say":
		text := words(in.Text)
		if text == "" {
			fail(w, http.StatusBadRequest, "Write something first.")
			return
		}
		err = s.chat.say(id, write(p, text, st, x.Position()), time.Now(), func(l line) { s.hub.each(id, func(c *stream) { c.add("say", l) }) })
	case "unsay":
		err = s.chat.unsay(id, in.Line, p.Subject, st.Host == p.Subject, func() {
			s.hub.each(id, func(c *stream) { c.add("unsay", map[string]int64{"id": in.Line}) })
		})
	case "fix":
		out["now"] = film && s.films.Fix(id, x, p.Subject) && st.Running
	case "track":
		if !film || (in.Key != "audio" && in.Key != "subtitles") || in.Index < -1 {
			err = jellyfin.ErrNone
			break
		}
		err = s.films.Track(r.Context(), id, p.Subject, in.Key, in.Index)
	case "take":
		if s.films == nil {
			fail(w, http.StatusNotFound, "Jellyfin isn't connected.")
			return
		}
		err = s.take(r.Context(), id, x, p, in.Screen)
	case "test":
		if !film {
			err = jellyfin.ErrNone
			break
		}
		err = s.films.Test(r.Context(), id, x, p.Subject, p.Name, short(in.Screen, "", 80))
	case "browser":
		// What the page found of its own browser: a few plain words, or nothing.
		if why := short(in.Text, "", 40); film && reason.MatchString(why) {
			s.films.Browser(id, x, p.Subject, p.Name, why)
		}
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
	case errors.Is(err, errFast):
		fail(w, http.StatusTooManyRequests, "That was fast. Wait a few seconds.")
	case errors.Is(err, errGone):
		fail(w, http.StatusNotFound, "That message is gone already.")
	case errors.Is(err, room.ErrFull):
		fail(w, http.StatusConflict, "The queue is full.")
	case errors.Is(err, room.ErrNothing):
		fail(w, http.StatusConflict, "Nothing is playing.")
	case errors.Is(err, room.ErrPlanned):
		fail(w, http.StatusForbidden, "Only the host can start it early.")
		return
	case errors.Is(err, room.ErrBusy):
		fail(w, http.StatusConflict, "The party plays something already.")
	case errors.Is(err, jellyfin.ErrBusy):
		fail(w, http.StatusConflict, "A test is running already.")
	case errors.Is(err, jellyfin.ErrPlaying):
		fail(w, http.StatusConflict, "The party is on. Test your player before it starts, or in a pause.")
	case errors.Is(err, jellyfin.ErrNone) && in.Do == "test":
		fail(w, http.StatusConflict, "That app isn't open any more. Open it, then try again.")
	case errors.Is(err, jellyfin.ErrNone):
		fail(w, http.StatusConflict, "That app doesn't play anything any more.")
	case errors.Is(err, room.ErrUnknown):
		fail(w, http.StatusConflict, "Not connected to the party any more.")
	default:
		s.log.Warn("command failed", "do", in.Do, "error", err)
		fail(w, http.StatusBadGateway, "Jellyfin didn't answer. Try again.")
	}
}

// reactions are what the page offers.
var reactions = []string{"😂", "😱", "❤️", "👏", "😢", "🔥"}

// tracks are what someone can hear and read in their own app.
func (s *Server) tracks(w http.ResponseWriter, r *http.Request) {
	if s.party(w, r) == nil {
		return
	}
	t := jellyfin.Tracks{}
	if s.films != nil {
		var err error
		if t, err = s.films.Tracks(r.Context(), r.PathValue("id"), person(r).Subject); err != nil && !errors.Is(err, jellyfin.ErrNone) {
			s.log.Info("ask for the tracks of an app", "error", err)
		}
	}
	reply(w, http.StatusOK, t)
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
	a, err := s.films.Account(r.Context(), person(r).Subject)
	if errors.Is(err, jellyfin.ErrNoAccount) {
		noAccount(w)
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

// reason is what a page may say of its browser: "10-bit HEVC video" and the like.
var reason = regexp.MustCompile(`^[A-Za-z0-9 .-]*$`)
