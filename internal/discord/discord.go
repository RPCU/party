// Package discord tells a Discord channel about a party, through a webhook, and
// keeps that message up to date.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Discord loads images itself: from the repository, which is always reachable.
const icon = "https://raw.githubusercontent.com/RPCU/party/main/web/static/app-icon.png"

const color = 0x42B0E5 // the homepage's blue

// Only Discord's own addresses.
var hook = regexp.MustCompile(`^https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/(?:v\d+/)?webhooks/(\d{15,22}/[A-Za-z0-9_-]{50,100})/?$`)

var number = regexp.MustCompile(`^\d{15,22}$`)

// Poster posts to one channel.
type Poster struct {
	url    string
	client *http.Client
}

// New checks the webhook's address. Its errors never show the address: it is a secret.
func New(address string) (*Poster, error) {
	m := hook.FindStringSubmatch(strings.TrimSpace(address))
	if m == nil {
		return nil, errors.New("not a Discord webhook address")
	}
	return &Poster{"https://discord.com/api/webhooks/" + m[1], &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Party is what the message says.
type Party struct {
	Name, Host, URL string
	Title, By, Art  string // what plays, if anything
	Next            string // what comes after it
	More            int    // how many after that
	Starts          int64  // when a planned party begins (ms), or zero
	Soon            bool   // that is a few minutes away
	Coming          string // who said they come
}

type (
	image struct {
		URL string `json:"url"`
	}
	author struct {
		Name string `json:"name"`
		Icon string `json:"icon_url"`
	}
	embed struct {
		Author      author `json:"author"`
		Title       string `json:"title"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Color       int    `json:"color"`
		Thumbnail   *image `json:"thumbnail,omitempty"`
	}
	payload struct {
		Username string  `json:"username,omitempty"`
		Avatar   string  `json:"avatar_url,omitempty"`
		Embeds   []embed `json:"embeds"`
		// Nobody is tagged, whatever a name contains.
		Mentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
)

var escaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, "<", `\<`, "[", `\[`, "]", `\]`, "#", `\#`,
	"://", ":\u200b//") // a name is not a link

func build(p Party) payload {
	text, action := "**"+escaper.Replace(p.Host)+"** started a party.", "Join the party"
	if p.Starts > 0 {
		// Discord shows each reader their own time zone.
		at := p.Starts / 1000
		text = fmt.Sprintf("**%s** plans a party.\n\n🗓️ **<t:%d:F>** (<t:%d:R>)", escaper.Replace(p.Host), at, at)
		action = "Say you're coming"
		if p.Soon {
			text = fmt.Sprintf("⏰ **%s**'s party starts <t:%d:R>.", escaper.Replace(p.Host), at)
			action = "Join the party"
		}
	}
	if p.Title != "" {
		text += "\n\n▶️ **" + escaper.Replace(p.Title) + "**"
		if p.By != "" {
			text += " · " + escaper.Replace(p.By)
		}
	}
	if p.Next != "" {
		text += "\n\n⏭️ Next: " + escaper.Replace(p.Next)
	}
	if p.More > 0 {
		text += fmt.Sprintf("\nand %d more in the queue", p.More)
	}
	if p.Starts > 0 && p.Coming != "" {
		text += "\n\n🙋 Coming: " + escaper.Replace(p.Coming)
	}
	text += "\n\n**[" + action + "](" + p.URL + ")**"
	e := embed{Author: author{"RPCU Party", icon}, Title: "🎉 " + escaper.Replace(p.Name), URL: p.URL, Description: text, Color: color}
	if strings.HasPrefix(p.Art, "https://") {
		e.Thumbnail = &image{p.Art}
	}
	out := payload{Username: "RPCU Party", Avatar: icon, Embeds: []embed{e}}
	out.Mentions.Parse = []string{}
	return out
}

// ErrGone means that someone deleted the message, or the whole webhook.
var ErrGone = errors.New("the message is gone")

// Started posts the invitation and returns the message's id.
func (d *Poster) Started(ctx context.Context, p Party) (string, error) {
	b, err := d.call(ctx, http.MethodPost, "?wait=true", build(p))
	if err != nil {
		return "", err
	}
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &m); err != nil || !number.MatchString(m.ID) {
		return "", errors.New("Discord didn't say which message it is")
	}
	return m.ID, nil
}

// Update rewrites a message, without telling anyone again.
func (d *Poster) Update(ctx context.Context, message string, p Party) error {
	if !number.MatchString(message) {
		return ErrGone
	}
	v := build(p)
	v.Username, v.Avatar = "", "" // only for new messages
	_, err := d.call(ctx, http.MethodPatch, "/messages/"+message, v)
	return err
}

// Delete removes a message: its party is over.
func (d *Poster) Delete(ctx context.Context, message string) error {
	if !number.MatchString(message) {
		return ErrGone
	}
	_, err := d.call(ctx, http.MethodDelete, "/messages/"+message, nil)
	return err
}

func (d *Poster) call(ctx context.Context, method, path string, v any) ([]byte, error) {
	var b []byte
	var err error
	if v != nil {
		if b, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, d.url+path, bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("could not prepare the call to Discord")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return nil, fmt.Errorf("no answer from Discord: %w", err)
	}
	defer res.Body.Close()
	b, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch {
	case res.StatusCode == http.StatusNotFound:
		return nil, ErrGone
	case res.StatusCode >= 300:
		return nil, errors.New("Discord answered " + res.Status)
	}
	return b, err
}
