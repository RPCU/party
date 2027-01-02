package jellyfin

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RPCU/party/internal/room"
)

const (
	// A group that waits this long is told to go on: whoever is late catches up.
	stuck = 12 * time.Second
	// After someone pressed play, less patience: some apps only start on the
	// second request.
	eager = 4 * time.Second
	// An app that leaves this soon after a new film began didn't mean it.
	settling = 10 * time.Second
	closing  = 3 * time.Second // a film that is gone this long was closed
	// An app this far from its group, twice in a row, is put back in place: apps
	// correct less than that by themselves.
	astray = 3.0
	// How long an app has to get there, and how often it is helped in one film: a
	// connection that is too slow would only get worse.
	recovery  = 15 * time.Second
	maxNudges = 6
	// How long everyone waits, once the film runs, for an app that loads or opens
	// the film again, and how often for the same person in one film.
	patience = 20 * time.Second
	maxWaits = 3
)

// Seat is a person and the app they watch in.
type Seat struct {
	User string `json:"user"`
	Name string `json:"name"`
	// Want is a device's name, or nothing.
	Want string `json:"-"`
	// Device is the app in use.
	Device string `json:"device"`
	// Status is none (no app chosen), account (never signed in to Jellyfin),
	// waiting (the app isn't open yet), open, joined, left (in the app itself),
	// shut (its owner closed the film, and was alone: the party is paused) or
	// denied (this account can't see the film).
	Status string `json:"status"`
	// Health tells how a joined app does: sync, late, loading, stuck or helping
	// (it was told to get back in place). Behind is how late it is, in seconds;
	// less than zero is ahead.
	Health string `json:"health,omitempty"`
	Behind int    `json:"behind,omitempty"`
	// Slow is a joined app that Jellyfin converts for, slower than it plays: it
	// will keep stopping. Another app, or another browser, plays the file as it is.
	Slow bool `json:"slow,omitempty"`
	// Browser is why their browser can't play the film as it is, as their page
	// tells it: watching it in a Jellyfin tab there, Jellyfin would convert it.
	Browser string `json:"browser,omitempty"`
	// Converts is why Jellyfin would convert the film for the app they chose, by
	// what it last said it plays (any app that played something before).
	Converts string `json:"converts,omitempty"`

	Devices []Device `json:"-"`

	account string
	login   string    // the account's name, as groups list it
	crawls  time.Time // since when its conversion is too slow
	session string
	tries   int
	retry   time.Time
	asked   string // the film that denied is about
	exact   string // the session to take among apps with one name
	denied  bool   // the account can't see it
	changed int    // how often the account was changed

	off    float64   // how far it was then, in seconds: more than zero is ahead
	heard  time.Time // when the app last said where it is
	told   int64     // and where that was
	late   int       // how often in a row it was elsewhere than the group
	nudges int       // how often it was helped in this film
	closed time.Time // when it was told to close this film, to open it afresh
	moved  bool      // being put in place wasn't enough yet
	calm   time.Time // leave it alone until then
	helped time.Time // when it was last helped
	waits  int       // how often everyone waited for it
	on     bool      // it played this film
	gone   time.Time // since when it doesn't any more
	fix    bool      // its owner asked for help
	tune   tuning
	// rejoined is set once it was told again that it is in the group.
	rejoined bool
}

type table struct {
	room *room.Room

	mu      sync.Mutex
	seats   []*Seat
	group   string
	rev     int
	pressed bool // someone didn't want to wait for the others
	began   bool
	state   string
	since   time.Time // of state
	push    time.Time // when to insist
	seen    map[string]int64
	loaded  time.Time // when this film replaced another one
	ran     bool      // the film has begun to play
	hold    time.Time // since when everyone waits for holder's app to open again
	holder  string
	away    bool      // that app has closed the film
	shut    bool      // the last app closed the film: play opens it again
	words   []string  // reactions on their way
	down    time.Time // when Jellyfin last didn't answer
}

// Supervisor looks after every party that plays from Jellyfin.
type Supervisor struct {
	Client *Client
	Issuer string
	// Linked is the account someone linked with a code, or signs in with.
	Linked func(user string) (Account, bool)
	Log    *slog.Logger
	// Changed is called when a party's seats changed.
	Changed func(party string, seats []Seat)
	// Taste is what someone chose to hear and read in a show, and Keep keeps it.
	Taste func(user, show string) Taste
	Keep  func(user, show string, t Taste)

	mu     sync.Mutex
	trials map[string]*Trial // by user
	tables map[string]*table
}

// Account finds someone's Jellyfin account: by the sign-in they share, or else
// the one they linked. ErrNoAccount if there is none.
func (s *Supervisor) Account(ctx context.Context, user string) (Account, error) {
	if !IsSubject(user) {
		if a, err := s.Client.Account(ctx, s.Issuer, user); !errors.Is(err, ErrNone) {
			return a, err
		}
	}
	if s.Linked == nil {
		return Account{}, ErrNoAccount
	}
	known, ok := s.Linked(user)
	if !ok {
		return Account{}, ErrNoAccount
	}
	a, works, err := s.Client.User(ctx, known.ID)
	switch {
	case errors.Is(err, ErrNone):
		return known, nil
	case err != nil:
		return Account{}, err
	case !works:
		return Account{}, ErrNoAccount
	}
	return a, nil
}

// Forget drops what is known of someone's Jellyfin account, once they changed it.
// Their app leaves the party.
func (s *Supervisor) Forget(ctx context.Context, user string) {
	s.mu.Lock()
	tables := make(map[string]*table, len(s.tables))
	for id, t := range s.tables {
		tables[id] = t
	}
	s.mu.Unlock()
	for id, t := range tables {
		t.mu.Lock()
		group, session, found := t.group, "", false
		for _, x := range t.seats {
			if x.User != user {
				continue
			}
			if found = true; x.Status == "joined" {
				session = x.session
			}
			*x = Seat{User: x.User, Name: x.Name, Status: "none", changed: x.changed + 1}
		}
		t.mu.Unlock()
		if group != "" && session != "" {
			if err := s.Client.do(ctx, group, session, "leave", "", 0); err != nil {
				s.Log.Warn("leave the Jellyfin group", "error", err)
			}
		}
		if found {
			s.Changed(id, t.list())
		}
	}
}

// Run looks at the parties every second until ctx ends.
func (s *Supervisor) Run(ctx context.Context, parties func() map[string]*room.Room) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s.Tick(ctx, parties())
	}
}

func (s *Supervisor) table(id string, r *room.Room) *table {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tables == nil {
		s.tables = map[string]*table{}
	}
	t := s.tables[id]
	if t == nil || t.room != r {
		t = &table{room: r, rev: -1, seen: map[string]int64{}}
		s.tables[id] = t
	}
	return t
}

// Tick looks once.
func (s *Supervisor) Tick(ctx context.Context, parties map[string]*room.Room) {
	parties = s.withTrials(parties)
	var wg sync.WaitGroup
	s.mu.Lock()
	for id, t := range s.tables {
		if parties[id] == nil { // the party is over: its film too
			delete(s.tables, id)
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				s.stop(ctx, t)
			})
		}
	}
	s.mu.Unlock()
	for id, r := range parties {
		st := r.State()
		film := st.Media != nil && st.Media.Kind == "jellyfin"
		s.mu.Lock()
		known := s.tables[id] != nil
		s.mu.Unlock()
		if !film && !known {
			continue
		}
		t := s.table(id, r)
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			before := t.list()
			if film {
				s.sit(t, st)
				s.look(ctx, t, st.Media.ID)
				s.play(ctx, t, st)
			} else {
				s.stop(ctx, t)
			}
			if after := t.list(); !slices.EqualFunc(before, after, equal) {
				s.Changed(id, after)
			}
		})
	}
	wg.Wait()
}

func equal(a, b Seat) bool {
	return a.User == b.User && a.Want == b.Want && a.Device == b.Device && a.Status == b.Status && a.Health == b.Health && a.Behind == b.Behind &&
		a.Slow == b.Slow &&
		a.Browser == b.Browser &&
		a.Converts == b.Converts &&
		slices.EqualFunc(a.Devices, b.Devices, func(x, y Device) bool { return x.ID == y.ID && x.Name == y.Name })
}

func (t *table) list() []Seat {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Seat, 0, len(t.seats))
	for _, s := range t.seats {
		c := *s
		c.Devices = slices.Clone(s.Devices)
		out = append(out, c)
	}
	return out
}

// Seats are a party's people and apps.
func (s *Supervisor) Seats(id string) []Seat {
	s.mu.Lock()
	t := s.tables[id]
	s.mu.Unlock()
	if t == nil {
		return []Seat{}
	}
	return t.list()
}

// Choose sets the app someone watches in: a device's name, or nothing.
func (s *Supervisor) Choose(ctx context.Context, id string, r *room.Room, user, name, want string) {
	s.ChooseSession(ctx, id, r, user, name, want, "")
}

// Browser notes what someone's page says of its browser and the film: why it
// would be converted there, or nothing.
func (s *Supervisor) Browser(id string, r *room.Room, user, name, why string) {
	t := s.table(id, r)
	t.mu.Lock()
	seat := t.seat(user, name)
	same := seat.Browser == why
	seat.Browser = why
	t.mu.Unlock()
	if !same {
		s.Changed(id, t.list())
	}
}

// ChooseSession is Choose for one app among several with the same name.
func (s *Supervisor) ChooseSession(ctx context.Context, id string, r *room.Room, user, name, want, exact string) {
	t := s.table(id, r)
	t.mu.Lock()
	seat := t.seat(user, name)
	session, group := "", t.group
	if seat.Status == "joined" && seat.Want != want {
		session = seat.session
	}
	seat.Want, seat.Status, seat.tries, seat.retry, seat.asked = want, "none", 0, time.Time{}, ""
	if want != "" {
		seat.Status = "waiting"
	}
	seat.session, seat.Device, seat.exact = "", "", exact
	t.mu.Unlock()
	if session != "" && group != "" {
		if err := s.Client.do(ctx, group, session, "leave", "", 0); err != nil {
			s.Log.Warn("leave the Jellyfin group", "error", err)
		}
	}
	if want != "" {
		s.elsewhere(id, user)
	}
	s.Changed(id, t.list())
}

// elsewhere gives up someone's seats in other parties, left without a word: two
// parties would take the app from each other for ever.
func (s *Supervisor) elsewhere(id, user string) {
	s.mu.Lock()
	others := map[string]*table{}
	for k, t := range s.tables {
		if k != id {
			others[k] = t
		}
	}
	s.mu.Unlock()
	for k, t := range others {
		moved := false
		t.mu.Lock()
		for _, x := range t.seats {
			if x.User == user && x.Want != "" {
				x.Want, x.Status, x.session, x.Device, moved = "", "left", "", "", true
			}
		}
		t.mu.Unlock()
		if moved {
			s.Changed(k, t.list())
		}
	}
}

func (t *table) seat(user, name string) *Seat {
	for _, s := range t.seats {
		if s.User == user {
			return s
		}
	}
	s := &Seat{User: user, Name: name, Status: "none"}
	t.seats = append(t.seats, s)
	return s
}

// sit gives everyone present a seat, and takes it back from those who left
// without an app in the party.
func (s *Supervisor) sit(t *table, st room.State) {
	t.mu.Lock()
	defer t.mu.Unlock()
	here := map[string]bool{}
	for _, m := range st.Members {
		here[m.User] = true
		t.seat(m.User, m.Name)
	}
	t.seats = slices.DeleteFunc(t.seats, func(x *Seat) bool { return !here[x.User] && x.Status != "joined" })
}

// look finds everyone's open apps and the one they want, and who can't see the
// film: Jellyfin plays nothing in a group that has one of them.
func (s *Supervisor) look(ctx context.Context, t *table, film string) {
	var wg sync.WaitGroup
	for _, seat := range t.list() {
		wg.Go(func() {
			account, login := seat.account, seat.login
			if account == "" {
				if time.Now().Before(seat.retry) {
					return
				}
				a, err := s.Account(ctx, seat.User)
				if err != nil {
					t.mu.Lock()
					defer t.mu.Unlock()
					x := t.seat(seat.User, seat.Name)
					x.retry = time.Now().Add(5 * time.Second)
					if errors.Is(err, ErrNone) {
						x.Status = "account"
					}
					return
				}
				account, login = a.ID, a.Name
			}
			devices, err := s.Client.Devices(ctx, account, film)
			if err != nil { // Jellyfin restarts: keep what is known
				t.mu.Lock()
				t.down = time.Now()
				t.mu.Unlock()
				return
			}
			denied := seat.denied
			if seat.Want != "" && seat.asked != film {
				if _, err = s.Client.Item(ctx, account, film); err != nil && !errors.Is(err, ErrNone) {
					return
				}
				denied = err != nil
				s.bar(ctx, t, seat.User, film, denied)
			}
			t.mu.Lock()
			defer t.mu.Unlock()
			x := t.seat(seat.User, seat.Name)
			if x.changed != seat.changed { // this is about their account of before
				return
			}
			x.account, x.login, x.Devices = account, login, devices
			defer x.converting(time.Now()) // once the app in use is known
			if x.Status == "account" {
				x.Status = "none"
				if x.Want != "" {
					x.Status = "waiting"
				}
			}
			if x.Want == "" {
				return
			}
			if denied {
				x.session, x.Device, x.Status = "", "", "denied"
				return
			}
			var pick *Device
			for i, d := range devices {
				if d.ID == x.session || (x.session == "" && d.ID == x.exact) || (pick == nil && d.Name == x.Want) {
					pick = &devices[i]
				}
			}
			if pick == nil {
				x.session, x.Status = "", "waiting"
				return
			}
			if x.session != pick.ID {
				x.session, x.Device, x.Status, x.tries, x.retry = pick.ID, pick.Name, "open", 0, time.Time{}
			}
		})
	}
	wg.Wait()
}

// bar notes whether someone can't see a film. Their app leaves the group then.
func (s *Supervisor) bar(ctx context.Context, t *table, user, film string, denied bool) {
	t.mu.Lock()
	group, session := t.group, ""
	for _, x := range t.seats {
		if x.User == user {
			x.asked, x.denied = film, denied
			if denied && x.Status == "joined" {
				session = x.session
			}
		}
	}
	t.mu.Unlock()
	if group != "" && session != "" {
		_ = s.Client.do(ctx, group, session, "pause", "", 0) // or it plays the last film on
		if err := s.Client.do(ctx, group, session, "leave", "", 0); err != nil {
			s.Log.Warn("leave the Jellyfin group", "error", err)
		}
	}
}

// play makes the group, fills it and follows it.
func (s *Supervisor) play(ctx context.Context, t *table, st room.State) {
	t.mu.Lock()
	if t.rev != st.Rev {
		if t.group != "" {
			// The party is under way: whoever has no app yet doesn't hold up
			// the next episode.
			t.loaded, t.pressed = time.Now(), true
		}
		t.rev, t.began, t.state, t.since = st.Rev, false, "", time.Now()
		t.ran, t.hold = false, time.Time{}
		clear(t.seen)
		for _, x := range t.seats {
			x.tries, x.retry = 0, time.Time{}
			x.late, x.nudges, x.calm, x.moved, x.closed = 0, 0, time.Time{}, false, time.Time{}
			x.on, x.gone = false, time.Time{}
			x.waits, x.fix, x.Health, x.Behind = 0, false, "", 0
			x.tune, x.rejoined = tuning{}, false
		}
	}
	open, ready, first := []*Seat{}, true, ""
	for _, x := range t.seats {
		if x.session != "" {
			if first == "" {
				first = x.session
			}
			open = append(open, x)
		} else if x.Status != "denied" {
			ready = false
		}
	}
	group, rev := t.group, t.rev
	t.mu.Unlock()
	if len(open) == 0 {
		t.room.Sync(rev, st.Playing, false, t.room.Position())
		return
	}
	now := time.Now()
	// Groups don't say that a film is over: apps just stop, some even leave.
	left := st.Media.Length - t.room.Position()
	if st.Media.Length > 0 && st.Running && left <= 0.5 {
		_ = t.room.Next("", rev, true)
		return
	}
	ending := st.Media.Length > 0 && left < 20
	if at, ok := s.pressed(t, st.Media.ID); ok && !st.Playing && !ending {
		// Being put in a group stops an app: its owner would wait for a party that
		// doesn't play, as after a restart.
		t.room.Sync(rev, true, false, at)
		st.Playing, st.Position = true, at
	}
	var g Group
	var err error
	if group != "" {
		if g, err = s.Client.group(ctx, group, first); err != nil && !errors.Is(err, ErrNone) {
			t.mu.Lock()
			t.down = now
			t.mu.Unlock()
			return
		}
		if err != nil {
			group = "" // it ended with its last app, or Jellyfin restarted
			if !ending && t.closed(now) {
				s.Log.Info("the last app closed the film, the party waits", "party", st.ID)
				t.room.Sync(rev, false, false, t.room.Position())
				return
			}
		}
	}
	t.mu.Lock()
	if st.Playing {
		t.shut = false
	}
	shut := t.shut
	t.mu.Unlock()
	if shut {
		return
	}
	if group == "" {
		if g, err = s.Client.create(ctx, first, "RPCU Party: "+st.Name); err != nil {
			s.Log.Warn("make a Jellyfin group", "error", err)
			return
		}
		group = g.ID
		t.mu.Lock()
		t.group, t.began, t.state = group, false, ""
		for _, x := range t.seats {
			if x.Status == "joined" {
				x.Status = "open"
			}
		}
		t.mu.Unlock()
	}

	joined := s.fill(ctx, t, open, g, now, ending)
	if joined == "" {
		return
	}
	t.mu.Lock()
	began := t.began
	begin := !began && st.Playing && (ready || t.pressed || st.Position > 0)
	t.mu.Unlock()
	if begin && s.afresh(ctx, t, group, st.Media.ID, now) {
		return // the next look starts it
	}
	if begin {
		if err := s.Client.do(ctx, group, joined, "play", st.Media.ID, t.room.Position()); err != nil {
			s.Log.Warn("play in the Jellyfin group", "error", err)
			return
		}
		t.mu.Lock()
		t.began, t.pressed, t.state, t.since = true, false, "Waiting", now
		t.push = time.Time{} // the film only begins to load: a TV needs more than eager
		for _, x := range t.seats {
			x.on, x.gone = false, time.Time{}
		}
		t.mu.Unlock()
		t.room.Sync(rev, true, false, t.room.Position())
		return
	}
	if began {
		s.follow(ctx, t, group, rev, joined, now)
		s.tune(ctx, t, st.Media.ID, now)
	}
}

// closed tells whether a group is gone because the last one in it closed the
// film. Then the app is still there; after a restart of Jellyfin it was away.
func (t *table) closed(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.began || now.Sub(t.down) < 30*time.Second || now.Sub(t.loaded) < settling {
		return false
	}
	mine := []*Seat{}
	for _, x := range t.seats {
		if x.Status == "joined" && x.session != "" {
			mine = append(mine, x)
		}
	}
	if len(mine) == 0 {
		return false
	}
	for _, x := range mine {
		x.Status, x.Health, x.Behind, x.tries, x.retry = "shut", "", 0, 0, time.Time{}
	}
	t.group, t.began, t.state, t.shut = "", false, "", true
	t.hold, t.push = time.Time{}, time.Time{}
	return true
}

// quit finds the apps that closed the film and still are in the group: their
// owner did, or killed the player. It would play on without them.
func (t *table) quit(film *room.Media, position float64, now time.Time) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.hold.IsZero() || now.Sub(t.loaded) < settling || (film.Length > 0 && film.Length-position < 20) {
		return nil
	}
	var out []string
	in := 0
	for _, x := range t.seats {
		if x.Status != "joined" {
			continue
		}
		in++
		for _, d := range x.Devices {
			switch {
			case d.ID != x.session:
			case same(d.Playing, film.ID):
				x.on, x.gone = true, time.Time{}
			case !x.on || d.Playing != "" || now.Before(x.calm) || x.fix || (!x.closed.IsZero() && now.Sub(x.closed) < patience):
				x.gone = time.Time{} // not yet, or it was us
			case x.gone.IsZero():
				x.gone = now
			case now.Sub(x.gone) >= closing:
				out = append(out, x.session)
			}
		}
	}
	if len(out) > 0 && len(out) == in {
		return out // the group ends with them: see closed
	}
	for _, x := range t.seats { // the others go on
		if x.Status == "joined" && slices.Contains(out, x.session) {
			x.Status, x.Want, x.session, x.Health, x.Behind = "left", "", "", "", 0
		}
	}
	return out
}

// pressed tells where an app already plays the film of a party that hasn't
// started: its owner pressed play there.
func (s *Supervisor) pressed(t *table, film string) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.began {
		return 0, false
	}
	for _, x := range t.seats {
		for _, d := range x.Devices {
			if d.ID == x.session && d.Told != nil && !d.Paused && same(d.Playing, film) && t.room.May(x.User) == nil {
				return float64(*d.Told) / ticks, true
			}
		}
	}
	return 0, false
}

// afresh closes the film in the apps that get stuck when an open one is paused,
// moved and played, as a start does. It tells whether to wait for that.
func (s *Supervisor) afresh(ctx context.Context, t *table, group, film string, now time.Time) bool {
	var todo []string
	wait := false
	t.mu.Lock()
	for _, x := range t.seats {
		for _, d := range x.Devices {
			if x.Status != "joined" || d.ID != x.session || !opensAfresh(d) {
				continue
			}
			switch {
			case x.closed.IsZero() && same(d.Playing, film):
				x.closed, wait = now, true
				todo = append(todo, x.session)
			case !x.closed.IsZero() && now.Sub(x.closed) < 1500*time.Millisecond:
				wait = true
			}
		}
	}
	t.mu.Unlock()
	for _, session := range todo {
		if err := s.Client.do(ctx, group, session, "close", "", 0); err != nil {
			s.Log.Warn("open the film afresh in an app", "error", err)
		}
	}
	return wait
}

// fill puts everyone's app in the group and returns one that is in it.
func (s *Supervisor) fill(ctx context.Context, t *table, open []*Seat, g Group, now time.Time, ending bool) string {
	in := ""
	for _, x := range open {
		t.mu.Lock()
		session, login, status, retry, tries := x.session, x.login, x.Status, x.retry, x.tries
		inside := slices.Contains(g.Participants, login)
		switch {
		case session == "":
			t.mu.Unlock()
			continue
		case inside && (status == "joined" || tries > 0 || len(g.Participants) == 1):
			x.Status, x.tries = "joined", 0
			t.mu.Unlock()
			in = session
			continue
		case status == "joined" && ending:
			x.Status, x.retry = "open", now.Add(time.Minute)
			t.mu.Unlock()
			continue
		case status == "joined" && now.Sub(t.loaded) < settling:
			// Some apps leave when their film ends, a little after the next began.
			x.Status, x.retry = "open", now.Add(time.Second)
			t.mu.Unlock()
			continue
		case status == "joined":
			// The app is still there but not in the group: its owner left.
			x.Status, x.Want, x.session = "left", "", ""
			t.mu.Unlock()
			continue
		case now.Before(retry):
			t.mu.Unlock()
			continue
		}
		x.tries++
		x.retry = now.Add(time.Second)
		if x.tries > 3 {
			x.Status, x.retry = "denied", now.Add(20*time.Second)
		}
		t.mu.Unlock()
		if err := s.Client.do(ctx, g.ID, session, "join", "", 0); err != nil {
			s.Log.Warn("join the Jellyfin group", "error", err)
			continue
		}
		if after, err := s.Client.group(ctx, g.ID, session); err == nil && slices.Contains(after.Participants, login) {
			t.mu.Lock()
			if x.session == session { // no other choice was made meanwhile
				x.Status, x.tries = "joined", 0
				in = session
			}
			t.mu.Unlock()
		}
	}
	return in
}

// follow repeats in the party what the group does, and helps it when it hangs.
func (s *Supervisor) follow(ctx context.Context, t *table, group string, rev int, session string, now time.Time) {
	g, err := s.Client.group(ctx, group, session)
	if err != nil {
		return
	}
	st := t.room.State()
	position := t.room.Position()
	t.mu.Lock()
	if g.State != t.state {
		t.state, t.since = g.State, now
	}
	waited := now.Sub(t.since)
	push, ran := t.push, t.ran
	on := "" // what the group's first app plays
	exact, known := g.at(st.Media.ID)
	if known && g.State != "Idle" {
		position = exact
	}
	// An app tells its position now and then: only a new one says something.
	for _, x := range t.seats {
		for _, d := range x.Devices {
			if d.ID == session {
				on = d.Playing
			}
			if d.ID != x.session || d.Position == nil || !same(d.Playing, st.Media.ID) {
				continue
			}
			if old, ok := t.seen[d.ID]; ok && old != *d.Position && x.session == session && !known {
				// What arrives is a little old: only a real difference counts.
				if told := float64(*d.Position) / ticks; position < told-0.5 || position > told+3 {
					position = told
				}
			}
			t.seen[d.ID] = *d.Position
		}
	}
	t.mu.Unlock()
	// Someone pressed "next" in their app: the group is on the next episode.
	if on != "" && len(st.Queue) > 0 && st.Queue[0].Kind == "jellyfin" && same(on, st.Queue[0].ID) && !same(on, st.Media.ID) {
		_ = t.room.Next(st.Host, rev, false)
		return
	}

	if g.State == "Playing" || g.State == "Paused" {
		if out := t.quit(st.Media, position, now); len(out) > 0 {
			for _, app := range out {
				if err := s.Client.do(ctx, group, app, "leave", "", 0); err != nil {
					s.Log.Warn("leave the Jellyfin group", "error", err)
				}
			}
			return
		}
	}

	switch g.State {
	case "Playing":
		if !push.IsZero() && now.After(push) { // it worked: the next wait is another one
			t.mu.Lock()
			t.push = time.Time{}
			t.mu.Unlock()
		}
		t.mu.Lock()
		t.ran = true
		if now.Sub(t.hold) > 2*time.Second {
			t.hold = time.Time{} // someone pressed play
		}
		held := !t.hold.IsZero()
		t.mu.Unlock()
		if held {
			return // the pause is on its way
		}
		t.room.Sync(rev, true, true, position)
		if known {
			if waited > 2*time.Second {
				s.gather(ctx, t, group, st.Media, exact, now)
			}
		}
	case "Paused":
		if st.Playing && now.Before(push) {
			return // play was just asked for
		}
		if holding, over := t.holding(st.Media.ID, now); holding {
			t.room.Sync(rev, true, false, position)
			if over {
				if err := s.Client.do(ctx, group, session, "resume", "", 0); err != nil {
					s.Log.Warn("go on after waiting", "error", err)
				}
			}
			return
		}
		t.room.Sync(rev, false, false, position)
	case "Waiting":
		t.room.Sync(rev, st.Playing, false, position)
		if waited > eager {
			if app := t.alone(st.Media.ID, now); app != "" {
				s.Log.Info("telling an app again that it is in a party", "party", st.ID)
				if err := s.Client.do(ctx, group, app, "rejoin", "", 0); err != nil {
					s.Log.Warn("tell an app that it is in a party", "error", err)
				}
				return
			}
		}
		limit := stuck
		if ran {
			limit = patience
		}
		if st.Playing && (waited > limit || (!push.IsZero() && now.After(push))) {
			s.Log.Info("the Jellyfin group hangs, going on without waiting", "party", st.ID)
			// The first request asks to play, the second not to wait.
			for range 2 {
				if err := s.Client.do(ctx, group, session, "resume", "", 0); err != nil {
					return
				}
			}
			t.mu.Lock()
			t.since, t.push = now, time.Time{}
			t.mu.Unlock()
		}
	case "Idle":
		if waited > 2*time.Second {
			if l := st.Media.Length; l > 0 && position > l-20 {
				_ = t.room.Next("", rev, true)
				return
			}
			t.room.Sync(rev, false, false, position)
		}
	}
}

// holding tells whether everyone waits for an app that opens the film again, and
// whether that is over: it did, or took too long.
func (t *table) holding(film string, now time.Time) (holding, over bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hold.IsZero() {
		return false, false
	}
	over = true // unless that app is still at it
	for _, x := range t.seats {
		if x.User != t.holder || x.Status != "joined" {
			continue
		}
		for _, d := range x.Devices {
			if d.ID == x.session {
				back := same(d.Playing, film)
				t.away = t.away || !back
				over = t.away && back
			}
		}
	}
	over = over || now.Sub(t.hold) > patience
	if over {
		t.hold, t.push = time.Time{}, now.Add(eager)
	}
	return true, over
}

// opensAfresh tells the apps that get stuck when an open film is paused, moved
// and played: Moonfin's player on Android TV.
func opensAfresh(d Device) bool { return strings.HasPrefix(d.App, "Moonfin for Android TV") }

// deaf tells the apps that can be in a group without knowing it: MPV Shim, when
// its mpv was closed as it joined.
func deaf(d Device) bool { return strings.HasPrefix(d.App, "Jellyfin MPV Shim") }

// alone finds such an app that already plays while its group waits for it.
func (t *table) alone(film string, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.seats {
		if x.Status != "joined" || x.rejoined {
			continue
		}
		for _, d := range x.Devices {
			if d.ID == x.session && deaf(d) && same(d.Playing, film) && !d.Paused && d.Told != nil {
				x.rejoined = true
				t.since = now // it gets its time again
				return x.session
			}
		}
	}
	return ""
}

// gather puts back in place the apps that aren't where their playing group is:
// some don't start again after a pause, and Jellyfin never notices.
func (s *Supervisor) gather(ctx context.Context, t *table, group string, film *room.Media, position float64, now time.Time) {
	type help struct {
		session, app, what string
		hold               bool
	}
	var todo []help
	t.mu.Lock()
	for _, x := range t.seats {
		if x.Status != "joined" {
			x.Health, x.Behind = "", 0
			continue
		}
		for _, d := range x.Devices {
			if d.ID != x.session {
				continue
			}
			what := x.check(d, film, position, now, t.since)
			if what == "" {
				continue
			}
			h := help{session: x.session, app: d.App, what: what}
			if what == "reopen" && t.hold.IsZero() && x.waits < maxWaits && t.canWait(x) {
				h.hold = true
				x.waits++
				t.hold, t.holder, t.away = now, x.User, false
			}
			todo = append(todo, h)
			s.Log.Info("helping an app back in its party", "app", d.App, "behind", x.Behind, "how", what, "everyone waits", h.hold)
		}
	}
	t.mu.Unlock()
	for _, h := range todo {
		if h.hold {
			if err := s.Client.do(ctx, group, h.session, "pause", "", 0); err != nil {
				s.Log.Warn("wait for an app", "error", err)
			}
		}
		if err := s.Client.do(ctx, group, h.session, h.what, "", 0); err != nil {
			s.Log.Warn("help an app back in its party", "app", h.app, "error", err)
		}
	}
}

// canWait tells whether pausing for x is worth it: someone else watches, and
// nobody with an app that a pause can leave stuck.
func (t *table) canWait(x *Seat) bool {
	others := false
	for _, y := range t.seats {
		if y == x || y.Status != "joined" {
			continue
		}
		others = true
		for _, d := range y.Devices {
			if d.ID == y.session && opensAfresh(d) {
				return false
			}
		}
	}
	return others
}

// check notes how a joined app does while its group plays, and says how to help
// it: "nudge", "reopen" or not at all.
func (x *Seat) check(d Device, film *room.Media, position float64, now, since time.Time) string {
	help := func(what string) string {
		x.late, x.nudges, x.calm, x.moved, x.helped, x.fix = 0, x.nudges+1, now.Add(recovery), what != "reopen", now, false
		x.Health = "helping"
		if what == "reopen" {
			x.tune = tuning{} // it starts with its own choice again
		}
		return what
	}
	if x.fix && now.After(x.calm) {
		if deaf(d) && x.nudges%2 == 0 {
			return help("rejoin")
		}
		return help("reopen")
	}
	if !same(d.Playing, film.ID) {
		if now.After(x.calm) {
			x.Health, x.Behind = "loading", 0
		}
		return ""
	}
	if d.Told == nil {
		return ""
	}
	age := time.Duration(d.Age) * time.Millisecond
	at := now.Add(-age)
	if at.Sub(x.heard) < time.Second/2 || at.Before(x.helped) {
		return "" // heard already, or from before it was helped
	}
	frozen := *d.Told == x.told
	off := float64(*d.Told)/ticks - (position - age.Seconds())
	good := off < astray && off > -astray
	x.heard, x.told, x.off = at, *d.Told, off
	if at.Sub(since) < 4*time.Second { // it may still speak of the pause
		// Moonfin's player that didn't start again: told once is enough.
		if frozen && off < -1.5 && at.Sub(since) > 2*time.Second && opensAfresh(d) && at.After(x.calm) && x.nudges < maxNudges {
			x.Health, x.Behind = "stuck", int(math.Round(-off))
			return help("reopen")
		}
		if !good {
			return ""
		}
	}
	if good {
		x.late, x.moved, x.Health, x.Behind, x.calm = 0, false, "sync", 0, time.Time{}
		return ""
	}
	if at.Before(x.calm) || (film.Length > 0 && film.Length-position < 20) {
		return ""
	}
	x.Health, x.Behind = "late", int(math.Round(-off))
	if frozen {
		x.Health = "stuck"
	}
	if x.late++; (x.late < 2 && !(frozen && opensAfresh(d))) || x.nudges >= maxNudges {
		return ""
	}
	if deaf(d) && x.nudges%2 == 0 { // it follows by itself once it knows its group
		return help("rejoin")
	}
	if frozen || x.moved { // stuck, and it thinks that it plays: only a new player helps
		return help("reopen")
	}
	return help("nudge")
}

// stop ends the film: the party plays something else.
func (s *Supervisor) stop(ctx context.Context, t *table) {
	t.mu.Lock()
	group := t.group
	if group != "" {
		t.pressed = true // under way already, see play
	}
	t.group, t.began, t.rev = "", false, -1
	var sessions []string
	for _, x := range t.seats {
		if x.Status == "joined" {
			sessions = append(sessions, x.session)
			x.Status = "open"
		}
	}
	t.mu.Unlock()
	if group == "" {
		return
	}
	for i, id := range sessions {
		if i == 0 {
			_ = s.Client.do(ctx, group, id, "pause", "", 0)
		}
		_ = s.Client.do(ctx, group, id, "leave", "", 0)
	}
}

// Fix opens the film again in someone's own app, where the party is: at once, or
// once the party plays. It tells whether they have an app in it.
func (s *Supervisor) Fix(id string, r *room.Room, user string) bool {
	t := s.table(id, r)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.seats {
		if x.User == user && x.Status == "joined" {
			x.fix = true
			return true
		}
	}
	return false
}

// brief tells the apps that show a message in a corner for a moment, or don't
// take any: the bridge asks them first (MPV Shim only does with nixbook's patch).
// Others cover the film until someone closes it (Moonfin on Apple's devices).
func brief(d Device) bool {
	for _, app := range []string{"Jellyfin Web", "Jellyfin Desktop", "Jellyfin Media Player", "Jellyfin Android", "Android TV", "Jellyfin iOS", "Jellyfin MPV Shim"} {
		if strings.HasPrefix(d.App, app) {
			return true
		}
	}
	return false
}

// React shows a reaction in the apps that can without getting in the way. Those
// that come at the same time come together.
func (s *Supervisor) React(id, emoji, name string) {
	s.mu.Lock()
	t := s.tables[id]
	s.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.words = append(t.words, emoji+" "+name); len(t.words) > 1 {
		return
	}
	time.AfterFunc(700*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		t.mu.Lock()
		words := t.words[:min(len(t.words), 4)]
		t.words = nil
		t.mu.Unlock()
		for _, x := range t.list() {
			for _, d := range x.Devices {
				if x.Status != "joined" || d.ID != x.session || !brief(d) {
					continue
				}
				body := map[string]string{"Session": d.ID, "Text": strings.Join(words, "   ")}
				if err := s.Client.call(ctx, http.MethodPost, "Say", body, nil); err != nil && !errors.Is(err, ErrNone) {
					s.Log.Info("show a reaction in an app", "app", d.App, "error", err)
				}
			}
		}
	})
}

// app is the session someone watches in, in a party.
func (s *Supervisor) app(id, user string) (string, error) {
	for _, x := range s.Seats(id) {
		if x.User == user && x.Status == "joined" {
			return x.session, nil
		}
	}
	return "", ErrNone
}

// Tracks lists what someone can hear and read in their own app.
func (s *Supervisor) Tracks(ctx context.Context, id, user string) (Tracks, error) {
	session, err := s.app(id, user)
	if err != nil {
		return Tracks{}, err
	}
	return s.Client.tracks(ctx, session)
}

// Control plays, pauses or moves everyone. The party's rules were checked.
func (s *Supervisor) Control(ctx context.Context, id string, r *room.Room, what string, position float64) error {
	t := s.table(id, r)
	st := r.State()
	t.mu.Lock()
	group, session, began, idle := t.group, "", t.began, t.state == "Idle"
	for _, x := range t.seats {
		if x.Status == "joined" {
			session = x.session
		}
	}
	t.hold = time.Time{} // whoever it was, they were waited for long enough
	if what == "resume" {
		t.push = time.Now().Add(eager)
		if !began {
			t.pressed = true
		}
	}
	t.mu.Unlock()
	now := r.Position()
	if group == "" || session == "" || !began { // the next look starts it there
		switch what {
		case "resume":
			r.Sync(st.Rev, true, false, now)
		case "pause":
			r.Sync(st.Rev, false, false, now)
		case "seek":
			r.Sync(st.Rev, st.Playing, false, position)
		}
		return nil
	}
	switch what {
	case "resume":
		r.Sync(st.Rev, true, false, now)
		if idle { // stopped in an app: nothing is loaded any more
			return s.Client.do(ctx, group, session, "play", st.Media.ID, now)
		}
	case "pause":
		r.Sync(st.Rev, false, false, now)
	case "seek":
		r.Sync(st.Rev, st.Playing, false, position)
		if st.Playing {
			t.mu.Lock()
			t.push = time.Now().Add(eager)
			t.mu.Unlock()
		}
	}
	return s.Client.do(ctx, group, session, what, "", position)
}

// Too slow is converting under this share of real time, for this long: right
// after a start or a jump, a conversion is slow for a few seconds anyway.
const (
	crawling  = 0.9
	crawlTime = 15 * time.Second
)

// converting notes whether the app in use gets its video converted too slowly.
func (x *Seat) converting(now time.Time) {
	slow := false
	for _, d := range x.Devices {
		if x.Status == "joined" && d.ID == x.session && d.Speed != nil && *d.Speed < crawling {
			slow = true
		}
	}
	// The app in use, or else the one they chose, before it joined.
	x.Converts = ""
	for _, d := range x.Devices {
		if d.Converts != nil && *d.Converts != "" && (d.ID == x.session || (x.session == "" && x.Want != "" && d.Name == x.Want)) {
			x.Converts = *d.Converts
		}
	}
	switch {
	case !slow:
		x.crawls, x.Slow = time.Time{}, false
	case x.crawls.IsZero():
		x.crawls = now
	default:
		x.Slow = now.Sub(x.crawls) >= crawlTime
	}
}
