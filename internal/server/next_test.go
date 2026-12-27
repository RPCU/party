package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

func TestTheNextEpisodeQueuesItself(t *testing.T) {
	broken := false
	jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, out := r.URL.Query(), []jellyfin.Found{}
		switch {
		case broken:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case r.URL.Path == "/PartyBridge/Account" && q.Get("subject") == "demo-ann":
			json.NewEncoder(w).Encode(jellyfin.Account{ID: "ann", Name: "ann"})
			return
		case r.URL.Path == "/PartyBridge/Account":
			http.NotFound(w, r)
			return
		}
		if next := map[string]string{"e1": "e2", "e2": "e3"}[q.Get("after")]; next != "" {
			out = append(out, jellyfin.Found{ID: next, Type: "Episode", Title: next})
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer jf.Close()
	var srv *Server
	s := demo(t, func(s *Server) {
		srv = s
		s.films = &jellyfin.Supervisor{Client: jellyfin.NewClient(jf.URL, "k"), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Changed: s.seats}
	})
	_, r := s.call("ann", "POST", "/api/parties", map[string]any{})
	x := srv.store.Party(r["id"].(string))
	now, done := time.Now(), map[string]asked{}
	look := func(want ...string) []room.Entry {
		t.Helper()
		now = now.Add(2 * time.Second)
		srv.suggest(t.Context(), now, done)
		q := x.State().Queue
		if len(q) != len(want) {
			t.Fatalf("%+v, want %v", q, want)
		}
		for i := range q {
			if q[i].ID != want[i] {
				t.Fatalf("%+v, want %v", q, want)
			}
		}
		return q
	}
	add := func(id string) {
		t.Helper()
		if _, err := x.Add("demo-ann", "ann", room.Media{Kind: "jellyfin", ID: id, Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	next := func() {
		t.Helper()
		if err := x.Next("demo-ann", x.State().Rev, false); err != nil {
			t.Fatal(err)
		}
	}
	look()
	broken = true
	add("e1")
	look()
	broken, now = false, now.Add(time.Minute)
	if q := look("e2"); !q[0].Auto {
		t.Fatal("looks like someone's wish")
	}
	add("film")
	look("film", "e2") // people's wishes go first
	next()
	look("e2")
	next()
	q := look("e3")
	if err := x.Remove("demo-ann", q[0].Key); err != nil {
		t.Fatal(err)
	}
	look() // not again
	add("e9")
	next()
	look() // the last one
}
