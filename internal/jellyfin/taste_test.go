package jellyfin

import (
	"errors"
	"testing"
	"time"

	"github.com/RPCU/party/internal/room"
)

func TestFind(t *testing.T) {
	list := []Track{
		{Index: 2, Language: "eng", Label: "English"},
		{Index: 3, Language: "fre", Label: "French signs", Title: "Signs", Forced: true},
		{Index: 5, Language: "fre", Label: "French full", Title: "Full"},
		{Index: 6, Label: "Track 6"},
	}
	for _, c := range []struct {
		like Liked
		want int
		ok   bool
	}{
		{Liked{Language: "fre", Title: "Full"}, 5, true},
		{Liked{Language: "FRE", Forced: true}, 3, true},
		{Liked{Language: "fre", Title: "Dialogue"}, 5, true}, // renamed: not the forced one
		{Liked{Language: "ger"}, 0, false},
		{Liked{Off: true}, -1, true},
		{Liked{Label: "Track 6"}, 6, true},
		{Liked{Label: "Track 7"}, 0, false},
	} {
		if i, ok := c.like.find(list); i != c.want || ok != c.ok {
			t.Errorf("%+v: %d %v", c.like, i, ok)
		}
	}
}

func TestTasteOfAShow(t *testing.T) {
	b, s, r, look := setup(t)
	kept := map[string]Taste{}
	s.Taste = func(user, show string) Taste { return kept[user+" "+show] }
	s.Keep = func(user, show string, x Taste) { kept[user+" "+show] = x }
	is := func(i int) *int { return &i }
	b.set(func() {
		b.told = map[string]float64{"a": 1, "b": 1}
		b.tracks = Tracks{
			Show:  "show",
			Audio: []Track{{Index: 1, Language: "jpn"}, {Index: 2, Language: "fre"}}, AudioNow: is(2),
			Subtitles: []Track{{Index: 3, Language: "fre"}, {Index: 4, Language: "ger"}},
		}
	})
	kept["b show"] = Taste{Audio: &Liked{Language: "jpn"}, Subtitles: &Liked{Language: "fre"}}
	again := func() {
		t.Helper()
		tb := s.table("p", r)
		tb.mu.Lock()
		for _, x := range tb.seats {
			x.tune.next = time.Time{}
		}
		tb.mu.Unlock()
		look("joined joined")
	}
	s.Choose(t.Context(), "p", r, "a", "A", "tv-a")
	s.Choose(t.Context(), "p", r, "b", "B", "tv-b")
	look("joined joined")
	b.set(func() { b.state = "Playing" })
	for range 5 {
		s.Tick(t.Context(), map[string]*room.Room{"p": r})
	}
	if !b.did("audio 1 b") || !b.did("subtitles 3 b") {
		t.Fatalf("not set: %v", b.log)
	}
	if b.did("audio 1 a") || b.did("subtitles 3 a") {
		t.Fatalf("set for someone else: %v", b.log)
	}
	count := func(what string) (n int) {
		b.set(func() {
			for _, l := range b.log {
				if l == what {
					n++
				}
			}
		})
		return n
	}
	for range 6 { // an app that doesn't listen
		again()
	}
	if n := count("audio 1 b"); n != maxTunes {
		t.Fatalf("told %d times", n)
	}

	// Chosen in the party: kept, for this person alone.
	if err := s.Track(t.Context(), "p", "b", "subtitles", -1); err != nil {
		t.Fatal(err)
	}
	if err := s.Track(t.Context(), "p", "b", "audio", 9); !errors.Is(err, ErrNone) {
		t.Fatal("takes a track that isn't there")
	}
	if k := kept["b show"]; !k.Subtitles.Off || k.Audio.Language != "jpn" || len(kept) != 1 {
		t.Fatalf("%+v", kept)
	}
	b.set(func() { b.tracks.AudioNow = is(1) })
	again() // it has them all

	// Chosen in the app itself: seen twice, then kept, and never undone.
	b.set(func() { b.log, b.tracks.SubtitlesNow = nil, is(4) })
	again()
	if !kept["b show"].Subtitles.Off {
		t.Fatal("too early")
	}
	again()
	if k := kept["b show"]; k.Subtitles.Language != "ger" || k.Audio.Language != "jpn" {
		t.Fatalf("%+v", k.Subtitles)
	}
	again()
	if len(b.log) != 0 {
		t.Fatalf("undone: %v", b.log)
	}

	// A film is no show.
	b.set(func() { b.tracks.Show = "" })
	if err := s.Track(t.Context(), "p", "a", "audio", 1); err != nil || len(kept) != 1 {
		t.Fatal(err, kept)
	}
}
