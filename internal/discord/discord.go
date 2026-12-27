// Package discord tells a Discord channel about a new party, through a webhook.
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
	Title, By, Art  string // what plays first, if anything
	More            int    // how many come after it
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
		Username string  `json:"username"`
		Avatar   string  `json:"avatar_url"`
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
	text := "**" + escaper.Replace(p.Host) + "** started a party."
	if p.Title != "" {
		text += "\n\n▶️ **" + escaper.Replace(p.Title) + "**"
		if p.By != "" {
			text += " · " + escaper.Replace(p.By)
		}
		if p.More > 0 {
			text += fmt.Sprintf("\nand %d more in the queue", p.More)
		}
	}
	text += "\n\n**[Join the party](" + p.URL + ")**"
	e := embed{Author: author{"RPCU Party", icon}, Title: "🎉 " + escaper.Replace(p.Name), URL: p.URL, Description: text, Color: color}
	if strings.HasPrefix(p.Art, "https://") {
		e.Thumbnail = &image{p.Art}
	}
	out := payload{Username: "RPCU Party", Avatar: icon, Embeds: []embed{e}}
	out.Mentions.Parse = []string{}
	return out
}

// Started posts the invitation.
func (d *Poster) Started(ctx context.Context, p Party) error {
	b, err := json.Marshal(build(p))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url+"?wait=true", bytes.NewReader(b))
	if err != nil {
		return errors.New("could not prepare the call to Discord")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return fmt.Errorf("no answer from Discord: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return errors.New("Discord answered " + res.Status)
	}
	return nil
}
