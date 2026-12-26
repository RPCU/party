package media

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParse(t *testing.T) {
	for link, want := range map[string]string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=3s": "youtube", "youtu.be/dQw4w9WgXcQ?si=x": "youtube", "https://m.youtube.com/watch?v=dQw4w9WgXcQ": "youtube",
		"https://music.youtube.com/watch?v=dQw4w9WgXcQ&list=RD": "music", "https://www.youtube.com/shorts/dQw4w9WgXcQ": "youtube", "https://youtube.com/live/dQw4w9WgXcQ/": "youtube",
		"https://evil.test/watch?v=dQw4w9WgXcQ": "", "https://youtube.com.evil.test/watch?v=dQw4w9WgXcQ": "", "https://youtube.com/watch?v=short": "", "hello": "", "": "",
	} {
		kind, id, err := Parse(link)
		if kind != want || (want != "" && id != "dQw4w9WgXcQ") || (want == "") != errors.Is(err, ErrLink) {
			t.Errorf("%q: %q %q %v", link, kind, id, err)
		}
	}
}

func TestFilm(t *testing.T) {
	const id = "b7320d608f62231f33985e9aff935b31"
	for link, want := range map[string]bool{
		"https://jf.test/web/#/details?id=" + id + "&serverId=1":                true,
		"https://jf.test/web/index.html#!/details?id=" + id:                     true,
		"http://jf.test:8096/web/#/details?serverId=1&id=" + id + " ":           true,
		"https://jf.test/web/details?id=" + id:                                  true,
		"https://jf.test/web/#/details?id=b7320d60-8f62-231f-3398-5e9aff935b31": true,
		"https://jf.test/web/#/video":                                           false,
		"https://jf.test/web/#/details?id=../../x":                              false,
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ":                           false,
		"javascript:1#/details?id=" + id:                                        false, "a film": false, "": false,
	} {
		if got, ok := Film(link); ok != want || (ok && got != id) {
			t.Errorf("%q: %q %v", link, got, ok)
		}
	}
}

func TestLookup(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, `{"title":"A song","author_name":"Band - Topic"}`)
	}))
	defer srv.Close()
	y := &YouTube{Base: srv.URL, HTTP: srv.Client()}
	if m, err := y.Lookup(context.Background(), "https://youtu.be/dQw4w9WgXcQ"); err != nil || m.Title != "A song" || m.By != "Band" {
		t.Errorf("%+v, %v", m, err)
	}
	status = http.StatusUnauthorized
	if _, err := y.Lookup(context.Background(), "https://youtu.be/dQw4w9WgXcQ"); !errors.Is(err, ErrGone) {
		t.Errorf("not embeddable: %v", err)
	}
	status = http.StatusBadGateway
	if _, err := y.Lookup(context.Background(), "https://youtu.be/dQw4w9WgXcQ"); err != nil {
		t.Errorf("YouTube is down: %v", err)
	}
}
