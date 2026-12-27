package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RPCU/party/internal/auth"
	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

func TestCardInAChat(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open("", func(string, room.State) {})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{ClientSecret: "s", PublicURL: "https://party.test"}
	a, err := auth.New(cfg, log, st)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, log, st, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	for _, c := range []struct {
		path, agent string
		code        int
		want        string
	}{
		{"/", "Discordbot/2.0", 200, `property="og:title" content="RPCU Party"`},
		{"/p/secret", "Discordbot/2.0", 200, "invited to a party"},
		{"/p/secret", "Firefox", 302, ""},
		{"/api/me", "Discordbot/2.0", 401, ""},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, c.path, nil)
		r.Header.Set("User-Agent", c.agent)
		h.ServeHTTP(w, r)
		if b := w.Body.String(); w.Code != c.code || !strings.Contains(b, c.want) || strings.Contains(b, "content=\"https://party.test/p/") {
			t.Errorf("%s for %s: %d %s", c.path, c.agent, w.Code, b)
		}
	}
}
