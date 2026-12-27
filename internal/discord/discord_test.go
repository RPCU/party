package discord

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var token = strings.Repeat("aB3_-", 14)

func TestAddress(t *testing.T) {
	for address, good := range map[string]bool{
		"https://discord.com/api/webhooks/123456789012345678/" + token:               true,
		" https://canary.discord.com/api/v10/webhooks/123456789012345678/" + token:   true,
		"http://discord.com/api/webhooks/123456789012345678/" + token:                false,
		"https://discord.com.evil.test/api/webhooks/123456789012345678/" + token:     false,
		"https://discord.com/api/webhooks/123456789012345678/" + token + "/../users": false,
		"": false,
	} {
		_, err := New(address)
		if (err == nil) != good {
			t.Errorf("%q: %v", address, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Error("the error shows the secret")
		}
	}
}

func TestStarted(t *testing.T) {
	var got payload
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	d := &Poster{srv.URL, srv.Client()}
	p := Party{
		Name:  "@everyone [x](https://evil.test)",
		Host:  "**Ann**",
		URL:   "https://party.test/p/abc",
		Title: "Song",
		By:    "Band",
		Art:   "https://i.test/a.jpg",
		More:  2,
	}
	if err := d.Started(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	e := got.Embeds[0]
	if got.Mentions.Parse == nil || len(got.Mentions.Parse) != 0 {
		t.Error("a name can tag people")
	}
	if e.URL != p.URL || strings.Contains(e.Title, "[x]") || strings.Contains(e.Title, "https://evil") || !strings.Contains(e.Description, `\*\*Ann\*\*`) {
		t.Errorf("%+v", e)
	}
	for _, want := range []string{"Song", "Band", "2 more", "(https://party.test/p/abc)"} {
		if !strings.Contains(e.Description, want) {
			t.Errorf("no %q in %q", want, e.Description)
		}
	}
	if e.Thumbnail == nil || e.Thumbnail.URL != p.Art {
		t.Error("no picture")
	}
	code = http.StatusNotFound
	if err := d.Started(t.Context(), Party{}); err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("%v", err)
	}
}
