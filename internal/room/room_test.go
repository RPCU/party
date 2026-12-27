package room

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func video(id string) Media { return Media{Kind: "youtube", ID: id, Title: id, Length: 100} }

func party(t *testing.T) *Room {
	r := New("p", "Party", "host", time.Now, func(State) {})
	t.Cleanup(r.Close)
	return r
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func added(t *testing.T) func(int, error) {
	return func(_ int, err error) { t.Helper(); ok(t, err) }
}

func at(r *Room) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.position(r.now())
}

func near(a, b float64) bool { return a > b-0.05 && a < b+0.05 }

func TestStartsOnceEveryoneIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "browser", true)
		r.Join("b", "bob", "B", "mpv", true)
		ok(t, r.Start("host", video("x")))
		rev := r.State().Rev
		ok(t, r.Report("a", rev, true))
		if r.State().Running {
			t.Fatal("started without B")
		}
		time.Sleep(3 * time.Second)
		ok(t, r.Report("b", rev, true))
		s := r.State()
		if !s.Running || s.At != time.Now().Add(lead).UnixMilli() || s.Position != 0 {
			t.Fatalf("not started together: %+v", s)
		}
		time.Sleep(10*time.Second + lead)
		if !near(at(r), 10) {
			t.Fatalf("at %v", at(r))
		}
	})
}

func TestDoesNotWaitForever(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		r.Join("b", "bob", "B", "", true)
		ok(t, r.Start("host", video("x")))
		ok(t, r.Report("a", r.State().Rev, true))
		time.Sleep(grace + time.Second)
		synctest.Wait()
		s := r.State()
		if !s.Running || s.Members[1].State != "behind" {
			t.Fatalf("still waiting: %+v", s)
		}
	})
}

func TestHoldsForAStallThenGivesUpOnABadLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		r.Join("b", "bob", "B", "", true)
		ok(t, r.Start("host", video("x")))
		rev := r.State().Rev
		ok(t, r.Report("a", rev, true))
		ok(t, r.Report("b", rev, true))
		time.Sleep(5*time.Second + lead)
		for i := range maxHolds {
			ok(t, r.Report("b", rev, false))
			if r.State().Running {
				t.Fatalf("stall %d: not held", i)
			}
			p := at(r)
			time.Sleep(2 * time.Second)
			if at(r) != p {
				t.Fatal("time went on while held")
			}
			ok(t, r.Report("b", rev, true))
			time.Sleep(time.Second + lead)
		}
		ok(t, r.Report("b", rev, false))
		if !r.State().Running {
			t.Fatal("held again for a line that keeps stalling")
		}
	})
}

func TestLatecomerDoesNotStopTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		ok(t, r.Start("host", video("x")))
		ok(t, r.Report("a", r.State().Rev, true))
		time.Sleep(20 * time.Second)
		r.Join("b", "bob", "B", "", true)
		if !r.State().Running {
			t.Fatal("stopped for a latecomer")
		}
	})
}

func TestPauseSeekAndOldReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		ok(t, r.Start("host", video("x")))
		old := r.State().Rev
		ok(t, r.Report("a", old, true))
		time.Sleep(10*time.Second + lead)
		ok(t, r.Pause("host"))
		if s := r.State(); s.Running || !near(s.Position, 10) {
			t.Fatalf("pause: %+v", s)
		}
		ok(t, r.Play("host"))
		ok(t, r.Seek("host", 50))
		ok(t, r.Report("a", old, true)) // an answer to the previous one
		if r.State().Running {
			t.Fatal("an old answer counted")
		}
		ok(t, r.Report("a", r.State().Rev, true))
		time.Sleep(lead + time.Second)
		if !near(at(r), 51) {
			t.Fatalf("seek: at %v", at(r))
		}
		ok(t, r.Seek("host", 5000))
		if r.State().Position != 100 {
			t.Fatal("sought past the end")
		}
	})
}

func TestQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		added(t)(r.Add("host", "A", video("1")))
		added(t)(r.Add("host", "A", video("2")))
		added(t)(r.Add("bob", "B", video("3")))
		if r.State().Playing {
			t.Fatal("starts before the friends are there")
		}
		ok(t, r.Play("host"))
		ok(t, r.Vote("host", r.State().Queue[1].Key))
		if r.State().Queue[0].ID != "3" {
			t.Fatal("votes don't count")
		}
		rev := r.State().Rev
		ok(t, r.Report("a", rev, true))
		time.Sleep(20 * time.Second)
		ok(t, r.Next("a", rev, true)) // a player that stopped in the middle
		if r.State().Media.ID != "1" {
			t.Fatal("skipped by a player that stopped early")
		}
		time.Sleep(81 * time.Second)
		ok(t, r.Next("a", rev, true))
		ok(t, r.Next("b", rev, true)) // the other player says it too
		if s := r.State(); s.Media.ID != "3" || len(s.Queue) != 1 {
			t.Fatalf("next: %+v", s)
		}
	})
}

func TestHostOnly(t *testing.T) {
	r := party(t)
	r.Join("a", "host", "A", "", true)
	ok(t, r.Start("host", video("x")))
	if !errors.Is(r.Share("bob", false), ErrNotAllowed) {
		t.Fatal("a guest changed the rules")
	}
	ok(t, r.Share("host", false))
	for name, f := range map[string]func() error{
		"pause": func() error { return r.Pause("bob") }, "seek": func() error { return r.Seek("bob", 1) },
		"start": func() error { return r.Start("bob", video("y")) }, "next": func() error { return r.Next("bob", r.State().Rev, false) },
	} {
		if !errors.Is(f(), ErrNotAllowed) {
			t.Errorf("a guest can %s", name)
		}
	}
	added(t)(r.Add("bob", "B", video("y"))) // still allowed to suggest
}

func TestRestoreAndEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		added(t)(r.Add("host", "A", video("1")))
		added(t)(r.Add("host", "A", video("2")))
		ok(t, r.Play("host"))
		ok(t, r.Report("a", r.State().Rev, true))
		time.Sleep(30*time.Second + lead)
		b := Restore(r.Save(), time.Now, func(State) {})
		if s := b.State(); !near(s.Position, 30) || s.Playing || s.Media.ID != "1" || len(s.Queue) != 1 {
			t.Fatalf("restored: %+v", s)
		}
		r.Leave("a")
		if r.State().Playing {
			t.Fatal("plays to nobody")
		}
		time.Sleep(time.Hour)
		if r.Idle() < time.Hour {
			t.Fatal("not idle")
		}
	})
}

func TestJellyfinKeepsTheTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", false)
		ok(t, r.Start("host", Media{Kind: "jellyfin", ID: "f", Length: 6000}))
		rev := r.State().Rev
		if r.State().Running {
			t.Fatal("time runs before Jellyfin plays")
		}
		r.Sync(rev-1, true, true, 9)
		r.Sync(rev, true, true, 5)
		seq := r.State().Seq
		time.Sleep(10 * time.Second)
		r.Sync(rev, true, true, 15.4)
		if s := r.State(); s.Seq != seq || !near(at(r), 15) {
			t.Fatalf("noise is told to everyone: %+v", s)
		}
		r.Sync(rev, false, false, 16)
		time.Sleep(time.Second)
		if s := r.State(); s.Playing || at(r) != 16 {
			t.Fatalf("pause in the app: %+v", s)
		}
	})
}

func TestStartsWhenSomeoneElseIsThere(t *testing.T) {
	r := party(t)
	r.Join("a", "host", "A", "", true)
	r.Join("b", "bob", "B", "", true)
	added(t)(r.Add("host", "A", video("1")))
	if s := r.State(); !s.Playing || s.Running {
		t.Fatalf("%+v", s)
	}
}

func TestStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		ok(t, r.Start("host", video("x")))
		added(t)(r.Add("host", "A", video("y")))
		ok(t, r.Share("host", false))
		if err := r.Stop("bob"); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("a guest stopped it: %v", err)
		}
		ok(t, r.Stop("host"))
		s := r.State()
		if s.Media != nil || s.Playing || s.Running || len(s.Queue) != 1 {
			t.Fatalf("not stopped: %+v", s)
		}
		ok(t, r.Next("host", s.Rev, true)) // a late "ended" starts nothing
		if r.State().Media != nil {
			t.Fatal("started again")
		}
		ok(t, r.Next("host", s.Rev, false))
		if s = r.State(); s.Media == nil || s.Media.ID != "y" || !s.Playing || len(s.Queue) != 0 {
			t.Fatalf("the queue did not go on: %+v", s)
		}
	})
}

func TestAddSeason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		many := []Media{}
		for i := range maxQueue + 20 {
			many = append(many, video(string(rune('A'+i))))
		}
		if n, err := r.Add("host", "A", many[:3]...); n != 3 || err != nil {
			t.Fatal(n, err)
		}
		if s := r.State(); s.Media.ID != "A" || len(s.Queue) != 2 || s.Queue[0].ID != "B" || s.Queue[1].ID != "C" {
			t.Fatalf("not in order: %+v", s)
		}
		if n, err := r.Add("host", "A", many...); n != maxQueue-2 || err != nil {
			t.Fatal(n, err)
		}
		if _, err := r.Add("host", "A", video("x")); !errors.Is(err, ErrFull) {
			t.Fatal(err)
		}
		ok(t, r.Clear("host"))
		if s := r.State(); s.Media == nil || len(s.Queue) != 0 {
			t.Fatalf("%+v", s)
		}
	})
}

func TestBegin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		added(t)(r.Add("host", "A", video("x")))
		r.Begin()
		time.Sleep(5 * time.Second) // the player opens: nothing is missed
		r.Join("a", "host", "A", "mpv", true)
		if s := r.State(); s.Running || s.Position != 0 {
			t.Fatalf("began without a player: %+v", s)
		}
		ok(t, r.Report("a", r.State().Rev, true))
		if s := r.State(); !s.Running || s.Position != 0 {
			t.Fatalf("did not begin: %+v", s)
		}
	})
}

func TestAGuestCantMoveAHostsParty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := party(t)
		r.Join("a", "host", "A", "", true)
		r.Join("b", "bob", "B", "", true)
		ok(t, r.Share("host", false))
		added(t)(r.Add("bob", "B", video("x")))
		if s := r.State(); s.Media != nil || len(s.Queue) != 1 {
			t.Fatalf("a guest's media starts: %+v", s)
		}
		unknown := Media{Kind: "youtube", ID: "y"}
		ok(t, r.Start("host", unknown))
		rev := r.State().Rev
		r.Length("b", rev, 1)
		ok(t, r.Next("bob", rev, true))
		if s := r.State(); s.Media == nil || s.Media.ID != "y" || s.Media.Length != 0 {
			t.Fatalf("a guest's player ended it: %+v", s)
		}
		r.Length("a", rev, 100)
		ok(t, r.Report("a", rev, true))
		ok(t, r.Report("b", rev, true))
		time.Sleep(99 * time.Second)
		ok(t, r.Next("bob", rev, true)) // now anyone's player may say it is over
		if s := r.State(); s.Media == nil || s.Media.ID != "x" {
			t.Fatalf("does not go on: %+v", s)
		}
		// The host only watches: a guest's player is all there is.
		r.Leave("a")
		r.Join("a", "host", "A", "", false)
		ok(t, r.Start("host", unknown))
		r.Length("b", r.State().Rev, 50)
		if r.State().Media.Length != 50 {
			t.Fatal("nobody knows the length")
		}
	})
}

func TestAConnectionThatComesBackIsStillReady(t *testing.T) {
	r := party(t)
	r.Join("a", "host", "A", "", true)
	r.Join("b", "bob", "B", "", true)
	ok(t, r.Start("host", video("x")))
	for _, id := range []string{"a", "b"} {
		ok(t, r.Report(id, r.State().Rev, true))
	}
	ok(t, r.Pause("host"))
	r.Join("b", "bob", "B", "", true)
	ok(t, r.Play("host"))
	if s := r.State(); !s.Running {
		t.Fatalf("everyone waits for a player that is ready: %+v", s.Members)
	}
	r.Join("b", "bob", "B", "", false) // now a remote control
	r.Join("b", "bob", "B", "", true)
	if s := r.State(); s.Members[1].State != "behind" {
		t.Fatalf("%+v", s.Members)
	}
}
