package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/discord"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
	"github.com/RPCU/party/web"
)

type site struct {
	*testing.T
	url string
}

func demo(t *testing.T, more ...func(*Server)) site {
	t.Helper()
	yt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"title":"Song","author_name":"Band"}`)
	}))
	t.Cleanup(yt.Close)
	st, err := store.Open("", func(string, room.State) {})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(config.Config{Demo: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), st, nil, &media.YouTube{Base: yt.URL, HTTP: yt.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range more {
		f(s)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	return site{t, srv.URL}
}

func (s site) call(who, method, path string, body any, header ...string) (int, map[string]any) {
	s.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, s.url+path, bytes.NewReader(b))
	if who != "" {
		req.AddCookie(&http.Cookie{Name: "demo", Value: who})
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// join opens the stream and returns a function that waits for a state.
func (s site) join(who, id, member string) (func(string, func(room.State) bool), *http.Response) {
	s.Helper()
	req, _ := http.NewRequestWithContext(s.Context(), "GET", s.url+"/api/parties/"+id+"/events?plays=1&member="+member, nil)
	req.AddCookie(&http.Cookie{Name: "demo", Value: who})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.Fatal(err)
	}
	s.Cleanup(func() { res.Body.Close() })
	states := make(chan room.State, 100)
	go func() {
		for sc := bufio.NewScanner(res.Body); sc.Scan(); {
			var st room.State
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok && json.Unmarshal([]byte(d), &st) == nil {
				states <- st
			}
		}
	}()
	return func(what string, ok func(room.State) bool) {
		s.Helper()
		for limit := time.After(3 * time.Second); ; {
			select {
			case st := <-states:
				if ok(st) {
					return
				}
			case <-limit:
				s.Fatalf("%s never saw: %s", who, what)
			}
		}
	}, res
}

func TestPartyOfTwo(t *testing.T) {
	s := demo(t)
	code, r := s.call("ann", "POST", "/api/parties", map[string]string{"link": "https://youtu.be/dQw4w9WgXcQ"})
	if code != 200 {
		t.Fatal(code, r)
	}
	id := r["id"].(string)
	ann, _ := s.join("ann", id, "member-ann")
	bob, _ := s.join("bob", id, "member-bob")
	bob("both", func(st room.State) bool { return len(st.Members) == 2 && st.Media.Title == "Song" && !st.Playing })
	do := func(who string, body map[string]any) int {
		body["member"] = "member-" + who
		code, _ := s.call(who, "POST", "/api/parties/"+id+"/do", body)
		return code
	}
	do("bob", map[string]any{"do": "play"})
	do("ann", map[string]any{"do": "ready", "rev": 1, "ready": true, "length": 200})
	ann("waiting for bob", func(st room.State) bool { return st.Playing && !st.Running && st.Media.Length == 200 })
	do("bob", map[string]any{"do": "ready", "rev": 1, "ready": true})
	ann("start", func(st room.State) bool { return st.Running })
	if code := do("ann", map[string]any{"do": "share", "on": false}); code != 200 {
		t.Fatal(code)
	}
	if code := do("bob", map[string]any{"do": "pause"}); code != 403 {
		t.Fatalf("a guest pauses the host's party: %d", code)
	}
	// Speaking for someone else's player.
	if code, _ := s.call("bob", "POST", "/api/parties/"+id+"/do", map[string]any{"do": "leave", "member": "member-ann"}); code != 409 {
		t.Fatalf("bob removes ann: %d", code)
	}
	if _, res := s.join("bob", id, "member-ann"); res.StatusCode != 429 {
		t.Fatalf("bob takes ann's place: %d", res.StatusCode)
	}
	do("bob", map[string]any{"do": "leave"})
	ann("bob gone", func(st room.State) bool { return len(st.Members) == 1 })
}

func TestLinkedProgram(t *testing.T) {
	s := demo(t)
	_, link := s.call("", "POST", "/api/link", map[string]string{"name": "nixbook"})
	claim := map[string]any{"secret": link["secret"]}
	if code, _ := s.call("", "POST", "/api/link/claim", claim); code != 202 {
		t.Fatal(code)
	}
	path := "/api/link/" + link["code"].(string)
	if _, r := s.call("ann", "GET", path, nil); r["name"] != "nixbook" {
		t.Fatal(r)
	}
	if code, _ := s.call("ann", "POST", path, nil, "Sec-Fetch-Site", "cross-site"); code != 403 {
		t.Fatalf("another site approves: %d", code)
	}
	if code, _ := s.call("ann", "POST", path, nil); code != 200 {
		t.Fatal(code)
	}
	_, r := s.call("", "POST", "/api/link/claim", claim)
	token, _ := r["token"].(string)
	if _, r := s.call("", "GET", "/api/me", nil, "Authorization", "Bearer "+token); r["name"] != "ann" {
		t.Fatal(r)
	}
	if code, _ := s.call("", "GET", "/api/me", nil, "Authorization", "Bearer nope"); code != 401 {
		t.Fatal(code)
	}
	if code, _ := s.call("", "POST", path, nil, "Authorization", "Bearer "+token); code != 403 {
		t.Fatalf("a program approves another: %d", code)
	}
}

func TestRefuses(t *testing.T) {
	s := demo(t)
	if code, _ := s.call("ann", "POST", "/api/parties", map[string]string{"link": "https://evil.test/x"}); code != 400 {
		t.Error(code)
	}
	if code, _ := s.call("ann", "GET", "/api/parties/nope/events?member=member-ann", nil); code != 404 {
		t.Error(code)
	}
}

func TestEnd(t *testing.T) {
	s := demo(t)
	_, r := s.call("ann", "POST", "/api/parties", map[string]string{"link": "https://youtu.be/dQw4w9WgXcQ"})
	id, _ := r["id"].(string)
	req, _ := http.NewRequestWithContext(t.Context(), "GET", s.url+"/api/parties/"+id+"/events?member=member-ben", nil)
	req.AddCookie(&http.Cookie{Name: "demo", Value: "ben"})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if code, _ := s.call("ben", "DELETE", "/api/parties/"+id, nil); code != http.StatusForbidden {
		t.Fatalf("a guest ended it: %d", code)
	}
	code, r := s.call("ann", "DELETE", "/api/parties/"+id, nil)
	if list, _ := r["parties"].([]any); code != http.StatusOK || len(list) != 0 {
		t.Fatalf("%d %v", code, r)
	}
	b, _ := io.ReadAll(res.Body) // it closes by itself
	if !strings.Contains(string(b), "event: over") {
		t.Fatalf("ben was not told: %s", b)
	}
	if code, _ := s.call("ben", "GET", "/api/parties/"+id+"/events?member=member-ben", nil); code != http.StatusNotFound {
		t.Fatalf("still there: %d", code)
	}
}

func TestStartWithMore(t *testing.T) {
	s := demo(t)
	_, r := s.call("ann", "POST", "/api/parties", map[string]any{
		"link": "https://youtu.be/dQw4w9WgXcQ", "play": true,
		"then": []string{"https://music.youtube.com/watch?v=aaaaaaaaaaa", "nonsense", "https://music.youtube.com/watch?v=bbbbbbbbbbb"},
	})
	id, _ := r["id"].(string)
	see, _ := s.join("ann", id, "member-ann")
	see("both in order, playing", func(x room.State) bool {
		return x.Playing && x.Media != nil && x.Media.ID == "dQw4w9WgXcQ" && len(x.Queue) == 2 && x.Queue[0].ID == "aaaaaaaaaaa" &&
			x.Queue[1].ID == "bbbbbbbbbbb"
	})
}

func TestNoticeKeepsTheInvitation(t *testing.T) {
	n, err := template.ParseFS(web.FS, "notice.html")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s := &Server{notice: n}
	s.showNotice(w, 400, notice{Next: `/p/abc?x=1&y="><script>`})
	if b := w.Body.String(); !strings.Contains(b, `href="/auth/login?next=%2fp%2fabc%3fx%3d1%26y%3d%22%3e%3cscript%3e"`) {
		t.Fatal(b)
	}
}

type channel struct {
	posts, edits []discord.Party
	deleted      int
	err          error
}

func (c *channel) Delete(_ context.Context, m string) error {
	if m != "m1" {
		return errors.New("another message")
	}
	c.deleted++
	return c.err
}

func (c *channel) Started(_ context.Context, p discord.Party) (string, error) {
	c.posts = append(c.posts, p)
	return "m1", c.err
}

func (c *channel) Update(_ context.Context, m string, p discord.Party) error {
	if m != "m1" {
		return errors.New("another message")
	}
	c.edits = append(c.edits, p)
	return c.err
}

func TestTellsDiscordOnlyWhenAsked(t *testing.T) {
	c := &channel{}
	s := demo(t, func(s *Server) { s.discord, s.cfg.PublicURL = c, "https://party.test" })
	if _, r := s.call("ann", "GET", "/api/me", nil); r["discord"] != true {
		t.Fatal(r)
	}
	start := func(who string, more map[string]any) map[string]any {
		more["link"], more["name"] = "https://youtu.be/dQw4w9WgXcQ", " Film  night "
		code, r := s.call(who, "POST", "/api/parties", more)
		if code != http.StatusOK {
			t.Fatal(code, r)
		}
		return r
	}
	if r := start("ann", map[string]any{}); r["announced"] != nil || len(c.posts) != 0 {
		t.Fatalf("told without asking: %v", r)
	}
	r := start("ann", map[string]any{"announce": true})
	if r["announced"] != true || len(c.posts) != 1 {
		t.Fatalf("%v %v", r, c.posts)
	}
	if p := c.posts[0]; p.Name != "Film night" || p.Host != "ann" || p.Title != "Song" || p.URL != "https://party.test/p/"+r["id"].(string) {
		t.Fatalf("%+v", p)
	}
	if r := start("ann", map[string]any{"announce": true}); r["announced"] != false || len(c.posts) != 1 {
		t.Fatalf("two messages in a row: %v", r)
	}
	c.err = errors.New("down")
	if r := start("bob", map[string]any{"announce": true}); r["announced"] != false || r["id"] == nil {
		t.Fatalf("Discord is down, the party must start anyway: %v", r)
	}
}

func TestTheMessageFollowsTheParty(t *testing.T) {
	c := &channel{}
	var srv *Server
	s := demo(t, func(s *Server) { srv, s.discord, s.cfg.PublicURL = s, c, "https://party.test" })
	_, r := s.call("ann", "POST", "/api/parties", map[string]any{"announce": true})
	id := r["id"].(string)
	now, troubles := time.Now(), map[string]trouble{}
	look := func(edits int) discord.Party {
		t.Helper()
		now = now.Add(refresh)
		srv.refreshPosts(t.Context(), now, troubles)
		if len(c.edits) != edits {
			t.Fatalf("%d edits, want %d: %+v", len(c.edits), edits, c.edits)
		}
		if edits == 0 {
			return discord.Party{}
		}
		return c.edits[edits-1]
	}
	look(0)
	x := srv.store.Party(id)
	add := func(title string) {
		t.Helper()
		if _, err := x.Add("demo-ann", "ann", room.Media{Kind: "youtube", ID: title, Title: title, Length: 60}); err != nil {
			t.Fatal(err)
		}
	}
	add("One")
	if p := look(1); p.Title != "One" || p.Host != "ann" || p.More != 0 {
		t.Fatalf("%+v", p)
	}
	look(1) // nothing changed
	add("Two")
	if p := look(2); p.Title != "One" || p.Next != "Two" || p.More != 0 {
		t.Fatalf("%+v", p)
	}
	if err := x.Next("demo-ann", x.State().Rev, false); err != nil {
		t.Fatal(err)
	}
	c.err = errors.New("busy")
	look(3)
	look(3) // patience
	c.err, now = nil, now.Add(patience)
	if p := look(4); p.Title != "Two" || p.Next != "" || p.More != 0 {
		t.Fatalf("%+v", p)
	}
	srv.store.End(id)
	c.err = errors.New("busy")
	look(4)
	c.err, now = nil, now.Add(patience)
	look(4)
	look(4)
	if c.deleted != 2 || len(srv.store.Posts()) != 0 {
		t.Fatalf("%d tries to delete it, %v", c.deleted, srv.store.Posts())
	}
}

func TestADeletedMessageIsLeftAlone(t *testing.T) {
	c := &channel{}
	var srv *Server
	s := demo(t, func(s *Server) { srv, s.discord = s, c })
	_, r := s.call("ann", "POST", "/api/parties", map[string]any{"announce": true})
	_ = srv.store.Party(r["id"].(string)).Rename("demo-ann", "Other")
	c.err = discord.ErrGone
	srv.refreshPosts(t.Context(), time.Now(), map[string]trouble{})
	if len(c.edits) != 1 || len(srv.store.Posts()) != 0 {
		t.Fatal(c.edits, srv.store.Posts())
	}
}

func TestNoDiscord(t *testing.T) {
	s := demo(t)
	if _, r := s.call("ann", "GET", "/api/me", nil); r["discord"] != false {
		t.Fatal(r)
	}
	if code, r := s.call("ann", "POST", "/api/parties", map[string]any{"announce": true}); code != http.StatusOK || r["announced"] != false {
		t.Fatal(code, r)
	}
}

func TestRename(t *testing.T) {
	s := demo(t)
	_, r := s.call("ann", "POST", "/api/parties", map[string]string{})
	id := r["id"].(string)
	ann, _ := s.join("ann", id, "member-ann")
	s.join("bob", id, "member-bob")
	ann("both", func(st room.State) bool { return len(st.Members) == 2 && st.Name == "ann's party" })
	do := func(who, name string) int {
		code, _ := s.call(who, "POST", "/api/parties/"+id+"/do", map[string]any{"do": "rename", "member": "member-" + who, "name": name})
		return code
	}
	if code := do("bob", "Mine now"); code != http.StatusForbidden {
		t.Fatalf("a guest renames it: %d", code)
	}
	do("ann", "Friday films")
	ann("the new name", func(st room.State) bool { return st.Name == "Friday films" })
	do("ann", "  ")
	ann("the usual name", func(st room.State) bool { return st.Name == "ann's party" })
}
