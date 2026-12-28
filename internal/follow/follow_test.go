package follow

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/server"
	"github.com/RPCU/party/internal/store"
)

// player is an mpv without pictures.
type player struct {
	mu     sync.Mutex
	conn   net.Conn
	paused bool
	speed  float64
	pos    float64
	since  time.Time
	loads  int
	start  float64
}

func (p *player) at() float64 {
	if p.paused {
		return p.pos
	}
	return p.pos + time.Since(p.since).Seconds()*p.speed
}

func (p *player) say(v any) { b, _ := json.Marshal(v); p.conn.Write(append(b, '\n')) }

func (p *player) press(paused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pos, p.since, p.paused = p.at(), time.Now(), paused
	p.say(map[string]any{"event": "property-change", "name": "pause", "data": paused})
}

func (p *player) serve(l net.Listener) {
	c, err := l.Accept()
	if err != nil {
		return
	}
	p.conn = c
	for in := bufio.NewScanner(c); in.Scan(); {
		var q struct {
			Command []any `json:"command"`
			ID      int   `json:"request_id"`
		}
		_ = json.Unmarshal(in.Bytes(), &q)
		p.mu.Lock()
		var data any
		moved := false
		now := p.at()
		switch q.Command[0] {
		case "loadfile":
			p.loads++
			p.pos, p.since, moved = p.start, time.Now(), true
		case "seek":
			p.pos, p.since, moved = q.Command[1].(float64), time.Now(), true
		case "set_property":
			p.pos, p.since = now, time.Now()
			switch v := q.Command[2].(type) {
			case bool:
				p.paused = v
			case float64:
				p.speed = v
			case string:
				if q.Command[1] == "start" {
					p.start, _ = strconv.ParseFloat(v, 64)
				}
			}
		case "get_property":
			data = map[any]any{"time-pos": now, "duration": 600.0}[q.Command[1]]
		}
		p.say(map[string]any{"error": "success", "data": data, "request_id": q.ID})
		if moved {
			p.say(map[string]any{"event": "playback-restart"})
		}
		p.mu.Unlock()
	}
}

// output is what a follower says.
type output struct {
	mu sync.Mutex
	b  strings.Builder
}

func (o *output) Write(p []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(p) }

func (o *output) String() string { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

func TestFollow(t *testing.T) {
	out := &output{}
	yt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"title":"Song"}`) }))
	defer yt.Close()
	st, err := store.Open("", func(string, room.State) {})
	if err != nil {
		t.Fatal(err)
	}
	app, err := server.New(config.Config{Demo: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), st, nil, &media.YouTube{Base: yt.URL, HTTP: yt.Client()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	defer app.Close()
	c := &Client{Base: srv.URL}
	c.Token, err = c.Link(t.Context(), "test", func(address string) {
		if _, err := http.Post(srv.URL+"/api/"+address[1:len("/link")]+"/"+address[len("/link?code="):], "application/json", nil); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Start(t.Context(), []string{"https://youtu.be/dQw4w9WgXcQ"}, 42, false)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "mpv")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	p := &player{speed: 1, paused: true, since: time.Now()}
	go p.serve(l)
	commands, done := make(chan string), make(chan error, 1)
	go func() {
		done <- Run(context.Background(), c, Options{Party: id, Socket: socket, Source: "%s", Say: out, Commands: commands})
	}()
	r := st.Party(id)
	until := func(what string, ok func(room.State) bool) {
		t.Helper()
		for range 300 {
			if ok(r.State()) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("never: %s: %+v", what, r.State())
	}
	until("ready", func(s room.State) bool {
		return len(s.Members) == 1 && s.Members[0].State == "ready" && s.Media.Length == 600 && s.Position == 42
	})
	commands <- "react 👏"
	for range 300 {
		if strings.Contains(out.String(), `"react":{"emoji":"👏"`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out.String(), `"react":{"emoji":"👏"`) {
		t.Fatalf("no reaction came: %s", out.String())
	}
	commands <- "play"
	until("runs", func(s room.State) bool { return s.Running && time.Now().UnixMilli() > s.At+900 })
	p.mu.Lock()
	gap := p.at() - r.Position()
	p.mu.Unlock()
	if math.Abs(gap) > 0.1 {
		t.Errorf("%.3f s off", gap)
	}
	p.press(true)
	until("a pause in mpv reaches the party", func(s room.State) bool { return !s.Playing })
	commands <- "seek 100"
	until("back in place", func(s room.State) bool { return s.Position == 100 && s.Members[0].State == "ready" })
	who := r.State().Members[0]
	r.Leave(who.ID) // away too long: the server forgot that mpv is ready
	r.Join(who.ID, who.User, who.Name, who.Device, true)
	until("ready again", func(s room.State) bool { return len(s.Members) == 1 && s.Members[0].State == "ready" })
	p.mu.Lock()
	p.say(map[string]any{"event": "end-file", "reason": "eof"})
	p.mu.Unlock()
	time.Sleep(200 * time.Millisecond) // the end comes first, not both at once
	commands <- "seek 50"
	until("back after the end", func(s room.State) bool { return s.Position == 50 && s.Members[0].State == "ready" })
	commands <- "leave"
	if err := <-done; err != nil {
		t.Error(err)
	}
	until("gone", func(s room.State) bool { return len(s.Members) == 0 })
	if p.loads != 2 {
		t.Errorf("loaded %d times", p.loads)
	}
}
