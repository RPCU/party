package server

import (
	"net/http"
	"regexp"
)

// The chat apps that show a card under a link. They can't sign in: without
// this the card shows the sign-in's error page.
var chats = regexp.MustCompile(`(?i)discordbot|slackbot|twitterbot|telegrambot|whatsapp|facebookexternalhit|linkedinbot|signal|synapse|mastodon`)

func fromChat(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && chats.MatchString(r.UserAgent())
}

// card says what is behind a link, the same to everyone: not the party's name, or
// who is in it.
func (s *Server) card(w http.ResponseWriter, r *http.Request) {
	c := struct{ Title, Text, URL, Image string }{
		"RPCU Party", "Watch or listen together: YouTube and Jellyfin, in sync.", s.cfg.PublicURL + "/", s.cfg.PublicURL + "/static/app-icon.png",
	}
	if r.PathValue("id") != "" {
		c.Title, c.Text = "You're invited to a party", "Open the link to watch or listen together on RPCU Party."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.previewPage.Execute(w, c); err != nil {
		s.log.Warn("render card", "error", err)
	}
}
