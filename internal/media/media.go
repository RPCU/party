// Package media turns what people paste into something to play.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/RPCU/party/internal/room"
)

var videoID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// Errors for the person who pasted the link.
var (
	ErrLink = errors.New("this is not a YouTube or YouTube Music link")
	ErrGone = errors.New("YouTube doesn't let other sites play this one, or it doesn't exist")
)

// Parse finds the video of a YouTube or YouTube Music link.
func Parse(text string) (kind, id string, err error) {
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	u, err := url.Parse(text)
	if err != nil {
		return "", "", ErrLink
	}
	kind = "youtube"
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "youtu.be":
		id = strings.Trim(u.Path, "/")
	case "music.youtube.com":
		kind, id = "music", u.Query().Get("v")
	case "youtube.com", "m.youtube.com", "youtube-nocookie.com":
		id = u.Query().Get("v")
		for _, p := range []string{"/shorts/", "/live/", "/embed/"} {
			if rest, ok := strings.CutPrefix(u.Path, p); ok {
				id, _, _ = strings.Cut(rest, "/")
			}
		}
	}
	if !videoID.MatchString(id) {
		return "", "", ErrLink
	}
	return kind, id, nil
}

// YouTube asks YouTube for titles.
type YouTube struct {
	Base string
	HTTP *http.Client
}

// NewYouTube uses the real site.
func NewYouTube() *YouTube {
	return &YouTube{Base: "https://www.youtube.com", HTTP: &http.Client{Timeout: 6 * time.Second}}
}

// Lookup returns the media a link points to.
func (y *YouTube) Lookup(ctx context.Context, link string) (room.Media, error) {
	kind, id, err := Parse(link)
	if err != nil {
		return room.Media{}, err
	}
	m := room.Media{Kind: kind, ID: id, Title: "YouTube video", Art: "https://i.ytimg.com/vi/" + id + "/mqdefault.jpg"}
	q := url.Values{"format": {"json"}, "url": {"https://www.youtube.com/watch?v=" + id}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, y.Base+"/oembed?"+q.Encode(), nil)
	if err != nil {
		return m, err
	}
	res, err := y.HTTP.Do(req)
	if err != nil {
		return m, nil //nolint:nilerr // only the title is missing: the video may still play
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		var o struct {
			Title  string `json:"title"`
			Author string `json:"author_name"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&o) == nil && o.Title != "" {
			m.Title, m.By = o.Title, strings.TrimSuffix(o.Author, " - Topic")
		}
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return m, ErrGone
	}
	return m, nil
}
