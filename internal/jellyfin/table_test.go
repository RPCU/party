package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RPCU/party/internal/room"
)

// bridge is a small Jellyfin: accounts a and b, one app each.
type bridge struct {
	mu     sync.Mutex
	open   map[string]bool // account
	in     []string
	state  string
	denied map[string]bool
	hidden map[string]bool // account and film
	log    []string
	groups int
	app    string
	at     float64            // where the group is, in film f; 0 is an old bridge
	told   map[string]float64 // where an app says it is
	tracks Tracks             // of every app
	dead   bool               // it restarts
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dead {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	q, path := r.URL.Query(), strings.TrimPrefix(r.URL.Path, "/PartyBridge/")
	group := map[string]any{"GroupId": "g", "State": b.state, "Participants": b.in}
	if b.at > 0 {
		group["Position"], group["Item"] = int64(b.at*ticks), "f"
	}
	switch {
	case path == "Account" && q.Get("subject") != "stranger":
		json.NewEncoder(w).Encode(Account{ID: q.Get("subject"), Name: q.Get("subject")})
	case path == "Items":
		list := []Found{}
		if !b.hidden[q.Get("user")+" "+q.Get("item")] {
			list = append(list, Found{ID: q.Get("item"), Type: "Movie"})
		}
		json.NewEncoder(w).Encode(list)
	case path == "Devices":
		list := []Device{}
		if u := q.Get("user"); b.open[u] {
			d := Device{ID: "s-" + u, App: b.app, Name: "tv-" + u}
			if told, ok := b.told[u]; ok {
				guess, was := int64((told+1)*ticks), int64(told*ticks)
				d.Playing, d.Position, d.Told = "f", &guess, &was
			}
			list = append(list, d)
		}
		json.NewEncoder(w).Encode(list)
	case path == "Tracks" && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(b.tracks)
	case path == "Tracks":
		var in struct {
			Session, Kind string
			Index         int
		}
		json.NewDecoder(r.Body).Decode(&in)
		b.log = append(b.log, fmt.Sprint(in.Kind, " ", in.Index, " ", strings.TrimPrefix(in.Session, "s-")))
	case path == "Say":
		var in struct{ Session, Text string }
		json.NewDecoder(r.Body).Decode(&in)
		b.log = append(b.log, "say "+strings.TrimPrefix(in.Session, "s-")+" "+in.Text)
	case path == "Memory" && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(Memory{Position: 42})
	case path == "Memory":
		var in Memory
		json.NewDecoder(r.Body).Decode(&in)
		b.log = append(b.log, fmt.Sprint("remember ", in.Position))
	case path == "Groups":
		var in struct{ Session string }
		json.NewDecoder(r.Body).Decode(&in)
		b.groups++
		b.in, b.state = []string{strings.TrimPrefix(in.Session, "s-")}, "Idle"
		group["Participants"], group["State"] = b.in, b.state
		json.NewEncoder(w).Encode(group)
	case strings.HasPrefix(path, "Groups/") && r.Method == http.MethodGet && len(b.in) > 0:
		json.NewEncoder(w).Encode(group)
	case strings.HasPrefix(path, "Groups/") && r.Method == http.MethodPost:
		var in struct{ Do, Session string }
		json.NewDecoder(r.Body).Decode(&in)
		who := strings.TrimPrefix(in.Session, "s-")
		b.log = append(b.log, in.Do+" "+who)
		switch in.Do {
		case "join":
			if !b.denied[who] && !slices.Contains(b.in, who) {
				b.in = append(b.in, who)
			}
		case "leave":
			b.in = slices.DeleteFunc(b.in, func(x string) bool { return x == who })
		case "close":
			delete(b.told, who)
		case "play", "seek":
			b.state = "Waiting"
		case "pause":
			b.state = "Paused"
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (b *bridge) set(f func()) { b.mu.Lock(); defer b.mu.Unlock(); f() }

func (b *bridge) did(what string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.log, what)
}

func setup(t *testing.T) (*bridge, *Supervisor, *room.Room, func(string)) {
	t.Helper()
	b := &bridge{app: "mpv", open: map[string]bool{"a": true, "b": true}, denied: map[string]bool{}, hidden: map[string]bool{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	s := &Supervisor{Client: NewClient(srv.URL, "k"), Issuer: "i", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Changed: func(string, []Seat) {}}
	r := room.New("p", "P", "a", time.Now, func(room.State) {})
	r.Join("m-a", "a", "A", "", true)
	r.Join("m-b", "b", "B", "", true)
	if _, err := r.Add("a", "A", room.Media{Kind: "jellyfin", ID: "f", Length: 6000}); err != nil {
		t.Fatal(err)
	}
	return b, s, r, func(want string) {
		t.Helper()
		s.Tick(t.Context(), map[string]*room.Room{"p": r})
		got := []string{}
		for _, x := range s.Seats("p") {
			got = append(got, x.Status)
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("seats: %v, want %s", got, want)
		}
	}
}

func TestEveryoneThenPlay(t *testing.T) {
	b, s, r, look := setup(t)
	look("none none")
	s.Choose(context.Background(), "p", r, "a", "A", "tv-a")
	look("joined none")
	if b.did("play a") {
		t.Fatal("starts while someone still chooses")
	}
	b.set(func() { b.open["b"] = false })
	s.Choose(context.Background(), "p", r, "b", "B", "tv-b")
	look("joined waiting")
	b.set(func() { b.open["b"] = true }) // the TV is switched on
	look("joined joined")
	if !b.did("join b") || !(b.did("play a") || b.did("play b")) || b.groups != 1 {
		t.Fatalf("%v", b.log)
	}
	b.set(func() { b.state = "Playing" })
	look("joined joined")
	if !r.State().Running {
		t.Fatal("the party doesn't follow")
	}
	b.set(func() { b.state = "Paused" }) // in an app
	look("joined joined")
	if r.State().Playing {
		t.Fatal("a pause in an app is not repeated")
	}
	if err := r.Start("a", room.Media{Kind: "youtube", ID: "x"}); err != nil {
		t.Fatal(err)
	}
	look("open open")
	if !b.did("leave a") || !b.did("leave b") {
		t.Fatal("the apps stay in the group")
	}
}

func TestStartWithoutWaiting(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(context.Background(), "p", r, "a", "A", "tv-a")
	look("joined none")
	if err := s.Control(context.Background(), "p", r, "resume", 0); err != nil {
		t.Fatal(err)
	}
	look("joined none")
	if !b.did("play a") {
		t.Fatal("doesn't start")
	}
}

func TestComingAndGoing(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(context.Background(), "p", r, "a", "A", "tv-a")
	s.Choose(context.Background(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	// The app closes, then opens again: it comes back by itself.
	b.set(func() { b.open["b"], b.in = false, []string{"a"} })
	look("joined waiting")
	b.set(func() { b.open["b"] = true })
	look("joined joined")
	// Its owner leaves in the app: it is not pulled back.
	b.set(func() { b.in = []string{"a"} })
	look("joined left")
	look("joined left")
	// Jellyfin restarts: the group is made again.
	b.set(func() { b.in, b.dead = nil, true })
	look("joined left")
	b.set(func() { b.dead = false })
	look("joined left")
	if b.groups != 2 {
		t.Fatalf("%d groups", b.groups)
	}
}

func TestTheEnd(t *testing.T) {
	b, s, r, look := setup(t)
	if _, err := r.Add("a", "A", room.Media{Kind: "jellyfin", ID: "second", Length: 60}); err != nil {
		t.Fatal(err)
	}
	s.Choose(context.Background(), "p", r, "a", "A", "tv-a")
	s.Choose(context.Background(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.state = "Playing" })
	r.Sync(r.State().Rev, true, true, 5990)
	b.set(func() { b.in = []string{"a"} }) // b's app stops a little early
	look("joined open")
	r.Sync(r.State().Rev, true, true, 5999.9)
	look("joined open")
	if m := r.State().Media; m == nil || m.ID != "second" {
		t.Fatalf("%+v", m)
	}
	look("joined joined")
	b.set(func() { b.in = []string{"a"} }) // b's app leaves late
	look("joined open")
	time.Sleep(1010 * time.Millisecond)
	look("joined joined")
	r.Sync(r.State().Rev, true, true, 59.9)
	look("joined joined")
	if r.State().Media != nil {
		t.Fatal("never ends")
	}
	look("open open")
}

func TestDeniedAndUnknown(t *testing.T) {
	b, s, r, look := setup(t)
	b.set(func() { b.denied["b"] = true })
	s.Choose(context.Background(), "p", r, "a", "A", "tv-a")
	s.Choose(context.Background(), "p", r, "b", "B", "tv-b")
	r.Join("m-c", "stranger", "C", "", true)
	for range 4 {
		s.Tick(context.Background(), map[string]*room.Room{"p": r})
		time.Sleep(1010 * time.Millisecond)
	}
	look("joined denied account")
}

func TestEndedPartyLeavesJellyfin(t *testing.T) {
	b, s, _, look := setup(t)
	look("none none")
	s.Choose(t.Context(), "p", s.tables["p"].room, "a", "A", "tv-a")
	look("joined none")
	s.Tick(t.Context(), map[string]*room.Room{})
	if !b.did("leave a") || len(s.Seats("p")) != 0 {
		t.Fatalf("the app stayed: %v", b.log)
	}
}

func TestNextEpisodeDoesNotWaitForThoseWithoutAnApp(t *testing.T) {
	b, s, r, look := setup(t)
	look("none none")
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	if _, err := r.Add("a", "A", room.Media{Kind: "jellyfin", ID: "g", Length: 6000}); err != nil {
		t.Fatal(err)
	}
	if err := s.Control(t.Context(), "p", r, "resume", 0); err != nil {
		t.Fatal(err)
	}
	look("joined none")
	if !b.did("play a") {
		t.Fatalf("not started: %v", b.log)
	}
	b.set(func() { b.log = nil })
	if err := r.Next("a", r.State().Rev, false); err != nil {
		t.Fatal(err)
	}
	look("joined none")
	look("joined none")
	if !b.did("play a") {
		t.Fatalf("the next one waits for B: %v", b.log)
	}
}

func TestWhoCantSeeTheFilmDoesNotStopTheOthers(t *testing.T) {
	b, s, r, look := setup(t)
	b.set(func() { b.hidden["a g"] = true })
	if _, err := r.Add("b", "B", room.Media{Kind: "jellyfin", ID: "g", Length: 6000}); err != nil {
		t.Fatal(err)
	}
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.log = nil })
	if err := r.Next("b", r.State().Rev, false); err != nil {
		t.Fatal(err)
	}
	look("denied joined")
	if !b.did("leave a") || !b.did("play b") || b.groups != 1 {
		t.Fatalf("%v", b.log)
	}
	if err := r.Start("a", room.Media{Kind: "jellyfin", ID: "f", Length: 6000}); err != nil {
		t.Fatal(err)
	}
	look("joined joined") // the next one is for everyone again
}

func TestAnAppIsInOnePartyOnly(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	look("joined none")
	other := room.New("q", "Q", "a", time.Now, func(room.State) {})
	s.Choose(t.Context(), "q", other, "a", "A", "tv-a")
	b.set(func() { b.log, b.in = nil, nil }) // Jellyfin moves it to the other group
	look("left none")
	if b.did("join a") || b.groups != 1 {
		t.Fatalf("taken back: %v, %d groups", b.log, b.groups)
	}
}

func TestPatienceForEveryWait(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.state = "Playing" })
	look("joined joined")
	s.tables["p"].push = time.Now().Add(-time.Minute) // play was pressed a while ago
	look("joined joined")
	b.set(func() { b.state = "Waiting" }) // someone's app loads
	look("joined joined")
	if b.did("resume a") || b.did("resume b") {
		t.Fatal("nobody waits for it")
	}
}

func TestTheFirstLoadGetsItsTime(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	look("joined none")
	if err := s.Control(t.Context(), "p", r, "resume", 0); err != nil { // without waiting for b
		t.Fatal(err)
	}
	look("joined none")
	if !b.did("play a") {
		t.Fatalf("not started: %v", b.log)
	}
	if !s.tables["p"].push.IsZero() {
		t.Fatal("hurries an app that has just begun to load")
	}
	s.tables["p"].since = time.Now().Add(-eager - time.Second)
	look("joined none")
	if b.did("resume a") {
		t.Fatal("goes on after a few seconds")
	}
	s.tables["p"].since = time.Now().Add(-stuck - time.Second)
	look("joined none")
	if !b.did("resume a") {
		t.Fatal("waits for ever")
	}
}

func TestAnotherAccount(t *testing.T) {
	b, s, r, look := setup(t)
	s.Changed = func(string, []Seat) {}
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.log = nil })
	s.Forget(t.Context(), "b")
	if !b.did("leave b") || b.did("leave a") {
		t.Fatalf("%v", b.log)
	}
	look("joined none") // to choose again
}

// An app that doesn't start again after a pause is helped, the others are left
// alone, and it doesn't drag the party back.
func TestFrozenApp(t *testing.T) {
	b, s, r, look := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.state, b.at = "Playing", 100 })
	look("joined joined")
	tb := s.table("p", r)
	// said lets both apps speak, long enough after the last time.
	said := func(at, a, bb float64) {
		t.Helper()
		b.set(func() { b.at, b.told = at, map[string]float64{"a": a, "b": bb} })
		tb.mu.Lock()
		tb.since = tb.since.Add(-10 * time.Second)
		if !tb.hold.IsZero() {
			tb.hold = tb.hold.Add(-10 * time.Second)
		}
		for _, x := range tb.seats {
			x.heard, x.calm = x.heard.Add(-10*time.Second), x.calm.Add(-13*time.Second)
		}
		tb.mu.Unlock()
		look("joined joined")
	}
	said(110, 110.4, 17.7)
	if b.did("reopen b") || b.did("nudge b") {
		t.Fatal("helped after one report: it may only be loading")
	}
	said(115, 114.8, 17.7)
	if !b.did("reopen b") || b.did("reopen a") || b.did("nudge a") {
		t.Fatalf("%v", b.log)
	}
	if p := r.Position(); p < 114 || p > 117 {
		t.Fatalf("the party is at %v, dragged by the frozen app", p)
	}
	if !b.did("pause b") || b.state != "Paused" {
		t.Fatalf("nobody waits for the app: %v", b.log)
	}
	b.set(func() { delete(b.told, "b") }) // it closes the film
	look("joined joined")
	if st := r.State(); !st.Playing || st.Running || b.did("resume b") {
		t.Fatalf("%v %v %v", st.Playing, st.Running, b.log)
	}
	b.set(func() { b.told["b"] = 115 }) // and has it open again
	look("joined joined")
	if !b.did("resume a") && !b.did("resume b") {
		t.Fatalf("everyone still waits: %v", b.log)
	}
	b.set(func() { b.state = "Playing" })
	said(120, 120, 109) // it plays again, but late
	said(125, 125, 114)
	said(130, 130, 119)
	if !b.did("nudge b") {
		t.Fatalf("not moved: %v", b.log)
	}
	for at := 135.0; at < 400; at += 5 {
		b.set(func() { b.state = "Playing" })
		said(at, at, 17.7)
	}
	n := 0
	b.set(func() {
		for _, l := range b.log {
			if strings.HasPrefix(l, "nudge") || strings.HasPrefix(l, "reopen") {
				n++
			}
		}
	})
	if n != maxNudges || b.did("nudge a") || b.did("reopen a") {
		t.Fatalf("helped %d times: %v", n, b.log)
	}
}

// Someone plays the film in their app while the party is paused, as after a
// restart: the group would stop it, so the party starts from there. An open film
// is closed first in the app that gets stuck otherwise.
func TestPlayedInTheApp(t *testing.T) {
	b, s, r, look := setup(t)
	if err := r.Pause("a"); err != nil {
		t.Fatal(err)
	}
	b.set(func() { b.open["b"], b.app, b.told = false, "Moonfin for Android TV", map[string]float64{} })
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	look("joined none")
	if b.did("play a") || b.did("close a") {
		t.Fatalf("starts a paused party by itself: %v", b.log)
	}
	b.set(func() { b.told["a"] = 42 })
	look("joined none")
	if !b.did("close a") || b.did("play a") {
		t.Fatalf("%v", b.log)
	}
	tb := s.table("p", r)
	tb.mu.Lock()
	for _, x := range tb.seats {
		x.closed = x.closed.Add(-2 * time.Second)
	}
	tb.mu.Unlock()
	look("joined none")
	if !b.did("play a") {
		t.Fatalf("doesn't start: %v", b.log)
	}
	if st := r.State(); !st.Playing || st.Position != 42 {
		t.Fatalf("%v %v", st.Playing, st.Position)
	}
}

// MPV Shim whose mpv was closed as it joined plays on its own.
func TestDeafApp(t *testing.T) {
	b, s, r, look := setup(t)
	b.set(func() { b.app = "Jellyfin MPV Shim" })
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.state, b.at, b.told = "Waiting", 0.01, map[string]float64{"a": 4} })
	tb := s.table("p", r)
	later := func(d time.Duration) {
		s.Tick(t.Context(), map[string]*room.Room{"p": r})
		tb.mu.Lock()
		tb.since = tb.since.Add(-d)
		for _, x := range tb.seats {
			x.heard, x.calm = x.heard.Add(-d), x.calm.Add(-d)
		}
		tb.mu.Unlock()
		s.Tick(t.Context(), map[string]*room.Room{"p": r})
	}
	later(5 * time.Second)
	if !b.did("rejoin a") || b.did("resume a") {
		t.Fatalf("%v", b.log)
	}

	// One that is 18 s ahead all the same.
	b.set(func() { b.log, b.state, b.at, b.told = nil, "Playing", 100, map[string]float64{"a": 118} })
	later(16 * time.Second)
	b.set(func() { b.at, b.told = 116, map[string]float64{"a": 134} })
	later(16 * time.Second)
	if !b.did("rejoin a") || b.did("nudge a") || b.did("reopen a") {
		t.Fatalf("%v", b.log)
	}
	_ = look
}

func TestClosedByItsOnlyWatcher(t *testing.T) {
	b, s, r, tick := setup(t)
	b.set(func() { b.open["b"] = false })
	r.Leave("m-b")
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	if err := r.Play("a"); err != nil {
		t.Fatal(err)
	}
	tick("joined")
	b.set(func() { b.state = "Playing" })
	tick("joined")
	if b.groups != 1 || !r.State().Playing {
		t.Fatal("the film didn't start", b.groups)
	}
	b.set(func() { b.in = nil }) // the app closed the film and left
	tick("shut")
	tick("shut")
	if b.groups != 1 || r.State().Playing {
		t.Fatal("the film came back by itself", b.groups, r.State().Playing)
	}
	if err := r.Play("a"); err != nil {
		t.Fatal(err)
	}
	tick("joined")
	if b.groups != 2 || !r.State().Playing {
		t.Fatal("play didn't open it again", b.groups)
	}
	// Jellyfin restarts: it goes on by itself.
	b.set(func() { b.state = "Playing" })
	tick("joined")
	b.set(func() { b.in, b.dead = nil, true })
	tick("joined")
	b.set(func() { b.dead = false })
	tick("joined")
	if b.groups != 3 || !r.State().Playing {
		t.Fatal("a restart stopped the party", b.groups)
	}
}

func TestKilledPlayer(t *testing.T) {
	b, s, r, tick := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	if err := r.Play("a"); err != nil {
		t.Fatal(err)
	}
	tick("joined joined")
	b.set(func() { b.state, b.at, b.told = "Playing", 100, map[string]float64{"a": 100, "b": 100} })
	tick("joined joined")
	kill := func(who string) {
		b.set(func() { delete(b.told, who) }) // still in the group
		tb := s.table("p", r)
		s.Tick(t.Context(), map[string]*room.Room{"p": r})
		tb.mu.Lock()
		for _, x := range tb.seats {
			if !x.gone.IsZero() {
				x.gone = x.gone.Add(-closing)
			}
		}
		tb.mu.Unlock()
	}
	kill("b")
	tick("joined left")
	if !b.did("leave b") || !r.State().Playing {
		t.Fatal("one closed player stopped the others")
	}
	kill("a")
	s.Tick(t.Context(), map[string]*room.Room{"p": r})
	tick("shut left")
	if !b.did("leave a") || r.State().Playing || b.groups != 1 {
		t.Fatal("the party went on without a player", r.State().Playing, b.groups)
	}
	if err := r.Play("a"); err != nil {
		t.Fatal(err)
	}
	b.set(func() { b.state = "Playing" })
	for range 3 { // the film takes a moment to open again
		tick("joined left")
		b.set(func() { b.state = "Playing" })
	}
	if b.groups != 2 || !r.State().Playing {
		t.Fatal("play didn't bring it back", b.groups)
	}
}

func TestReactionsInTheApp(t *testing.T) {
	b, s, r, tick := setup(t)
	b.app = "Jellyfin Web"
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	if err := r.Play("a"); err != nil {
		t.Fatal(err)
	}
	tick("joined none")
	s.React("p", "👏", "A")
	s.React("p", "🔥", "B")
	time.Sleep(time.Second)
	if !b.did("say a 👏 A   🔥 B") {
		t.Fatal(b.log)
	}
	b.set(func() { b.app, b.log = "Moonfin for iOS", nil })
	tick("joined none")
	s.React("p", "👏", "A")
	time.Sleep(time.Second)
	if b.did("say a 👏 A") {
		t.Fatal("it covers the film there")
	}
}

func TestStuckMoonfinIsSeenAtOnce(t *testing.T) {
	now := time.Now()
	since := now.Add(-3 * time.Second)
	film := &room.Media{Kind: "jellyfin", ID: "f", Length: 6000}
	report := func(app string, was, told float64) string {
		x := &Seat{told: int64(was * ticks), heard: now.Add(-5 * time.Second)}
		at := int64(told * ticks)
		return x.check(Device{App: app, Playing: "f", Told: &at, Age: 100}, film, 103, now, since)
	}
	if got := report("Moonfin for Android TV", 100, 100); got != "reopen" {
		t.Errorf("stuck: %q", got)
	}
	if got := report("Moonfin for Android TV", 100, 102.9); got != "" {
		t.Errorf("fine: %q", got)
	}
	if got := report("Jellyfin Web", 100, 100); got != "" {
		t.Errorf("another app may only speak late: %q", got)
	}
}

func TestATestOfThePlayer(t *testing.T) {
	b, s, r, tick := setup(t)
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	tick("joined none")
	if err := s.Test(t.Context(), "p", r, "a", "A", "tv-b"); !errors.Is(err, ErrNone) {
		t.Fatal("a device that isn't open:", err)
	}
	if err := s.Test(t.Context(), "p", r, "a", "A", "tv-a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Test(t.Context(), "p", r, "a", "A", "tv-a"); !errors.Is(err, ErrBusy) {
		t.Fatal("two at once:", err)
	}
	tb := s.table("p", r)
	tb.mu.Lock()
	tb.began = true // the party begins: it has the app back
	tb.mu.Unlock()
	for range 100 {
		if x, _ := s.Tested("a"); x.Done {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if x, _ := s.Tested("a"); !x.Done || x.Stopped != "party" {
		t.Fatalf("%+v", x)
	}
	if !b.did("remember 42") || chosen(s.Seats("p"), "a") != "tv-a" {
		t.Fatal("not as it was before", b.log, s.Seats("p"))
	}
	if err := s.Test(t.Context(), "p", r, "a", "A", "tv-a"); !errors.Is(err, ErrPlaying) {
		t.Fatal("while the film is on:", err)
	}
}

func TestConverting(t *testing.T) {
	speed := func(v float64) *float64 { return &v }
	start := time.Date(2026, 12, 30, 17, 0, 0, 0, time.UTC)
	x := &Seat{Status: "joined", session: "tv", Devices: []Device{{ID: "tv", Speed: speed(0.5)}, {ID: "phone", Speed: speed(2)}}}
	for _, step := range []struct {
		after time.Duration
		speed *float64
		slow  bool
	}{
		{0, speed(0.5), false},                // slow right after a start: not yet
		{10 * time.Second, speed(0.5), false}, // still under 15 s
		{16 * time.Second, speed(0.5), true},
		{20 * time.Second, speed(1.4), false}, // caught up
		{21 * time.Second, speed(0.6), false}, // counts again from here
		{30 * time.Second, nil, false},        // plays the file as it is
	} {
		x.Devices[0].Speed = step.speed
		x.converting(start.Add(step.after))
		if x.Slow != step.slow {
			t.Fatalf("after %v at speed %v: slow = %v, want %v", step.after, step.speed, x.Slow, step.slow)
		}
	}
	// Only the app in use counts, and only once it joined.
	x.Devices[0].Speed, x.crawls = speed(0.5), start
	x.Status = "open"
	if x.converting(start.Add(time.Minute)); x.Slow {
		t.Fatal("an app that hasn't joined is slow")
	}
	x.Status, x.session = "joined", "phone"
	x.Devices[1].Speed = speed(0.5)
	x.converting(start)
	x.Devices[1].Speed = speed(3)
	if x.converting(start.Add(time.Minute)); x.Slow {
		t.Fatal("the phone in use is fast, yet slow")
	}
}

func TestConvertsForTheChosenApp(t *testing.T) {
	why := func(s string) *string { return &s }
	now := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	x := &Seat{Status: "waiting", Want: "Shield", Devices: []Device{
		{ID: "tv", Name: "Shield", Converts: why("a bitrate above its quality setting")},
		{ID: "pc", Name: "Firefox", Converts: why("HEVC video")},
		{ID: "old", Name: "Phone"}, // never said what it plays
	}}
	if x.converting(now); x.Converts != "a bitrate above its quality setting" {
		t.Fatalf("before it joined: %q", x.Converts)
	}
	x.Status, x.session = "joined", "pc" // another app took the seat
	if x.converting(now); x.Converts != "HEVC video" {
		t.Fatalf("the app in use: %q", x.Converts)
	}
	x.Devices[1].Converts = why("")
	if x.converting(now); x.Converts != "" {
		t.Fatalf("plays it as it is, yet: %q", x.Converts)
	}
	x.session, x.Want = "old", "Phone"
	if x.converting(now); x.Converts != "" {
		t.Fatalf("unknown, yet: %q", x.Converts)
	}
}
