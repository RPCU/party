package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

func TestGoOnWithWhatSomeoneWatches(t *testing.T) {
	var mu sync.Mutex
	var did []string
	at := int64(754 * 10_000_000)
	group := map[string]any{"GroupId": "g", "State": "Idle", "Participants": []string{"ann"}}
	jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q, path := r.URL.Query(), strings.TrimPrefix(r.URL.Path, "/PartyBridge/")
		switch {
		case path == "Account":
			name := strings.TrimPrefix(q.Get("subject"), "demo-")
			json.NewEncoder(w).Encode(jellyfin.Account{ID: name, Name: name})
		case path == "Devices" && q.Get("user") == "ann":
			var capped *string
			if q.Get("item") == "e1" { // asked about the party's film
				capped = new(string)
				*capped = "a bitrate above its quality setting"
			}
			json.NewEncoder(w).Encode([]jellyfin.Device{
				{
					ID:       "s1",
					App:      "Moonfin",
					Name:     "Shield",
					Playing:  "e1",
					Position: &at,
					Converts: capped,
				},
				{ID: "s2", Name: "Phone"},
				{ID: "s3", Name: "Radio", Playing: "song"},
			})
		case path == "Devices":
			io.WriteString(w, "[]")
		case path == "Items" && q.Get("item") == "e1":
			json.NewEncoder(w).Encode([]jellyfin.Found{{
				ID: "e1", Type: "Episode", Title: "S01E01 One", By: "Show", Length: 1500 * 10_000_000,
				Videos: []room.Video{{Codec: "hevc", Profile: "Main 10", BitDepth: 10, Range: "DOVIWithHDR10"}},
			}})
		case path == "Items":
			io.WriteString(w, "[]")
		case r.Method == http.MethodPost && path == "Groups/g":
			var in struct {
				Do, Item string
				Position int64
			}
			json.NewDecoder(r.Body).Decode(&in)
			b, _ := json.Marshal(in)
			did = append(did, string(b))
			w.WriteHeader(http.StatusNoContent)
		default:
			json.NewEncoder(w).Encode(group)
		}
	}))
	defer jf.Close()
	var srv *Server
	s := demo(t, func(s *Server) {
		srv = s
		s.films = &jellyfin.Supervisor{Client: jellyfin.NewClient(jf.URL, "k"), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Changed: s.seats}
	})
	_, r := s.call("ann", "GET", "/api/watching", nil)
	list := r["watching"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["screen"] != "Shield" || list[0].(map[string]any)["position"] != 754.0 {
		t.Fatalf("%v", list)
	}
	if _, r = s.call("bob", "GET", "/api/watching", nil); len(r["watching"].([]any)) != 0 {
		t.Fatalf("bob sees what others watch: %v", r)
	}

	_, r = s.call("ann", "POST", "/api/parties", map[string]string{})
	id := r["id"].(string)
	ann, _ := s.join("ann", id, "member-ann")
	bob, _ := s.join("bob", id, "member-bob")
	take := func(who, screen string) int {
		code, _ := s.call(who, "POST", "/api/parties/"+id+"/do", map[string]any{"do": "take", "member": "member-" + who, "screen": screen})
		return code
	}
	bob("both", func(st room.State) bool { return len(st.Members) == 2 })
	if a, b := take("bob", "Shield"), take("ann", "Phone"); a != http.StatusConflict || b != http.StatusConflict {
		t.Fatalf("someone else's app %d, an idle one %d", a, b)
	}
	if code := take("ann", "Shield"); code != http.StatusOK {
		t.Fatal(code)
	}
	ann("her episode, where she was", func(st room.State) bool {
		return st.Media != nil && st.Media.ID == "e1" && st.Position == 754 && st.Playing
	})
	if code := take("ann", "Shield"); code != http.StatusConflict {
		t.Fatalf("twice: %d", code)
	}
	// Pages learn the film's video, and tell what their browser makes of it.
	if v := srv.store.Party(id).State().Media.Videos; len(v) != 1 || v[0].Range != "DOVIWithHDR10" || v[0].BitDepth != 10 {
		t.Fatalf("the film's video: %+v", v)
	}
	browser := func(text string) string {
		s.call("bob", "POST", "/api/parties/"+id+"/do", map[string]any{"do": "browser", "member": "member-bob", "text": text})
		for _, x := range srv.films.Seats(id) {
			if x.User == "demo-bob" {
				return x.Browser
			}
		}
		return "no seat"
	}
	if got := browser("10-bit HEVC video"); got != "10-bit HEVC video" {
		t.Fatalf("bob's browser: %q", got)
	}
	if got := browser("<b>hi</b>"); got != "10-bit HEVC video" {
		t.Fatalf("anything goes: %q", got)
	}
	if got := browser(""); got != "" {
		t.Fatalf("not cleared: %q", got)
	}
	// What ann's Shield last said it plays: the film would be converted there.
	srv.films.Tick(t.Context(), srv.store.Parties())
	var conv string
	for _, x := range srv.films.Seats(id) {
		if x.User == "demo-ann" {
			conv = x.Converts
		}
	}
	if conv != "a bitrate above its quality setting" {
		t.Fatalf("ann's app: %q", conv)
	}
	srv.films.Tick(t.Context(), srv.store.Parties())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(did, `{"Do":"play","Item":"e1","Position":7540000000}`) {
		t.Fatalf("the app isn't told where to go on: %v", did)
	}
}
