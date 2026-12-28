// Package follow joins a party from this computer and plays it in mpv.
package follow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/RPCU/party/internal/room"
)

// Client talks to RPCU Party as a linked program.
type Client struct {
	Base, Token string

	member string
	mu     sync.Mutex
	trips  []trip
}

type trip struct{ took, offset time.Duration }

// ErrSignIn means the program has to be linked again.
var ErrSignIn = errors.New("not linked: run `party link`")

func (c *Client) call(ctx context.Context, method, path string, in, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch {
	case err != nil:
		return res.StatusCode, err
	case res.StatusCode == http.StatusUnauthorized:
		return res.StatusCode, ErrSignIn
	case res.StatusCode >= 300:
		var e struct{ Error string }
		if json.Unmarshal(body, &e) != nil || e.Error == "" {
			e.Error = res.Status
		}
		return res.StatusCode, errors.New(e.Error)
	case out == nil:
		return res.StatusCode, nil
	}
	return res.StatusCode, json.Unmarshal(body, out)
}

// Link asks for a token. show gets the address to open in the browser.
func (c *Client) Link(ctx context.Context, name string, show func(url string)) (string, error) {
	var l struct{ Secret, URL string }
	if _, err := c.call(ctx, http.MethodPost, "/api/link", map[string]string{"name": name}, &l); err != nil {
		return "", err
	}
	show(l.URL)
	for {
		var t struct{ Token string }
		code, err := c.call(ctx, http.MethodPost, "/api/link/claim", map[string]string{"secret": l.Secret}, &t)
		if err != nil {
			return "", err
		}
		if code == http.StatusOK {
			return t.Token, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// Me is what the home page shows, as it comes.
func (c *Client) Me(ctx context.Context) (json.RawMessage, error) {
	var v json.RawMessage
	_, err := c.call(ctx, http.MethodGet, "/api/me", nil, &v)
	return v, err
}

// Start makes a party, from a position in link. link may be empty.
func (c *Client) Start(ctx context.Context, links []string, at float64, play bool) (string, error) {
	var v struct{ ID string }
	in := map[string]any{"position": at, "play": play}
	if len(links) > 0 {
		in["link"], in["then"] = links[0], links[1:]
	}
	_, err := c.call(ctx, http.MethodPost, "/api/parties", in, &v)
	return v.ID, err
}

func (c *Client) do(ctx context.Context, party, what string, more map[string]any) error {
	in := map[string]any{"do": what, "member": c.member}
	for k, v := range more {
		in[k] = v
	}
	_, err := c.call(ctx, http.MethodPost, "/api/parties/"+url.PathEscape(party)+"/do", in, nil)
	return err
}

// now is the server's clock.
func (c *Client) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	best := trip{took: time.Hour}
	for _, t := range c.trips {
		if t.took < best.took {
			best = t
		}
	}
	return time.Now().Add(best.offset)
}

func (c *Client) ping(ctx context.Context) {
	var t struct{ Now float64 }
	a := time.Now()
	if _, err := c.call(ctx, http.MethodGet, "/api/time", nil, &t); err != nil {
		return
	}
	took := time.Since(a)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trips = append(c.trips, trip{took, time.UnixMicro(int64(t.Now * 1000)).Sub(a.Add(took / 2))})
	if len(c.trips) > 12 {
		c.trips = c.trips[1:]
	}
}

func (c *Client) clock(ctx context.Context) {
	for i := 0; ; i++ {
		c.ping(ctx)
		wait := 15 * time.Second
		if i < 5 {
			wait = 50 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// said is what the party tells: its state, a reaction (react), or who watches
// a film where (films).
type said struct {
	kind  string
	data  json.RawMessage
	state *room.State
}

var errOver = errors.New("this party is over")

// listen streams the party's states until ctx ends, and comes back by itself.
func (c *Client) listen(ctx context.Context, party, device string, heard chan<- said) error {
	q := url.Values{"member": {c.member}, "plays": {"1"}, "device": {device}}
	for {
		err := c.stream(ctx, "/api/parties/"+url.PathEscape(party)+"/events?"+q.Encode(), heard)
		if errors.Is(err, errOver) || errors.Is(err, ErrSignIn) {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) stream(ctx context.Context, path string, heard chan<- said) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errOver
	case http.StatusUnauthorized:
		return ErrSignIn
	default:
		return fmt.Errorf("the server answered %s", res.Status)
	}
	// The server says something every 15 s: silence means the line is dead.
	quiet := time.AfterFunc(40*time.Second, cancel)
	defer quiet.Stop()
	kind := ""
	in := bufio.NewScanner(res.Body)
	in.Buffer(nil, 4<<20)
	for in.Scan() {
		quiet.Reset(40 * time.Second)
		if k, ok := strings.CutPrefix(in.Text(), "event: "); ok {
			kind = k
		}
		d, ok := strings.CutPrefix(in.Text(), "data: ")
		if !ok {
			continue
		}
		s := said{kind: kind, data: json.RawMessage(d)}
		switch kind {
		case "state":
			s.state = &room.State{}
			if json.Unmarshal(s.data, s.state) != nil {
				continue
			}
		case "react", "films":
			if !json.Valid(s.data) {
				continue
			}
		default:
			continue
		}
		select {
		case heard <- s:
		case <-ctx.Done():
		}
	}
	return in.Err()
}
