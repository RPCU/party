package jellyfin

import (
	"context"
	"strings"
	"time"
)

// Liked is a track someone chose. Another episode has it at another place, so it
// is known by what it is.
type Liked struct {
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
	Label    string `json:"label,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
	Off      bool   `json:"off,omitempty"` // no subtitles
}

// Taste is what someone hears and reads in a show. nil is no choice.
type Taste struct {
	Audio     *Liked `json:"audio,omitempty"`
	Subtitles *Liked `json:"subtitles,omitempty"`
}

const (
	tuneAgain = 6 * time.Second  // for an app to say that it changed a track
	tuneWatch = 10 * time.Second // between looks at an app that has the right ones
	maxTunes  = 3                // in one film: some apps don't do as they are told
)

// tuning is how far an app is with its owner's taste in the film it plays.
type tuning struct {
	next    time.Time
	tries   int
	settled bool // it had the right tracks
	other   int  // how often it was seen with others since
	done    bool // nothing to do, or it doesn't listen
}

// find is the track of a list that is most like the liked one: at least in the
// same language. ok is false if there is none.
func (l *Liked) find(list []Track) (index int, ok bool) {
	if l == nil {
		return 0, false
	}
	if l.Off {
		return -1, true
	}
	best := 0
	for _, t := range list {
		label, title := t.Label == l.Label, l.Title != "" && strings.EqualFold(t.Title, l.Title)
		if !strings.EqualFold(t.Language, l.Language) || (l.Language == "" && !label && !title) {
			continue
		}
		n := 1
		if t.Forced == l.Forced {
			n += 4
		}
		if title || t.Title == l.Title {
			n += 2
		}
		if label {
			n++
		}
		if n > best {
			best, index, ok = n, t.Index, true
		}
	}
	return index, ok
}

func liked(list []Track, index int) *Liked {
	for _, t := range list {
		if t.Index == index {
			return &Liked{Language: t.Language, Title: t.Title, Label: t.Label, Forced: t.Forced}
		}
	}
	return nil
}

// with is the taste after another choice, for this person alone. ok is false if
// there is no such track.
func (a Taste) with(t Tracks, kind string, index int) (Taste, bool) {
	list := t.Audio
	if kind == "subtitles" {
		list = t.Subtitles
	}
	l := liked(list, index)
	if kind == "subtitles" && index == -1 && len(list) > 0 {
		l = &Liked{Off: true}
	}
	if kind == "subtitles" {
		a.Subtitles = l
	} else {
		a.Audio = l
	}
	return a, l != nil
}

type change struct {
	kind  string
	index int
}

// changes is what an app has to change for this taste.
func (a Taste) changes(t Tracks) []change {
	var out []change
	if i, ok := a.Audio.find(t.Audio); ok && (t.AudioNow == nil || *t.AudioNow != i) {
		out = append(out, change{"audio", i})
	}
	now := -1
	if t.SubtitlesNow != nil {
		now = *t.SubtitlesNow
	}
	if i, ok := a.Subtitles.find(t.Subtitles); ok && len(t.Subtitles) > 0 && now != i {
		out = append(out, change{"subtitles", i})
	}
	return out
}

// Track changes what someone hears or reads, in their own app, and keeps it for
// the other episodes.
func (s *Supervisor) Track(ctx context.Context, id, user, kind string, index int) error {
	session, err := s.app(id, user)
	if err != nil {
		return err
	}
	tracks, err := s.Client.tracks(ctx, session)
	if err != nil {
		return err
	}
	taste := Taste{}
	if s.Taste != nil && tracks.Show != "" {
		taste = s.Taste(user, tracks.Show)
	}
	taste, ok := taste.with(tracks, kind, index)
	if !ok {
		return ErrNone
	}
	if s.Keep != nil && tracks.Show != "" {
		s.Keep(user, tracks.Show, taste)
	}
	s.mu.Lock()
	t := s.tables[id]
	s.mu.Unlock()
	if t != nil {
		t.mu.Lock()
		for _, x := range t.seats {
			if x.User == user {
				x.tune = tuning{next: time.Now().Add(tuneAgain), tries: 1}
			}
		}
		t.mu.Unlock()
	}
	return s.Client.track(ctx, session, kind, index)
}

// tune gives everyone the audio and subtitles they chose in an earlier episode.
// Who changes them in the app itself has made another choice: that one counts.
func (s *Supervisor) tune(ctx context.Context, t *table, film string, now time.Time) {
	if s.Taste == nil || s.Keep == nil {
		return
	}
	type look struct{ user, session string }
	var due []look
	t.mu.Lock()
	for _, x := range t.seats {
		if x.Status != "joined" || x.tune.done || now.Before(x.tune.next) || !t.hold.IsZero() {
			continue
		}
		for _, d := range x.Devices {
			if d.ID == x.session && same(d.Playing, film) {
				due = append(due, look{x.User, x.session})
			}
		}
	}
	t.mu.Unlock()
	for _, l := range due {
		tracks, err := s.Client.tracks(ctx, l.session)
		taste := Taste{}
		if err == nil && tracks.Show != "" {
			taste = s.Taste(l.user, tracks.Show)
		}
		for _, c := range t.tuned(l.user, l.session, tracks, taste, err, now, s.Keep) {
			s.Log.Info("set a track as in the last episode", "kind", c.kind)
			if err := s.Client.track(ctx, l.session, c.kind, c.index); err != nil {
				s.Log.Warn("set a track", "error", err)
			}
		}
	}
}

// tuned notes what an app plays, and tells what to change.
func (t *table) tuned(user, session string, tracks Tracks, taste Taste, err error, now time.Time, keep func(string, string, Taste)) []change {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.seats {
		if x.User != user || x.session != session || now.Before(x.tune.next) {
			continue // it was changed meanwhile
		}
		u := &x.tune
		u.next = now.Add(tuneAgain)
		if err != nil {
			u.tries++
			u.done = u.tries >= maxTunes
			return nil
		}
		if taste.Audio == nil && taste.Subtitles == nil {
			u.done = true
			return nil
		}
		todo := taste.changes(tracks)
		switch {
		case len(todo) == 0:
			u.settled, u.other, u.next = true, 0, now.Add(tuneWatch)
		case u.settled:
			// Seen twice: not an app that was only opening something.
			if u.other++; u.other < 2 {
				return nil
			}
			for _, c := range todo {
				index := -1
				if c.kind == "audio" && tracks.AudioNow != nil {
					index = *tracks.AudioNow
				} else if c.kind == "subtitles" && tracks.SubtitlesNow != nil {
					index = *tracks.SubtitlesNow
				}
				if a, ok := taste.with(tracks, c.kind, index); ok {
					taste = a
				}
			}
			keep(user, tracks.Show, taste)
			u.other = 0
		case u.tries >= maxTunes:
			u.done = true
		default:
			u.tries++
			x.calm = now.Add(recovery) // the app may load for a moment
			return todo
		}
		return nil
	}
	return nil
}
