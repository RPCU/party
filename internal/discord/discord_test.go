package discord

import (
	"encoding/json"
	"errors"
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
	code, method, path := http.StatusOK, "", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = payload{}
		if err := json.Unmarshal(b, &got); err != nil && r.Method != http.MethodDelete {
			t.Error(err)
		}
		method, path = r.Method, r.URL.Path
		w.WriteHeader(code)
		io.WriteString(w, `{"id":"123456789012345678"}`)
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
		Next:  "Refrain",
		More:  2,
	}
	id, err := d.Started(t.Context(), p)
	if err != nil || id != "123456789012345678" {
		t.Fatal(id, err)
	}
	e := got.Embeds[0]
	if got.Mentions.Parse == nil || len(got.Mentions.Parse) != 0 {
		t.Error("a name can tag people")
	}
	if e.URL != p.URL || strings.Contains(e.Title, "[x]") || strings.Contains(e.Title, "https://evil") || !strings.Contains(e.Description, `\*\*Ann\*\*`) {
		t.Errorf("%+v", e)
	}
	for _, want := range []string{"Song", "Band", "Next: Refrain", "2 more", "(https://party.test/p/abc)"} {
		if !strings.Contains(e.Description, want) {
			t.Errorf("no %q in %q", want, e.Description)
		}
	}
	if e.Thumbnail == nil || e.Thumbnail.URL != p.Art {
		t.Error("no picture")
	}
	p.Title = "Next"
	if err := d.Update(t.Context(), id, p); err != nil || method != http.MethodPatch || path != "/messages/"+id {
		t.Fatal(err, method, path)
	}
	if !strings.Contains(got.Embeds[0].Description, "Next") || got.Username != "" {
		t.Errorf("%+v", got)
	}
	code = http.StatusNoContent
	if err := d.Delete(t.Context(), id); err != nil || method != http.MethodDelete || path != "/messages/"+id {
		t.Fatal(err, method, path)
	}
	code = http.StatusNotFound
	if err := d.Update(t.Context(), id, p); !errors.Is(err, ErrGone) {
		t.Error(err)
	}
	if err := d.Delete(t.Context(), "../../x"); !errors.Is(err, ErrGone) {
		t.Error(err)
	}
	code = http.StatusInternalServerError
	if _, err := d.Started(t.Context(), Party{}); err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("%v", err)
	}
}
