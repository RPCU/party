// Package jellyfin plays a party's films in the Jellyfin apps people already
// use. Jellyfin's own SyncPlay keeps the apps together; this package puts the
// right apps in a group, keeps them there and repeats what they do.
package jellyfin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/RPCU/party/internal/room"
)

// ticks are Jellyfin's unit of time.
const ticks = 10_000_000

// ErrNone is Jellyfin's "not found".
var ErrNone = errors.New("not found in Jellyfin")

// Account is a Jellyfin user.
type Account struct{ ID, Name string }

// Device is an open app.
type Device struct {
	ID, App, Name string
	Playing       string
	Position      *int64
	Paused        bool
	// Told is where the app said it was, Age milliseconds ago. Position is only
	// Jellyfin's guess for now: it moves on even when the app is frozen.
	Told *int64
	Age  int64
	// Speed is how fast Jellyfin converts its video, 1 being real time: nil when
	// it plays the file as it is, or with an older bridge.
	Speed *float64
	// Converts is why Jellyfin would convert the party's film for it, by what it
	// last said it plays: "" when it would play it as it is, nil when unknown.
	Converts *string
}

// Found is a search result.
type Found struct {
	ID, Type, Title, By string
	Length              int64
	Year                int
	Videos              []room.Video
}

// Memory is how far someone is in a title.
type Memory struct {
	Position int64
	Played   bool
	Count    int
	Last     *time.Time
}

func (c *Client) memory(ctx context.Context, account, item string) (Memory, error) {
	var m Memory
	err := c.call(ctx, http.MethodGet, "Memory?"+url.Values{"user": {account}, "item": {item}}.Encode(), nil, &m)
	return m, err
}

func (c *Client) remember(ctx context.Context, account, item string, m Memory) error {
	return c.call(ctx, http.MethodPost, "Memory?"+url.Values{"user": {account}, "item": {item}}.Encode(), m, nil)
}

// Media is what the party plays.
func (f Found) Media(public string) room.Media {
	m := room.Media{
		Kind:   "jellyfin",
		ID:     f.ID,
		Title:  f.Title,
		By:     f.By,
		Length: float64(f.Length) / ticks,
		Videos: f.Videos,
		Art:    public + "/Items/" + f.ID + "/Images/Primary?maxHeight=360",
	}
	if m.By == "" && f.Year > 0 {
		m.By = fmt.Sprint(f.Year)
	}
	return m
}

// Group is a SyncPlay group.
type Group struct {
	ID           string `json:"GroupId"`
	State        string
	Participants []string
	// Position is where the group is now, in Item. An older bridge doesn't say.
	Position *int64
	Item     string
}

// at is the group's position in a film, in seconds.
func (g Group) at(film string) (float64, bool) {
	if g.Position == nil || !same(g.Item, film) {
		return 0, false
	}
	return float64(*g.Position) / ticks, true
}

// Client talks to the RPCU Party Bridge plugin.
type Client struct {
	root, base, key string
	http            *http.Client
}

// NewClient returns nil without an address and a key.
func NewClient(base, key string) *Client {
	if base == "" || key == "" {
		return nil
	}
	return &Client{root: base, base: base + "/PartyBridge/", key: key, http: &http.Client{Timeout: 6 * time.Second}}
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Party-Key", c.key)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return ErrNone
	case res.StatusCode >= 300:
		return fmt.Errorf("Jellyfin answered %s", res.Status) //nolint:staticcheck // a name
	case out == nil:
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

// Account finds who signed in to Jellyfin with the same account at the provider.
func (c *Client) Account(ctx context.Context, issuer, subject string) (Account, error) {
	var a Account
	err := c.call(ctx, http.MethodGet, "Account?"+url.Values{"issuer": {issuer}, "subject": {subject}}.Encode(), nil, &a)
	return a, err
}

// Subject finds who an account is at the provider, the other way round.
func (c *Client) Subject(ctx context.Context, issuer, account string) (string, error) {
	var a struct{ Subject string }
	err := c.call(ctx, http.MethodGet, "Subject?"+url.Values{"issuer": {issuer}, "user": {account}}.Encode(), nil, &a)
	if err == nil && a.Subject == "" {
		err = ErrNone
	}
	return a.Subject, err
}

// Is checks the bridge's key, for what the bridge asks of us.
func (c *Client) Is(key string) bool {
	a, b := sha256.Sum256([]byte(key)), sha256.Sum256([]byte(c.key))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// User tells an account's name today, and whether it still works. ErrNone comes
// from a bridge too old to know.
func (c *Client) User(ctx context.Context, id string) (Account, bool, error) {
	var u struct {
		Name  string
		Works bool
	}
	err := c.call(ctx, http.MethodGet, "Users/"+url.PathEscape(id), nil, &u)
	return Account{ID: id, Name: u.Name}, u.Works, err
}

// Devices lists someone's open apps. With an item, it tells whether each would
// have it converted.
func (c *Client) Devices(ctx context.Context, account, item string) ([]Device, error) {
	var d []Device
	q := url.Values{"user": {account}}
	if item != "" {
		q.Set("item", item)
	}
	err := c.call(ctx, http.MethodGet, "Devices?"+q.Encode(), nil, &d)
	return d, err
}

// Watched is what an app plays.
type Watched struct {
	Device
	Item Found
	At   float64 // seconds
}

// Watching lists the films and episodes that someone's open apps play.
func (c *Client) Watching(ctx context.Context, account string) ([]Watched, error) {
	devices, err := c.Devices(ctx, account, "")
	if err != nil {
		return nil, err
	}
	out := []Watched{}
	for _, d := range devices {
		if d.Playing == "" {
			continue
		}
		f, err := c.Item(ctx, account, d.Playing)
		if errors.Is(err, ErrNone) {
			continue // music, or a trailer
		}
		if err != nil {
			return nil, err
		}
		w := Watched{Device: d, Item: f}
		if d.Position != nil {
			w.At = float64(*d.Position) / ticks
		}
		out = append(out, w)
	}
	return out, nil
}

// Search finds films and series someone may watch.
func (c *Client) Search(ctx context.Context, account, text string) ([]Found, error) {
	var f []Found
	err := c.call(ctx, http.MethodGet, "Items?"+url.Values{"user": {account}, "search": {text}}.Encode(), nil, &f)
	return f, err
}

// Episodes lists a series or a season, in the order to watch: specials last.
func (c *Client) Episodes(ctx context.Context, account, series string) ([]Found, error) {
	var f []Found
	err := c.call(ctx, http.MethodGet, "Items?"+url.Values{"user": {account}, "series": {series}}.Encode(), nil, &f)
	slices.SortStableFunc(f, func(a, b Found) int {
		if x, y := strings.HasPrefix(a.Title, "S00"), strings.HasPrefix(b.Title, "S00"); x != y {
			if x {
				return 1
			}
			return -1
		}
		return 0
	})
	return f, err
}

// After finds the episode that follows id in the show, by the show's name, if
// someone may watch it. ErrNone after the last one, and for films.
func (c *Client) After(ctx context.Context, account, id, show string) (Found, error) {
	if show == "" {
		return Found{}, ErrNone
	}
	shows, err := c.Search(ctx, account, show)
	if err != nil {
		return Found{}, err
	}
	for _, x := range shows { // several can have this name: only one holds the episode
		if x.Type != "Series" || !strings.EqualFold(x.Title, show) {
			continue
		}
		list, err := c.Episodes(ctx, account, x.ID)
		if err != nil {
			return Found{}, err
		}
		at := slices.IndexFunc(list, func(f Found) bool { return same(f.ID, id) })
		if at < 0 {
			continue
		}
		number, _, _ := strings.Cut(list[at].Title, " ") // S01E02
		for _, f := range list[at+1:] {
			if !strings.HasPrefix(f.Title, number+" ") { // not a second copy
				if strings.HasPrefix(f.Title, "S00") != strings.HasPrefix(number, "S00") {
					break // the specials don't follow the last season
				}
				return f, nil
			}
		}
		return Found{}, ErrNone
	}
	return Found{}, ErrNone
}

// Item finds one film or episode someone may watch.
func (c *Client) Item(ctx context.Context, account, id string) (Found, error) {
	var f []Found
	err := c.call(ctx, http.MethodGet, "Items?"+url.Values{"user": {account}, "item": {id}}.Encode(), nil, &f)
	if err == nil && len(f) != 1 {
		err = ErrNone
	}
	if err != nil {
		return Found{}, err
	}
	return f[0], nil
}

func (c *Client) create(ctx context.Context, session, name string) (Group, error) {
	var g Group
	err := c.call(ctx, http.MethodPost, "Groups", map[string]any{"Session": session, "Name": name}, &g)
	return g, err
}

func (c *Client) group(ctx context.Context, id, session string) (Group, error) {
	var g Group
	err := c.call(ctx, http.MethodGet, "Groups/"+id+"?session="+url.QueryEscape(session), nil, &g)
	return g, err
}

func (c *Client) do(ctx context.Context, group, session, what, item string, position float64) error {
	in := map[string]any{"Do": what, "Session": session, "Position": int64(position * ticks)}
	if item != "" {
		in["Item"] = item
	}
	return c.call(ctx, http.MethodPost, "Groups/"+group, in, nil)
}

// Track is an audio track or subtitles.
type Track struct {
	Index    int    `json:"index"`
	Label    string `json:"label"`
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

// Tracks are what someone can hear and read in their app.
type Tracks struct {
	Audio        []Track `json:"audio"`
	Subtitles    []Track `json:"subtitles"`
	AudioNow     *int    `json:"audioNow"`
	SubtitlesNow *int    `json:"subtitlesNow"`
	// Show is the series, if it is one: what is chosen counts for all of it.
	Show string `json:"show,omitempty"`
}

func (c *Client) tracks(ctx context.Context, session string) (Tracks, error) {
	var t Tracks
	err := c.call(ctx, http.MethodGet, "Tracks?session="+url.QueryEscape(session), nil, &t)
	return t, err
}

func (c *Client) track(ctx context.Context, session, kind string, index int) error {
	return c.call(ctx, http.MethodPost, "Tracks", map[string]any{"Session": session, "Kind": kind, "Index": index}, nil)
}

func same(a, b string) bool {
	return strings.EqualFold(strings.ReplaceAll(a, "-", ""), strings.ReplaceAll(b, "-", ""))
}
