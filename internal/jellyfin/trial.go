package jellyfin

import (
	"context"
	"errors"
	"maps"
	"math"
	"time"

	"github.com/RPCU/party/internal/room"
)

// Step is one thing a test of a player looks at.
type Step struct {
	Name string `json:"name"` // open, pause, resume or jump
	// State is waiting, running, good, bad or skipped.
	State string  `json:"state"`
	Took  float64 `json:"took,omitempty"` // seconds
}

// Report is how a test of a player goes.
type Report struct {
	Screen string `json:"screen"`
	App    string `json:"app"`
	Steps  []Step `json:"steps"`
	Done   bool   `json:"done"`
	// Apart is how far the app was from where it should be, in seconds; more than
	// zero is ahead.
	Apart float64 `json:"apart"`
	// Stopped says why it ended early: party (it began to play), app (the film was
	// closed there) or off (Jellyfin didn't answer).
	Stopped string `json:"stopped,omitempty"`
}

// Trial is a test: a party of one that nobody sees.
type Trial struct {
	id     string
	room   *room.Room
	report Report
}

const (
	trialOpen = 45 * time.Second // a TV that wakes up needs long
	trialStep = 20 * time.Second
	trialMax  = 20 // at once
)

// Errors of Test.
var (
	ErrBusy    = errors.New("a test is running")
	ErrPlaying = errors.New("the party plays")
)

func (s *Supervisor) withTrials(parties map[string]*room.Room) map[string]*room.Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.trials) == 0 {
		return parties
	}
	all := maps.Clone(parties)
	if all == nil {
		all = map[string]*room.Room{}
	}
	for _, t := range s.trials {
		if t.room != nil {
			all[t.id] = t.room
		}
	}
	return all
}

// Tested is how someone's last test went. It is false when they made none.
func (s *Supervisor) Tested(user string) (Report, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.trials[user]
	if t == nil {
		return Report{}, false
	}
	out := t.report
	out.Steps = append([]Step{}, t.report.Steps...)
	return out, true
}

// Test plays the party's film for half a minute in one of someone's apps, as the
// party will: it opens, pauses, goes on and jumps. The party doesn't notice, and
// their app is back in it after.
func (s *Supervisor) Test(ctx context.Context, id string, real *room.Room, user, name, screen string) error {
	st := real.State()
	if st.Media == nil || st.Media.Kind != "jellyfin" || screen == "" {
		return ErrNone
	}
	if s.runs(id, real) {
		return ErrPlaying
	}
	a, err := s.Account(ctx, user)
	if err != nil {
		return err
	}
	devices, err := s.Client.Devices(ctx, a.ID, "")
	if err != nil {
		return err
	}
	app := ""
	for _, d := range devices {
		if d.Name == screen {
			app = d.App
		}
	}
	if app == "" {
		return ErrNone
	}
	t := &Trial{id: "test " + user, report: Report{Screen: screen, App: app, Steps: []Step{
		{Name: "open", State: "waiting"}, {Name: "pause", State: "waiting"}, {Name: "resume", State: "waiting"}, {Name: "jump", State: "waiting"},
	}}}
	s.mu.Lock()
	if s.trials == nil {
		s.trials = map[string]*Trial{}
	}
	running := 0
	for k, x := range s.trials {
		switch {
		case !x.report.Done:
			running++
		case k != user && len(s.trials) > 500:
			delete(s.trials, k)
		}
	}
	if old := s.trials[user]; (old != nil && !old.report.Done) || running >= trialMax {
		s.mu.Unlock()
		return ErrBusy
	}
	s.trials[user] = t
	s.mu.Unlock()
	go s.try(id, real, t, *st.Media, a, user, name, screen)
	return nil
}

// runs tells whether a party's film is on. One that waits for people to choose
// where they watch isn't.
func (s *Supervisor) runs(id string, r *room.Room) bool {
	st := r.State()
	if st.Running || !st.Playing {
		return st.Running
	}
	s.mu.Lock()
	t := s.tables[id]
	s.mu.Unlock()
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.began
}

// note changes a test's report.
func (s *Supervisor) note(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

func (s *Supervisor) try(id string, real *room.Room, t *Trial, film room.Media, a Account, user, name, screen string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	memory, err := s.Client.memory(ctx, a.ID, film.ID)
	if err != nil { // it would lose their place in the film
		s.note(func() { t.report.Stopped, t.report.Done = "off", true })
		return
	}
	at := 60.0
	if film.Length > 0 && film.Length < 300 {
		at = film.Length / 4
	}
	was := ""
	for _, x := range s.Seats(id) {
		if x.User == user {
			was = x.Want
		}
	}
	r := room.New(t.id, "Test", user, time.Now, func(room.State) {})
	r.Join("test", user, name, screen, false)
	_, _ = r.Add(user, name, film)
	r.Begin()
	r.Sync(r.State().Rev, true, false, at)
	s.note(func() { t.room = r })
	s.Choose(ctx, t.id, r, user, name, screen)

	steps := []struct {
		do   string
		max  time.Duration
		done func(x Seat, d Device, began time.Time) bool
	}{
		{"", trialOpen, inPlace},
		{"pause", trialStep, func(_ Seat, d Device, _ time.Time) bool { return d.Paused }},
		{"resume", trialStep, inPlace},
		{"seek", trialStep, inPlace},
	}
	apart, stopped := 0.0, ""
	for i, step := range steps {
		began := time.Now()
		s.note(func() { t.report.Steps[i].State = "running" })
		if step.do != "" {
			if err := s.Control(ctx, t.id, r, step.do, at+60); err != nil {
				s.Log.Warn("test a player", "error", err)
			}
		}
		ok := false
		for !ok && stopped == "" && time.Since(began) < step.max {
			time.Sleep(200 * time.Millisecond)
			x, d := s.tried(t.id, user)
			switch {
			case s.runs(id, real):
				stopped = "party"
			case x.Status == "shut" || x.Status == "left" || (i > 0 && x.Status == "waiting"):
				stopped = "app"
			case x.Status == "denied" && i == 0 && time.Since(began) > 10*time.Second:
				stopped = "app"
			default:
				if ok = step.done(x, d, began); ok && step.do != "pause" {
					apart = x.off
				}
			}
		}
		took := math.Round(time.Since(began).Seconds()*10) / 10
		s.note(func() {
			t.report.Steps[i].State, t.report.Steps[i].Took = map[bool]string{true: "good", false: "bad"}[ok], took
			t.report.Apart = math.Round(apart*10) / 10
		})
		if stopped != "" || (i == 0 && !ok) {
			break
		}
		if ok && step.do != "pause" {
			time.Sleep(time.Second)
		}
	}
	s.finish(ctx, t, user)
	if err := s.Client.remember(ctx, a.ID, film.ID, memory); err != nil {
		s.Log.Warn("give back someone's place in a film", "error", err)
	}
	if was != "" && chosen(s.Seats(id), user) == "" { // unless they chose meanwhile
		s.Choose(ctx, id, real, user, name, was)
	}
	s.note(func() {
		for i := range t.report.Steps {
			if x := &t.report.Steps[i]; x.State == "waiting" || x.State == "running" {
				x.State = "skipped"
			}
		}
		t.report.Stopped, t.report.Done = stopped, true
	})
}

// inPlace tells whether an app said, since a moment, that it is where it should be.
func inPlace(x Seat, d Device, began time.Time) bool {
	return x.Status == "joined" && x.Health == "sync" && !d.Paused && x.heard.After(began.Add(1500*time.Millisecond))
}

func chosen(seats []Seat, user string) string {
	for _, x := range seats {
		if x.User == user {
			return x.Want
		}
	}
	return ""
}

func (s *Supervisor) tried(id, user string) (Seat, Device) {
	for _, x := range s.Seats(id) {
		if x.User != user {
			continue
		}
		for _, d := range x.Devices {
			if d.ID == x.session {
				return x, d
			}
		}
		return x, Device{}
	}
	return Seat{}, Device{}
}

// finish closes the film in the tested app and lets go of it.
func (s *Supervisor) finish(ctx context.Context, t *Trial, user string) {
	x, d := s.tried(t.id, user)
	s.mu.Lock()
	table := s.tables[t.id]
	delete(s.tables, t.id)
	t.room = nil
	s.mu.Unlock()
	if table == nil {
		return
	}
	table.mu.Lock()
	group := table.group
	table.group, table.rev = "", -1
	table.mu.Unlock()
	if group == "" || x.session == "" {
		return
	}
	if err := s.Client.do(ctx, group, x.session, "close", "", 0); err != nil && !errors.Is(err, ErrNone) {
		s.Log.Warn("end a player's test", "error", err)
	}
	for range 25 { // its last word would overwrite their place in the film
		time.Sleep(200 * time.Millisecond)
		list, err := s.Client.Devices(ctx, x.account, "")
		open := false
		for _, y := range list {
			open = open || (y.ID == d.ID && y.Playing != "")
		}
		if err == nil && !open {
			break
		}
	}
	if err := s.Client.do(ctx, group, x.session, "leave", "", 0); err != nil && !errors.Is(err, ErrNone) {
		s.Log.Warn("end a player's test", "error", err)
	}
	time.Sleep(500 * time.Millisecond)
}
