// Package room keeps what a party plays, and when: the one clock every player
// follows. It knows nothing of HTTP. A Room is safe for concurrent use.
package room

import (
	"errors"
	"slices"
	"sync"
	"time"
)

// Timing of a party. Players measure the server's clock, so a start set a little
// ahead begins at the same instant everywhere.
const (
	// lead is how far ahead a start is set: longer than a command takes to arrive.
	lead = 600 * time.Millisecond
	// grace is how long everyone waits for a player that loads.
	grace = 20 * time.Second
	// A player that made everyone wait maxHolds times within holdWindow is no
	// longer waited for: it catches up alone.
	maxHolds   = 3
	holdWindow = 2 * time.Minute
	maxQueue   = 100
	maxLength  = 24 * 60 * 60
	maxGoing   = 100
)

// Errors a player can cause.
var (
	ErrNotAllowed = errors.New("only the host controls this party")
	ErrNothing    = errors.New("nothing is playing")
	ErrFull       = errors.New("the queue is full")
	ErrUnknown    = errors.New("not in this party")
	ErrBusy       = errors.New("something else plays already")
	ErrPlanned    = errors.New("only the host starts a planned party early")
)

// Media is something to play.
type Media struct {
	Kind   string  `json:"kind"` // youtube, music or jellyfin
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	By     string  `json:"by,omitempty"`
	Art    string  `json:"art,omitempty"`
	Length float64 `json:"length,omitempty"`
	// Videos are the formats of a film's versions: a page tells from them whether
	// its browser plays it as it is.
	Videos []Video `json:"videos,omitempty"`
}

// Video is the video of one version of a film.
type Video struct {
	Codec    string `json:"codec"`
	Profile  string `json:"profile,omitempty"`
	BitDepth int    `json:"bitDepth,omitempty"`
	Range    string `json:"range,omitempty"`
}

// Entry is a media in the queue.
type Entry struct {
	Media
	Key     string   `json:"key"`
	AddedBy string   `json:"addedBy"`
	Votes   []string `json:"votes,omitempty"` // user ids
	// Auto is the next episode, which nobody asked for: all others go first.
	Auto bool `json:"auto,omitempty"`
}

// Member is one player of one person.
type Member struct {
	ID     string `json:"id"`
	User   string `json:"user"`
	Name   string `json:"name"`
	Device string `json:"device"`
	// State is ready, loading, behind (no longer waited for) or watching (sees
	// the party, plays nothing).
	State string `json:"state"`

	since time.Time
	holds []time.Time
}

// Guest is someone who said they come to a planned party.
type Guest struct {
	User string `json:"user"`
	Name string `json:"name"`
}

// State is what players and pages get.
type State struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Host   string `json:"host"`
	Shared bool   `json:"shared"`
	// Open shows the party to everyone who is signed in, not only by its link.
	Open bool `json:"open"`
	// Invited are people who were asked to come: they see the party like their own.
	Invited []Guest `json:"invited,omitempty"`
	// Starts is when a planned party begins by itself (ms). Zero once it did.
	Starts  int64    `json:"starts,omitempty"`
	Going   []Guest  `json:"going,omitempty"`
	Media   *Media   `json:"media"`
	Queue   []Entry  `json:"queue"`
	Members []Member `json:"members"`
	// Rev changes when players must load or jump; Seq with every change.
	Rev int `json:"rev"`
	Seq int `json:"seq"`
	// Playing is what people asked for, Running whether time goes on: it is false
	// while someone is waited for.
	Playing bool `json:"playing"`
	Running bool `json:"running"`
	// Position (seconds) is where the media is at At (server time, ms).
	Position float64 `json:"position"`
	At       int64   `json:"at"`
}

// Saved is what outlives a restart of the server.
type Saved struct {
	State
	Seen time.Time `json:"seen"`
}

// Room is a party.
type Room struct {
	mu      sync.Mutex
	now     func() time.Time
	s       State
	members map[string]*Member
	seen    time.Time
	keys    int
	timer   *time.Timer
	changed func(State)
}

// New makes a party. changed gets every new state, in order, and must not block.
func New(id, name, host string, now func() time.Time, changed func(State)) *Room {
	return &Room{
		now:     now,
		members: map[string]*Member{},
		seen:    now(),
		changed: changed,
		s:       State{ID: id, Name: name, Host: host, Shared: true, Queue: []Entry{}},
	}
}

// Restore brings a party back after a restart: paused where it was, so that
// nobody misses a part.
func Restore(v Saved, now func() time.Time, changed func(State)) *Room {
	r := New(v.ID, v.Name, v.Host, now, changed)
	r.s = v.State
	r.s.Members, r.s.Running = nil, false
	// The file may be older than what the players last heard: a revision they
	// can't know makes them load again.
	r.s.Rev += 1000
	r.seen = v.Seen
	if r.s.Queue == nil {
		r.s.Queue = []Entry{}
	}
	for range r.s.Queue {
		r.keys++
	}
	for i := range r.s.Queue {
		r.s.Queue[i].Key = r.key()
	}
	return r
}

func (r *Room) key() string {
	r.keys++
	return time.Unix(int64(r.keys), 0).UTC().Format("150405")
}

// position is where the media is at t.
func (r *Room) position(t time.Time) float64 {
	p := r.s.Position
	if r.s.Running {
		p += max(0, float64(t.UnixMilli()-r.s.At)/1000)
	}
	if m := r.s.Media; m != nil && m.Length > 0 {
		p = min(p, m.Length)
	}
	return p
}

func (r *Room) snapshot() State {
	s := r.s
	s.Queue, s.Going = slices.Clone(r.s.Queue), slices.Clone(r.s.Going)
	s.Invited = slices.Clone(r.s.Invited)
	for i := range s.Queue {
		s.Queue[i].Votes = slices.Clone(s.Queue[i].Votes)
	}
	if s.Media != nil {
		m := *s.Media
		s.Media = &m
	}
	s.Members = make([]Member, 0, len(r.members))
	for _, m := range r.members {
		c := *m
		c.holds = nil
		s.Members = append(s.Members, c)
	}
	slices.SortFunc(s.Members, func(a, b Member) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return s
}

// State is the party now.
func (r *Room) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot()
}

// Host is who made the party. It never changes.
func (r *Room) Host() string { return r.s.Host }

// Save is the party to write to disk, with the position of this moment.
func (r *Room) Save() Saved {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.snapshot()
	now := r.now()
	s.Position, s.At, s.Members, s.Playing, s.Running = r.position(now), now.UnixMilli(), nil, false, false
	return Saved{State: s, Seen: r.seen}
}

// Idle is how long nobody has been there.
func (r *Room) Idle() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.members) > 0 {
		return 0
	}
	since := r.seen
	if t := time.UnixMilli(r.s.Starts); r.s.Starts > 0 && t.After(since) {
		since = t
	}
	return r.now().Sub(since)
}

// Close stops the party's timer.
func (r *Room) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.changed = func(State) {}
}

// freeze stops time where it is now.
func (r *Room) freeze() {
	now := r.now()
	r.s.Position = r.position(now)
	r.s.At = now.UnixMilli()
	r.s.Running = false
}

// waited tells whether someone still loads and is worth waiting for, and when to
// stop waiting.
func (r *Room) waited() (bool, time.Duration) {
	now, wait := r.now(), time.Duration(0)
	for _, m := range r.members {
		if m.State != "loading" {
			continue
		}
		left := grace - now.Sub(m.since)
		if left <= 0 {
			m.State = "behind"
			continue
		}
		wait = max(wait, left)
	}
	return wait > 0, wait
}

// settle starts, holds or keeps the media going, then tells everyone.
func (r *Room) settle() {
	if r.s.Starts > 0 {
		r.s.Playing = false
	}
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if r.outside() {
		r.s.Seq++
		r.changed(r.snapshot())
		return
	}
	hold, left := r.waited()
	switch {
	case r.s.Media == nil || !r.s.Playing:
		if r.s.Running {
			r.freeze()
		}
	case hold:
		if r.s.Running {
			r.freeze()
		}
		r.timer = time.AfterFunc(left+10*time.Millisecond, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.settle()
		})
	case !r.s.Running:
		r.s.At = r.now().Add(lead).UnixMilli()
		r.s.Running = true
	}
	r.s.Seq++
	r.changed(r.snapshot())
}

// reload makes every player load or jump, and waits for them.
func (r *Room) reload() {
	r.s.Rev++
	now := r.now()
	for _, m := range r.members {
		if m.State != "watching" {
			m.State, m.since = "loading", now
		}
	}
}

// Join adds a player. Someone who comes in the middle catches up: the others
// are not stopped.
func (r *Room) Join(id, user, name, device string, plays bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := "watching"
	if plays {
		state = "loading"
		if r.s.Running {
			state = "behind"
		}
	}
	m := &Member{ID: id, User: user, Name: name, Device: device, State: state, since: r.now()}
	if old := r.members[id]; old != nil {
		m.holds = old.holds
		// Only its connection was cut: it still has what it loaded, and won't
		// say so again.
		if plays && old.State != "watching" {
			m.State, m.since = old.State, old.since
		}
	}
	r.members[id] = m
	r.settle()
}

// Leave removes a player. The media stops when no player is left.
func (r *Room) Leave(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members[id] == nil {
		return
	}
	delete(r.members, id)
	r.seen = r.now()
	players := 0
	for _, m := range r.members {
		if m.State != "watching" {
			players++
		}
	}
	if players == 0 && r.s.Playing && !r.outside() {
		r.s.Playing = false
	}
	r.settle()
}

// Report is what a player says of itself: ready or loading, for a revision.
func (r *Room) Report(id string, rev int, ready bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[id]
	if m == nil {
		return ErrUnknown
	}
	if m.State == "watching" || rev != r.s.Rev {
		return nil // about a media already gone
	}
	now := r.now()
	switch {
	case ready && m.State != "ready":
		m.State = "ready"
	case !ready && m.State == "ready":
		m.since, m.State = now, "loading"
		if r.s.Running {
			m.holds = slices.DeleteFunc(m.holds, func(t time.Time) bool { return now.Sub(t) > holdWindow })
			if len(m.holds) >= maxHolds {
				m.State = "behind"
			} else {
				m.holds = append(m.holds, now)
			}
		}
	default:
		return nil
	}
	r.settle()
	return nil
}

// outside tells that Jellyfin's apps play, kept together by Jellyfin itself: the
// room then only repeats what Sync says.
func (r *Room) outside() bool { return r.s.Media != nil && r.s.Media.Kind == "jellyfin" }

// Sync is where Jellyfin is with a media, for revision rev.
func (r *Room) Sync(rev int, playing, running bool, position float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rev != r.s.Rev || !r.outside() {
		return
	}
	now := r.now()
	drift := position - r.position(now)
	if r.s.Playing == playing && r.s.Running == running && drift < 1.5 && drift > -1.5 {
		return
	}
	r.s.Playing, r.s.Running, r.s.Position, r.s.At = playing, running, position, now.UnixMilli()
	r.s.Seq++
	r.changed(r.snapshot())
}

// Position is where the media is now.
func (r *Room) Position() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.position(r.now())
}

// May tells whether a user controls the party.
func (r *Room) May(user string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.may(user)
}

func (r *Room) may(user string) error {
	if !r.s.Shared && user != r.s.Host {
		return ErrNotAllowed
	}
	return nil
}

// Play and the other commands take the user who gives them.
func (r *Room) Play(user string) error { return r.set(user, true) }

// Begin plays as soon as the first player has loaded, without a click.
func (r *Room) Begin() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.s.Starts > 0 {
		return
	}
	r.s.Playing = r.s.Media != nil
	if len(r.members) > 0 {
		r.settle()
	}
}

// Plan lets the party begin by itself at a time, and nothing play before. A zero
// time begins now.
func (r *Room) Plan(user string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user != r.s.Host {
		return ErrNotAllowed
	}
	if at.IsZero() {
		r.begin()
		return nil
	}
	if r.s.Playing {
		return ErrBusy
	}
	r.s.Starts = at.UnixMilli()
	r.settle()
	return nil
}

func (r *Room) begin() {
	r.s.Starts, r.s.Playing = 0, r.s.Media != nil
	r.seen = r.now() // people have time to come, however long ago it was planned
	r.settle()
}

// Due begins a planned party when it is time, and says whether it did.
func (r *Room) Due() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.s.Starts == 0 || r.now().UnixMilli() < r.s.Starts {
		return false
	}
	r.begin()
	return true
}

// Coming notes that someone comes to a planned party, or doesn't after all.
func (r *Room) Coming(user, name string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.s.Going = slices.DeleteFunc(r.s.Going, func(g Guest) bool { return g.User == user })
	if on {
		if len(r.s.Going) >= maxGoing {
			return ErrFull
		}
		r.s.Going = append(r.s.Going, Guest{user, name})
	}
	r.settle()
	return nil
}

// Pause stops the media for everyone.
func (r *Room) Pause(user string) error { return r.set(user, false) }

func (r *Room) set(user string, playing bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	if r.s.Media == nil {
		return ErrNothing
	}
	if playing && r.s.Starts > 0 {
		if user != r.s.Host {
			return ErrPlanned
		}
		r.begin()
		return nil
	}
	if r.s.Playing != playing {
		r.s.Playing = playing
		r.settle()
	}
	return nil
}

// Seek moves everyone.
func (r *Room) Seek(user string, position float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	if r.s.Media == nil {
		return ErrNothing
	}
	if !(position >= 0 && position <= maxLength) {
		position = 0
	}
	r.freeze()
	r.s.Position = position
	if l := r.s.Media.Length; l > 0 {
		r.s.Position = min(position, l)
	}
	r.reload()
	r.settle()
	return nil
}

func (r *Room) load(m *Media) {
	r.s.Playing = m != nil
	r.cue(m)
}

func (r *Room) cue(m *Media) {
	r.s.Media, r.s.Position, r.s.At, r.s.Running = m, 0, r.now().UnixMilli(), false
	r.reload()
	r.settle()
}

// Start plays a media now, in place of the current one.
func (r *Room) Start(user string, m Media) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	r.load(&m)
	return nil
}

// Take goes on with what someone watches alone, from where they are.
func (r *Room) Take(user string, m Media, position float64, playing bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	if r.s.Media != nil {
		return ErrBusy
	}
	if !(position >= 0 && position <= maxLength) {
		position = 0
	}
	if m.Length > 0 {
		position = min(position, m.Length)
	}
	r.s.Media, r.s.Position, r.s.At = &m, position, r.now().UnixMilli()
	r.s.Playing, r.s.Running = playing, false
	r.reload()
	r.settle()
	return nil
}

// Add puts a media in the queue. When nothing plays it is loaded at once, and
// starts too unless its owner is still alone: friends are on their way. Of
// several, like the episodes of a season, as many as fit are kept, in order.
// It returns how many. What a guest adds to a host's party only waits in the
// queue.
func (r *Room) Add(user, name string, list ...Media) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(list) == 0 {
		return 0, nil
	}
	var first *Media
	if r.s.Media == nil && r.may(user) == nil {
		first, list = &list[0], list[1:]
	}
	list = list[:min(len(list), maxQueue-len(r.s.Queue))]
	if first == nil && len(list) == 0 {
		return 0, ErrFull
	}
	for _, m := range list {
		r.s.Queue = append(r.s.Queue, Entry{Media: m, Key: r.key(), AddedBy: name, Votes: []string{user}})
	}
	r.sort()
	if first == nil {
		r.settle()
		return len(list), nil
	}
	r.s.Playing = false
	for _, x := range r.members {
		r.s.Playing = r.s.Playing || x.User != user
	}
	r.cue(first)
	return len(list) + 1, nil
}

// Suggest queues what follows the media id by itself, unless something waits already.
func (r *Room) Suggest(id string, m Media) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.s.Media == nil || r.s.Media.ID != id || len(r.s.Queue) > 0 {
		return
	}
	r.s.Queue = append(r.s.Queue, Entry{Media: m, Key: r.key(), AddedBy: "Jellyfin", Auto: true})
	r.settle()
}

// sort puts the most wanted first; equal ones keep their order.
func (r *Room) sort() {
	slices.SortStableFunc(r.s.Queue, func(a, b Entry) int { return len(b.Votes) - len(a.Votes) })
}

// Vote adds or takes back a user's vote for a queued media.
func (r *Room) Vote(user, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.s.Queue {
		if e := &r.s.Queue[i]; e.Key == key {
			if j := slices.Index(e.Votes, user); j >= 0 {
				e.Votes = slices.Delete(e.Votes, j, j+1)
			} else {
				e.Votes = append(e.Votes, user)
			}
			r.sort()
			r.settle()
			return nil
		}
	}
	return nil
}

// Remove takes a media out of the queue.
func (r *Room) Remove(user, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	r.s.Queue = slices.DeleteFunc(r.s.Queue, func(e Entry) bool { return e.Key == key })
	r.settle()
	return nil
}

// Clear empties the queue.
func (r *Room) Clear(user string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	r.s.Queue = []Entry{}
	r.settle()
	return nil
}

// Next plays the head of the queue. rev is the revision it was asked for: every
// player says when a media ends, and only the first one counts.
func (r *Room) Next(user string, rev int, ended bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !ended {
		if err := r.may(user); err != nil {
			return err
		}
	}
	if rev != r.s.Rev || (r.s.Media == nil && (ended || len(r.s.Queue) == 0)) {
		return nil
	}
	if ended && r.s.Media.Length > 0 && r.position(r.now()) < r.s.Media.Length-10 {
		return nil // one player stopped early, not the media
	}
	if ended && r.s.Media.Length == 0 && !r.believed(user) {
		return nil
	}
	if len(r.s.Queue) == 0 {
		r.load(nil)
		return nil
	}
	m := r.s.Queue[0].Media
	r.s.Queue = slices.Delete(r.s.Queue, 0, 1)
	r.load(&m)
	return nil
}

// Stop ends the media for everyone. The queue stays, for later.
func (r *Room) Stop(user string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.may(user); err != nil {
		return err
	}
	if r.s.Media != nil {
		r.load(nil)
	}
	return nil
}

// Rename gives the party another name.
func (r *Room) Rename(user, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user != r.s.Host {
		return ErrNotAllowed
	}
	r.s.Name = name
	r.settle()
	return nil
}

// Share lets everyone control the party, or the host alone.
func (r *Room) Share(user string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user != r.s.Host {
		return ErrNotAllowed
	}
	r.s.Shared = on
	r.settle()
	return nil
}

// Invite notes who was asked to come.
func (r *Room) Invite(people []Guest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.s.Invited = slices.Clone(people[:min(len(people), maxGoing)])
	r.settle()
}

// Reveal shows the party to everyone who is signed in, or hides it again.
func (r *Room) Reveal(user string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user != r.s.Host {
		return ErrNotAllowed
	}
	r.s.Open = on
	r.settle()
	return nil
}

// believed tells whether a user's player may say how long a media is, or that
// one without a length is over: it moves everyone on. When the host controls
// alone, only the host's own player may, if there is one.
func (r *Room) believed(user string) bool {
	if r.outside() || r.may(user) == nil {
		return true
	}
	for _, m := range r.members {
		if m.User == r.s.Host && m.State != "watching" {
			return false
		}
	}
	return true
}

// Length is set by the first player that knows it.
func (r *Room) Length(id string, rev int, length float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, by := r.s.Media, r.members[id]
	if by != nil && rev == r.s.Rev && m != nil && m.Length == 0 && length > 0 && length <= maxLength && r.believed(by.User) {
		m.Length = length
		r.settle()
	}
}
