package follow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/RPCU/party/internal/room"
)

// Options of a follower.
type Options struct {
	Party  string
	Device string
	Socket string
	// Source is the address of a video, %s being its id.
	Source string
	// Say gets one line of JSON for each change, and with Late how far mpv is
	// from the party, five times a second.
	Say  io.Writer
	Late bool
	// Hide shows a window for videos only.
	Hide bool
	// Commands are lines: play, pause, next, seek SECONDS, add LINK, react EMOJI,
	// vote KEY, fix, screen NAME (where a film plays; nothing for none), leave.
	// Their end is a leave.
	Commands <-chan string
}

const (
	near = 0.012 // close enough, seconds
	off  = 0.035 // worth correcting
	jump = 0.4   // too far for a change of speed: mpv jumps fast
)

type follower struct {
	Options
	c   *Client
	p   *mpv
	ctx context.Context

	s       room.State
	loaded  string // the media mpv has
	rev     int    // the revision mpv is at
	ready   bool   // in place, for rev
	over    bool   // mpv closed it, at its end or for an error
	stalled bool
	paused  bool // what we told mpv
	speed   float64
	quiet   time.Time // don't judge mpv until then
	late    []float64
	kick    *time.Timer
}

// Run follows a party in the mpv behind Socket until it is over or mpv closes.
func Run(ctx context.Context, c *Client, o Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p, err := dial(ctx, o.Socket)
	if err != nil {
		return err
	}
	defer p.conn.Close()
	for i, name := range []string{"pause", "paused-for-cache", "duration"} {
		if _, err := p.call("observe_property", i+1, name); err != nil {
			return err
		}
	}
	// It stays open between two videos; one we were lent closes as it did before.
	_ = p.set("idle", "yes")
	c.member = rand.Text()
	go c.clock(ctx)
	heard, failed := make(chan said), make(chan error, 1)
	go func() { failed <- c.listen(ctx, o.Party, o.Device, heard) }()
	f := &follower{Options: o, c: c, p: p, ctx: ctx, rev: -1, paused: true, speed: 1, kick: time.NewTimer(time.Hour)}
	defer func() { // tell it, even when ctx is over
		bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = c.do(bye, o.Party, "leave", nil)
		_ = p.set("speed", 1)
		_ = p.set("idle", "no")
	}()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case s := <-heard:
			if s.state != nil {
				f.update(*s.state)
			} else {
				f.say(map[string]any{s.kind: s.data})
			}
		case e, ok := <-p.events:
			if !ok {
				return nil // its window was closed
			}
			f.event(e)
		case line, ok := <-o.Commands:
			if !ok || line == "leave" {
				return nil
			} else if err := f.command(line); err != nil {
				f.say(map[string]any{"error": err.Error()})
			}
		case <-f.kick.C:
			f.start()
		case <-tick.C:
			f.steer()
		}
	}
}

func (f *follower) say(v any) {
	if b, err := json.Marshal(v); err == nil && f.Say != nil {
		fmt.Fprintf(f.Say, "%s\n", b)
	}
}

func (f *follower) command(line string) error {
	what, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	more := map[string]any{}
	switch what {
	case "play", "pause", "fix":
	case "react":
		more["name"] = rest
	case "vote":
		more["key"] = rest
	case "screen":
		more["screen"] = rest
	case "next":
		more["rev"] = f.s.Rev
	case "add":
		more["link"] = rest
	case "seek":
		var v float64
		if _, err := fmt.Sscan(rest, &v); err != nil {
			return errors.New("seek needs a number of seconds")
		}
		more["position"] = v
	default:
		return fmt.Errorf("unknown command %q", what)
	}
	return f.c.do(f.ctx, f.Party, what, more)
}

// goal is where the party is.
func (f *follower) goal() float64 {
	p := f.s.Position
	if f.s.Running {
		p += math.Max(0, f.c.now().Sub(time.UnixMilli(f.s.At)).Seconds())
	}
	return p
}

func (f *follower) pause(on bool) {
	f.paused = on
	f.quiet = time.Now().Add(400 * time.Millisecond)
	_ = f.p.set("pause", on)
}

func (f *follower) update(s room.State) {
	f.s = s
	f.say(map[string]any{"party": s})
	switch {
	case s.Media == nil || s.Media.Kind == "jellyfin":
		// Films play in Jellyfin's own apps.
		if f.loaded != "" {
			f.loaded, f.ready = "", false
			_, _ = f.p.call("stop")
		}
		f.rev = s.Rev
	case s.Rev != f.rev:
		f.rev, f.ready, f.stalled = s.Rev, false, false
		f.even()
		f.pause(true)
		f.quiet = time.Now().Add(time.Second)
		if f.loaded == "" && f.has(s.Media.ID) { // it already plays here
			f.loaded = s.Media.ID
		}
		if f.loaded != s.Media.ID || f.over {
			f.loaded, f.over = s.Media.ID, false
			_ = f.p.set("force-media-title", s.Media.Title)
			_ = f.p.set("start", fmt.Sprintf("%.3f", f.goal()))
			music := s.Media.Kind == "music"
			_ = f.p.set("vid", map[bool]string{true: "no", false: "auto"}[music])
			if f.Hide {
				_ = f.p.set("force-window", !music)
			}
			if _, err := f.p.call("loadfile", fmt.Sprintf(f.Source, s.Media.ID), "replace"); err != nil {
				f.say(map[string]any{"error": err.Error()})
			}
		} else if _, err := f.p.call("seek", f.goal(), "absolute+exact"); err != nil {
			f.say(map[string]any{"error": err.Error()})
		}
	case !s.Running && !f.paused && !f.stalled:
		f.even()
		f.pause(true)
		_, _ = f.p.call("seek", s.Position, "absolute+exact")
	case f.stalled && !s.Running && !f.paused:
		f.pause(true)
	}
	f.again()
	f.plan()
}

// again tells that mpv is ready to a server that forgot it: the connection was
// cut for a while, and mpv has nothing to load.
func (f *follower) again() {
	if !f.ready || f.stalled || f.s.Rev != f.rev {
		return
	}
	for _, m := range f.s.Members {
		if m.ID == f.c.member && (m.State == "loading" || m.State == "behind") {
			f.report(true)
		}
	}
}

// has tells whether the mpv we were given is already on this video. One that
// still loads can't be moved: it is as good as another.
func (f *follower) has(id string) bool {
	if _, ok := f.p.number("time-pos"); !ok {
		return false
	}
	d, err := f.p.call("get_property", "path")
	var path string
	return err == nil && json.Unmarshal(d, &path) == nil && path == fmt.Sprintf(f.Source, id)
}

// plan sets the alarm for the common start.
func (f *follower) plan() {
	f.kick.Stop()
	if f.ready && f.s.Running && f.paused {
		f.kick.Reset(time.UnixMilli(f.s.At).Sub(f.c.now()))
	}
}

func (f *follower) start() {
	if !f.ready || !f.s.Running || !f.paused {
		return
	}
	if at, ok := f.p.number("time-pos"); ok && math.Abs(f.goal()-at) > 0.3 { // came late
		_, _ = f.p.call("seek", f.goal()+0.15, "absolute+exact")
	}
	f.late = nil
	f.pause(false)
}

func (f *follower) report(ready bool) {
	length, _ := f.p.number("duration")
	rev := f.rev
	go func() { // everyone waits for it: try again
		for i := range 5 {
			if f.c.do(f.ctx, f.Party, "ready", map[string]any{"rev": rev, "ready": ready, "length": length}) == nil {
				return
			}
			time.Sleep(time.Duration(i+1) * 300 * time.Millisecond)
		}
	}()
}

func (f *follower) event(e event) {
	if f.loaded == "" {
		return
	}
	switch e.Event {
	case "playback-restart": // loaded or moved, the first picture is there
		f.over = false
		if !f.ready {
			f.ready = true
			f.report(true)
			f.plan()
		} else if time.Now().After(f.quiet) && !f.paused {
			// Not ours: someone moved in mpv.
			if at, ok := f.p.number("time-pos"); ok && math.Abs(at-f.goal()) > 1 {
				f.quiet = time.Now().Add(time.Second)
				f.tell("seek", map[string]any{"position": at})
			}
		}
	case "end-file":
		switch e.Reason {
		case "eof":
			f.ready, f.over = false, true
			f.tell("ended", map[string]any{"rev": f.rev})
		case "error":
			f.ready, f.over = false, true
			f.say(map[string]any{"error": "mpv can't play this one"})
		}
	case "property-change":
		var on bool
		if json.Unmarshal(e.Data, &on) != nil || !f.ready {
			return
		}
		switch e.Name {
		case "pause":
			if on != f.paused && time.Now().After(f.quiet) { // pressed in mpv
				if f.paused = on; on {
					f.tell("pause", nil)
				} else { // everyone starts together, in a moment
					f.pause(true)
					f.tell("play", nil)
				}
			}
		case "paused-for-cache":
			if on != f.stalled {
				f.stalled = on
				f.report(!on)
			}
		}
	}
}

func (f *follower) tell(what string, more map[string]any) {
	go func() {
		if err := f.c.do(f.ctx, f.Party, what, more); err != nil && f.ctx.Err() == nil {
			f.say(map[string]any{"error": err.Error()})
		}
	}()
}

func (f *follower) even() { f.drive(1); f.late = nil }

func (f *follower) drive(speed float64) {
	if math.Abs(speed-f.speed) > 0.001 {
		f.speed = speed
		_ = f.p.set("speed", speed)
	}
}

// steer keeps mpv with the party: a slightly other speed, or a jump.
func (f *follower) steer() {
	if !f.ready || f.paused || f.stalled || !f.s.Running || time.Now().Before(f.quiet) || f.c.now().UnixMilli() < f.s.At {
		return
	}
	at, ok := f.p.number("time-pos")
	if !ok {
		return
	}
	f.late = append(f.late, f.goal()-at)
	if len(f.late) > 3 {
		f.late = f.late[1:]
	}
	if len(f.late) < 3 {
		return
	}
	late := (f.late[0] + f.late[1] + f.late[2]) / 3
	switch {
	case math.Abs(late) > jump:
		f.even()
		f.quiet = time.Now().Add(time.Second)
		_, _ = f.p.call("seek", f.goal()+0.15, "absolute+exact")
	case math.Abs(late) < near:
		f.drive(1)
	case math.Abs(late) > off || f.speed != 1:
		// 5% at most: the pitch is kept, nobody hears it.
		f.drive(1 + math.Max(-0.05, math.Min(0.05, late*0.5)))
	}
	if f.Late {
		f.say(map[string]any{"late": math.Round(late * 1000)})
	}
}
