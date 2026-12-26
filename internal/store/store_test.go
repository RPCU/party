package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RPCU/party/internal/room"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, func(string, room.State) {})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d", "party.json")
	s := open(t, path)
	r, id, err := s.NewParty("Film night", "u1")
	if err != nil {
		t.Fatal(err)
	}
	r.Join("m", "u1", "K", "", true)
	if _, err := r.Add("u1", "K", room.Media{Kind: "youtube", ID: "x", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	b := open(t, path).Party(id)
	if b == nil || b.State().Media.Title != "T" || b.State().Host != "u1" {
		t.Fatal("the party is lost")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

func TestLinkADevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "party.json")
	s := open(t, path)
	code, secret, err := s.NewLink("totoro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(secret); !errors.Is(err, ErrPending) {
		t.Fatalf("claimed before approval: %v", err)
	}
	if _, err := s.Claim(code); !errors.Is(err, ErrNoLink) {
		t.Fatal("the code is enough to claim")
	}
	if err := s.Approve(code, Person{Subject: "u1", Name: "K"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(code, Person{Subject: "u2"}); !errors.Is(err, ErrNoLink) {
		t.Fatal("approved twice")
	}
	token, err := s.Claim(secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(secret); err == nil {
		t.Fatal("claimed twice")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), token) {
		t.Fatal("the token is on disk")
	}
	s = open(t, path)
	d, ok := s.Token(token)
	if !ok || d.Who.Subject != "u1" {
		t.Fatal("the token doesn't work")
	}
	s.Unlink("u2", d.ID)
	if _, ok := s.Token(token); !ok {
		t.Fatal("someone else unlinked it")
	}
	s.Unlink("u1", d.ID)
	if _, ok := s.Token(token); ok {
		t.Fatal("still linked")
	}
}
