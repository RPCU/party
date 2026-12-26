package media

import (
	"net/url"
	"regexp"
	"strings"
)

var filmID = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// Film finds the film, episode, season or series of a link to Jellyfin's page
// about it: https://jellyfin.test/web/#/details?id=... Anyone's address of the
// server will do, the party only plays from its own Jellyfin.
func Film(text string) (id string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	page := strings.TrimPrefix(u.Fragment, "!")
	if page == "" { // some apps share the address without the #
		page = u.Path + "?" + u.RawQuery
	}
	path, query, _ := strings.Cut(page, "?")
	q, err := url.ParseQuery(query)
	if err != nil || !strings.HasSuffix(strings.TrimSuffix(path, ".html"), "/details") {
		return "", false
	}
	id = strings.ReplaceAll(q.Get("id"), "-", "")
	return id, filmID.MatchString(id)
}
