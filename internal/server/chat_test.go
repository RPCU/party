package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

func TestWords(t *testing.T) {
	for in, want := range map[string]string{
		" hi\n there\x00 ": "hi there", "\u202eevil": "evil", "👩‍🚀 é": "👩‍🚀 é", " \n": "", "<b>x</b>": "<b>x</b>",
	} {
		if got := words(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if n := len([]rune(words(strings.Repeat("é", 900)))); n != maxWords {
		t.Error(n)
	}
}

func TestChatLimits(t *testing.T) {
	var c talk
	now, told := time.Now(), 0
	ann, bob := line{User: "ann", Text: "x"}, line{User: "bob", Text: "x"}
	tell := func(line) { told++ }
	for i := range 8 {
		if err := c.say("p", ann, now, tell); (err != nil) != (i >= burst) {
			t.Fatal(i, err)
		}
	}
	if c.say("p", bob, now, tell) != nil || told != burst+1 {
		t.Fatal("one person silences the others")
	}
	for i := range 200 {
		if err := c.say("p", ann, now.Add(time.Duration(i+1)*burstTime), tell); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[int64]bool{}
	c.catchUp("p", func(all []line) {
		for _, l := range all {
			seen[l.ID] = true
		}
	})
	if len(seen) != maxMessages {
		t.Fatal(len(seen))
	}
	c.keep(func(string) bool { return false })
	if len(c.all) != 0 || len(c.when) != 0 {
		t.Fatal("a chat outlives its party")
	}
}

func TestChat(t *testing.T) {
	s := demo(t)
	_, out := s.call("ann", "POST", "/api/parties", map[string]any{})
	id := out["id"].(string)
	do := func(who string, body map[string]any) int {
		body["member"] = "member-" + who
		code, _ := s.call(who, "POST", "/api/parties/"+id+"/do", body)
		return code
	}
	if do("bob", map[string]any{"do": "say", "text": "let me in"}) != 409 {
		t.Fatal("someone who isn't there can write")
	}
	for _, who := range []string{"ann", "bob"} {
		wait, _ := s.join(who, id, "member-"+who)
		wait(who, func(st room.State) bool { return len(st.Members) > 0 })
	}
	if do("ann", map[string]any{"do": "say", "text": "  "}) != 400 || do("ann", map[string]any{"do": "say", "text": "hello <b>"}) != 200 ||
		do("bob", map[string]any{"do": "say", "text": "bye"}) != 200 {
		t.Fatal("say")
	}
	// Who comes late gets both.
	late := func() []line {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", s.url+"/api/parties/"+id+"/events?member=member-eve", nil)
		req.AddCookie(&http.Cookie{Name: "demo", Value: "eve"})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		for sc, chat := bufio.NewScanner(res.Body), false; sc.Scan(); {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok && chat {
				var all []line
				if err := json.Unmarshal([]byte(d), &all); err != nil {
					t.Fatal(err)
				}
				return all
			}
			chat = sc.Text() == "event: chat"
		}
		t.Fatal("no chat")
		return nil
	}
	all := late()
	if len(all) != 2 || all[0].Text != "hello <b>" || all[1].ID <= all[0].ID || all[0].User == all[1].User {
		t.Fatalf("%+v", all)
	}
	if do("bob", map[string]any{"do": "unsay", "line": all[0].ID}) != 404 {
		t.Fatal("a guest deletes the host's message")
	}
	if do("ann", map[string]any{"do": "unsay", "line": all[1].ID}) != 200 || len(late()) != 1 {
		t.Fatal("the host can't delete a message")
	}
}

func TestPlaceOfAMessage(t *testing.T) {
	ann := store.Person{Subject: "ann", Name: "Ann"}
	if l := write(ann, "x", room.State{}, 0); l.Place != nil {
		t.Error("a place in nothing")
	}
	film := &room.Media{Title: "Film"}
	if l := write(ann, "x", room.State{Media: film, Starts: 1}, 0); l.Place != nil {
		t.Error("a place in a party that hasn't started")
	}
	if l := write(ann, "x", room.State{Media: film}, 0.4); l.Place == nil || *l.Place != 0 || l.Media != "Film" {
		t.Errorf("%+v", l)
	}
	if l := write(ann, "x", room.State{Media: film}, 754.9); *l.Place != 754 {
		t.Error(*l.Place)
	}
}
