package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

// has tells whether a list of parties, as the API gives it, has this one.
func has(list any, id string) bool {
	l, _ := list.([]any)
	for _, p := range l {
		if p.(map[string]any)["id"] == id {
			return true
		}
	}
	return false
}

func TestOpenParty(t *testing.T) {
	s := demo(t)
	_, made := s.call("ann", http.MethodPost, "/api/parties", map[string]any{"name": "Closed"})
	id := made["id"].(string)
	next, _ := s.join("ann", id, "member-ann")
	next("state", func(room.State) bool { return true })

	see := func(who string) bool {
		_, r := s.call(who, http.MethodGet, "/api/parties", nil)
		return has(r["open"], id)
	}
	if see("bob") {
		t.Fatal("a party is open without being asked")
	}
	do := func(who, member string, on bool) int {
		code, _ := s.call(who, http.MethodPost, "/api/parties/"+id+"/do", map[string]any{"do": "open", "member": member, "on": on})
		return code
	}
	if code := do("ann", "member-ann", true); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("open: %d", code)
	}
	if !see("bob") || see("ann") {
		t.Fatal("bob should see it as open, ann as their own")
	}
	bob, _ := s.join("bob", id, "member-bob")
	bob("state", func(st room.State) bool { return len(st.Members) == 2 })
	if code := do("bob", "member-bob", false); code < 400 {
		t.Fatalf("a guest closed it: %d", code)
	}
	do("ann", "member-ann", false)
	if see("cleo") {
		t.Fatal("still open")
	}
}

func TestAppPlaceIsNotForPages(t *testing.T) {
	s := demo(t)
	_, made := s.call("ann", http.MethodPost, "/api/parties", map[string]any{})
	code, _ := s.call("ann", http.MethodGet, "/api/parties/"+made["id"].(string)+"/events?member=app-demo:ann&plays=1", nil)
	if code != http.StatusBadRequest {
		t.Fatalf("got %d", code)
	}
	code, _ = s.call("ann", http.MethodPost, "/api/app/list", map[string]any{"account": "x"})
	if code != http.StatusNotFound {
		t.Fatalf("the plugin's address without a key: %d", code)
	}
}

func TestWhoUsesJellyfin(t *testing.T) {
	q := newQuickSite(t, config.OpenID)
	ask := func(what, account, party string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{"account": account, "name": "N", "party": party, "item": "", "screen": "TV", "session": "s1"})
		r := httptest.NewRequest(http.MethodPost, "/api/app/"+what, bytes.NewReader(body))
		r.Header.Set("X-Party-Key", strings.Repeat("k", config.MinKey))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		q.srv.Handler().ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	sso := q.as("sso")
	id := sso.want(http.StatusOK, "POST", "/api/parties", `{}`)["id"].(string)

	if code, r := ask("list", "id-sso", ""); code != http.StatusOK || !has(r["parties"], id) {
		t.Fatalf("the shared sign-in: %d %v", code, r)
	}
	// Nobody knows this account: a link to our page, and nothing about parties.
	if code, r := ask("list", "id-ann", ""); code != http.StatusConflict || r["url"] == nil || r["parties"] != nil {
		t.Fatalf("%d %v", code, r)
	}
	q.st.SetJellyfin("ann", jellyfin.Account{ID: "id-ann", Name: "Ann"})
	if code, r := ask("list", "id-ann", ""); code != http.StatusOK || has(r["parties"], id) || has(r["open"], id) {
		t.Fatalf("linked with a code: %d %v", code, r)
	}
	if code, r := ask("join", "id-ann", id); code != http.StatusOK {
		t.Fatalf("%d %v", code, r)
	}
	members := q.st.Party(id).State().Members
	if len(members) != 1 || members[0].User != "ann" || members[0].Device != "TV" {
		t.Fatalf("%+v", members)
	}

	// The app never shows up: it is let go of, not kept for ever.
	last, now := map[string]time.Time{}, time.Now()
	q.srv.checkApps(now, last)
	q.srv.checkApps(now.Add(absent-time.Second), last)
	if len(q.st.Party(id).State().Members) != 1 {
		t.Fatal("dropped too early")
	}
	q.srv.checkApps(now.Add(absent), last)
	if len(q.st.Party(id).State().Members) != 0 || len(q.st.Apps()) != 0 {
		t.Fatal("still there")
	}
}

func TestPlaysWithoutSigningInHere(t *testing.T) {
	q := newQuickSite(t, config.Jellyfin)
	x, id, err := q.st.NewParty("P", "jellyfin:x")
	if err != nil {
		t.Fatal(err)
	}
	p, err := q.srv.whose(t.Context(), "id-ann", "ann")
	if err != nil {
		t.Fatal(err)
	}
	q.srv.sitIn(t.Context(), id, x, p, "TV", "")
	q.srv.save()
	if _, err := q.srv.films.Account(t.Context(), p.Subject); err != nil {
		t.Fatalf("the account is forgotten while the app is in the party: %v", err)
	}
}

func TestPlannedParty(t *testing.T) {
	c := &channel{}
	var srv *Server
	s := demo(t, func(s *Server) { srv, s.discord, s.cfg.PublicURL = s, c, "https://party.test" })
	in := func(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }
	for _, bad := range []int64{in(-time.Hour), in(200 * 24 * time.Hour), -5} {
		if code, _ := s.call("ann", http.MethodPost, "/api/parties", map[string]any{"starts": bad}); code != http.StatusBadRequest {
			t.Fatalf("%d: %d", bad, code)
		}
	}
	code, r := s.call("ann", http.MethodPost, "/api/parties", map[string]any{
		"starts": in(time.Hour), "announce": true, "open": true, "play": true, "link": "https://youtu.be/dQw4w9WgXcQ",
	})
	if code != http.StatusOK || len(c.posts) != 1 || c.posts[0].Starts == 0 || c.posts[0].Soon || c.posts[0].Coming != "ann" {
		t.Fatalf("%d %v %+v", code, r, c.posts)
	}
	id := r["id"].(string)
	if _, l := s.call("bob", http.MethodGet, "/api/parties", nil); !has(l["open"], id) {
		t.Fatal("people see an open party before it starts")
	}
	next, _ := s.join("bob", id, "member-bob")
	next("state", func(room.State) bool { return true })
	do := func(what string, more map[string]any) int {
		more["do"], more["member"] = what, "member-bob"
		code, _ := s.call("bob", http.MethodPost, "/api/parties/"+id+"/do", more)
		return code
	}
	if do("coming", map[string]any{"on": true}) >= 400 || do("play", map[string]any{}) < 400 || do("plan", map[string]any{}) < 400 {
		t.Fatal("a guest can only say they come")
	}

	now, troubles := time.Now(), map[string]trouble{}
	srv.refreshPosts(t.Context(), now, troubles)
	if len(c.edits) != 1 || c.edits[0].Coming != "ann, bob" {
		t.Fatalf("%+v", c.edits)
	}
	// Close to the time comes a new message, once, in place of the old one.
	if err := srv.store.Party(id).Plan("demo-ann", time.Now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		now = now.Add(refresh)
		srv.refreshPosts(t.Context(), now, troubles)
	}
	if len(c.posts) != 2 || !c.posts[1].Soon || c.deleted != 1 || len(c.edits) != 1 {
		t.Fatalf("%+v, %d deleted, %d edits", c.posts, c.deleted, len(c.edits))
	}
	_ = srv.store.Party(id).Plan("demo-ann", time.Time{})
	srv.refreshPosts(t.Context(), now.Add(refresh), troubles)
	if len(c.edits) != 2 || c.edits[1].Starts != 0 || len(c.posts) != 2 {
		t.Fatalf("%+v", c.edits)
	}
}
