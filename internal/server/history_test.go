package server

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RPCU/party/internal/room"
)

func TestWatchedTogether(t *testing.T) {
	var srv *Server
	s := demo(t, func(x *Server) { srv = x })
	film := room.Media{Kind: "youtube", ID: "abcdefghijk", Title: "Song", Length: 1000}
	ann, bob, eve := room.Guest{User: "demo:ann", Name: "ann"}, room.Guest{User: "demo:bob", Name: "bob"}, "eve"
	_, me := s.call("ann", "GET", "/api/me", nil)
	ann.User = me["id"].(string)
	_, me = s.call("bob", "GET", "/api/me", nil)
	bob.User = me["id"].(string)

	srv.store.Watch("secretparty", "Friday", []room.Guest{ann}, film, 5) // alone
	list := func(who string) []any {
		code, out := s.call(who, "GET", "/api/history", nil)
		if code != 200 {
			t.Fatal(code)
		}
		return out["history"].([]any)
	}
	if len(list("ann")) != 0 {
		t.Fatal("notes who is alone")
	}
	srv.store.Watch("secretparty", "Friday", []room.Guest{ann, bob}, film, 10)
	srv.store.Watch("secretparty", "Friday", []room.Guest{ann, bob}, film, 400)
	if got := list("ann"); len(got) != 1 || got[0].(map[string]any)["with"].([]any)[0] != "bob" {
		t.Fatalf("%v", got)
	}
	if len(list(eve)) != 0 {
		t.Fatal("others see it")
	}
	entry := list("ann")[0].(map[string]any)
	for _, v := range entry {
		if x, ok := v.(string); ok && strings.Contains(x, "secretparty") {
			t.Fatal("gives the invitation away")
		}
	}
	id := entry["id"].(string)
	if code, _ := s.call(eve, "POST", "/api/history/"+id+"/again", nil); code != 404 {
		t.Fatalf("someone else goes on with it: %d", code)
	}
	code, out := s.call("ann", "POST", "/api/history/"+id+"/again", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	x := srv.store.Party(out["id"].(string))
	if st := x.State(); st.Media == nil || st.Media.ID != film.ID || st.Position != 400 || st.Playing || len(st.Invited) != 1 {
		t.Fatalf("%+v", st)
	}
	_, me = s.call("bob", "GET", "/api/me", nil)
	if p := me["parties"].([]any); len(p) != 1 || p[0].(map[string]any)["invited"] != true {
		t.Fatalf("bob doesn't see the invitation: %v", p)
	}
	_, me = s.call(eve, "GET", "/api/me", nil)
	if len(me["parties"].([]any)) != 0 {
		t.Fatal("eve sees it")
	}
	s.call("ann", "DELETE", "/api/history/"+id, nil)
	if len(list("ann")) != 0 || len(list("bob")) != 1 {
		t.Fatal("forgets for the wrong person")
	}
	s.call("bob", "DELETE", "/api/history/"+id, nil)
	if len(list("bob")) != 0 {
		t.Fatal("still there")
	}
}

func TestReactions(t *testing.T) {
	c := &stream{pending: map[string][]byte{}, wake: make(chan struct{}, 1)}
	for range 40 {
		c.add("react", "x")
	}
	c.send("state", 1)
	if out := string(c.take()); strings.Count(out, "event: react") != 30 || strings.Count(out, "event: state") != 1 {
		t.Fatal(out)
	}
	if !c.maySpeak() || c.maySpeak() {
		t.Fatal("no limit")
	}
	c.spoke = time.Now().Add(-time.Second)
	if !c.maySpeak() {
		t.Fatal("silent for ever")
	}
	s := demo(t)
	_, out := s.call("ann", "POST", "/api/parties", map[string]any{})
	id := out["id"].(string)
	wait, _ := s.join("ann", id, "member-ann")
	wait("ann", func(st room.State) bool { return len(st.Members) == 1 })
	if code, _ := s.call("ann", "POST", "/api/parties/"+id+"/do", map[string]any{"do": "react", "member": "member-ann", "name": "<b>"}); code != 400 {
		t.Fatal(code)
	}
	if code, _ := s.call("ann", "POST", "/api/parties/"+id+"/do", map[string]any{"do": "react", "member": "member-ann", "name": reactions[0]}); code != 200 {
		t.Fatal(code)
	}
	if !slices.Contains(reactions, "🔥") {
		t.Fatal("no fire")
	}
}
