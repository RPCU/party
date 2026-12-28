package room

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestPlanned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New("id", "P", "ann", time.Now, func(State) {})
		defer r.Close()
		at := time.Now().Add(72 * time.Hour)
		if err := r.Plan("bob", at); err == nil {
			t.Fatal("a guest planned it")
		}
		if err := r.Plan("ann", at); err != nil {
			t.Fatal(err)
		}
		r.Join("m1", "ann", "Ann", "Browser", true)
		r.Join("m2", "bob", "Bob", "Browser", true)
		m := Media{Kind: "youtube", ID: "a", Length: 100}
		if _, err := r.Add("bob", "Bob", m, m); err != nil {
			t.Fatal(err)
		}
		_ = r.Start("ann", m)
		r.Begin()
		if s := r.State(); s.Playing || s.Running {
			t.Fatal("plays before its time")
		}
		if err := r.Play("bob"); err == nil {
			t.Fatal("a guest started it early")
		}
		_ = r.Coming("bob", "Bob", true)
		_ = r.Coming("bob", "Bob", true)
		_ = r.Coming("ann", "Ann", true)
		_ = r.Coming("ann", "Ann", false)
		if g := r.State().Going; len(g) != 1 || g[0].Name != "Bob" {
			t.Fatalf("%+v", g)
		}
		r.Leave("m1")
		r.Leave("m2")

		// It outlives a restart, and the days when nobody is there.
		r = Restore(r.Save(), time.Now, func(State) {})
		defer r.Close()
		time.Sleep(72*time.Hour - time.Second)
		if r.Idle() > 0 || r.Due() {
			t.Fatal("too early", r.Idle())
		}
		time.Sleep(time.Second)
		if !r.Due() || r.Due() {
			t.Fatal("it begins once")
		}
		if s := r.State(); !s.Playing || s.Starts != 0 || r.Idle() > time.Second {
			t.Fatalf("%+v %v", s, r.Idle())
		}
		if err := r.Plan("ann", time.Now().Add(time.Hour)); err == nil {
			t.Fatal("planned while it plays")
		}
	})
}

func TestHostStartsEarly(t *testing.T) {
	r := New("id", "P", "ann", time.Now, func(State) {})
	defer r.Close()
	_, _ = r.Add("ann", "Ann", Media{Kind: "youtube", ID: "a"})
	_ = r.Plan("ann", time.Now().Add(time.Hour))
	if err := r.Play("ann"); err != nil {
		t.Fatal(err)
	}
	if s := r.State(); !s.Playing || s.Starts != 0 {
		t.Fatalf("%+v", s)
	}
}
