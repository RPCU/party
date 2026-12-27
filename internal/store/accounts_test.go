package store

import (
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func linked(t *testing.T, s *Store, subject string) string {
	t.Helper()
	code, secret := s.NewLink("nixbook")
	if err := s.Approve(code, Person{Subject: subject}); err != nil {
		t.Fatal(err)
	}
	token, err := s.Claim(secret)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestBlockedAccountIsCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "party.json")
		s := open(t, path)
		s.SignedIn("u1", "r1")
		s.SignedIn("u2", "r2")
		time.Sleep(time.Second)
		began := time.Now()
		time.Sleep(time.Second)
		token, friend := linked(t, s, "u1"), linked(t, s, "u2")
		if _, ok := s.Token(token); !ok || !s.Valid("u1", "a", began) || len(s.Checks()) != 0 {
			t.Fatal("a fresh sign-in doesn't work, or is checked at once")
		}
		time.Sleep(checkEvery)
		if due := s.Checks(); len(due) != 2 || len(s.Checks()) != 0 {
			t.Fatalf("due: %v", due)
		}
		s.Block(Check{"u1", "r1"})
		s.Confirm(Check{"u2", "r2"}, "r3")
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
		s = open(t, path) // it holds after a restart
		if _, ok := s.Token(token); ok || s.Valid("u1", "a", began) {
			t.Error("a blocked account still works")
		}
		if _, ok := s.Token(friend); !ok || !s.Valid("u2", "b", began) {
			t.Error("someone else was cut off")
		}
		time.Sleep(time.Second)
		s.SignedIn("u1", "r4") // enabled again
		if _, ok := s.Token(token); !ok {
			t.Error("the program doesn't work after a new sign-in")
		}
		if s.Valid("u1", "a", began) {
			t.Error("the old session came back")
		}
	})
}

func TestTrustRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := open(t, "")
		s.SignedIn("u1", "r1")
		token := linked(t, s, "u1")
		s.Forget(Check{"u1", "old"}) // a check from before this sign-in
		time.Sleep(checkEvery)
		if len(s.Checks()) != 1 {
			t.Fatal("the new sign-in was forgotten")
		}
		s.Forget(Check{"u1", "r1"})
		if _, ok := s.Token(token); !ok {
			t.Error("cut off too early")
		}
		time.Sleep(trust)
		_ = s.Save()
		if _, ok := s.Token(token); ok {
			t.Error("still works without news for too long")
		}
	})
}

func TestSignedOutStaysOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "party.json")
		s := open(t, path)
		s.SignedIn("u1", "")
		time.Sleep(time.Second)
		s.EndSession("a", time.Now().Add(time.Hour))
		_ = s.Save()
		s = open(t, path)
		if s.Valid("u1", "a", time.Now()) || !s.Valid("u1", "b", time.Now()) {
			t.Error("wrong session ended")
		}
		time.Sleep(2 * time.Hour)
		if _ = s.Save(); len(s.ended) != 0 {
			t.Error("the list only grows")
		}
	})
}

// Programs linked by an older version keep working for a while.
func TestOlderFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "party.json")
	old := `{"parties":[],"devices":[{"id":"d","hash":"` + hash(
		"party_x",
	) + `","name":"n","who":{"sub":"u1"},"used":"` + time.Now().
		Format(time.RFC3339) +
		`"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := open(t, path).Token("party_x"); !ok {
		t.Error("cut off by the update")
	}
}
