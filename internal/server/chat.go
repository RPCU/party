package server

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/store"
)

const (
	maxWords    = 500 // in one message
	maxMessages = 100 // kept for who comes late
	// So many messages in so long from one person, whatever they open.
	burst     = 5
	burstTime = 8 * time.Second
)

var (
	errFast = errors.New("too many messages")
	errGone = errors.New("no such message")
)

// line is a message in a party's chat.
type line struct {
	ID   int64  `json:"id"`
	User string `json:"user"`
	Name string `json:"name"`
	Text string `json:"text"`
	At   int64  `json:"at"` // ms
	// Place (seconds) is where the party was in Media, its title. Not set when
	// nothing was on.
	Place *int   `json:"place,omitempty"`
	Media string `json:"media,omitempty"`
}

// talk is what people write in the parties. Only kept in memory, and gone with
// the party: nothing of it goes to the history, to Discord or to the log.
type talk struct {
	mu   sync.Mutex
	last int64
	all  map[string][]line
	// when has the times of someone's last messages, by party and person.
	when map[string][]time.Time
}

// write is a new message, with what the party plays at that moment.
func write(p store.Person, text string, st room.State, place float64) line {
	l := line{User: p.Subject, Name: p.Name, Text: text}
	if st.Media != nil && st.Starts == 0 {
		at := int(place)
		l.Place, l.Media = &at, st.Media.Title
	}
	return l
}

// words is a message on one line, without what can't be seen.
func words(text string) string {
	return short(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, text), "", maxWords)
}

// say adds a message, and tells it while no other can come between.
func (c *talk) say(party string, l line, now time.Time, tell func(line)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := party + "/" + l.User
	recent := slices.DeleteFunc(c.when[key], func(t time.Time) bool { return now.Sub(t) >= burstTime })
	if len(recent) >= burst {
		c.when[key] = recent
		return errFast
	}
	if c.all == nil {
		c.all, c.when = map[string][]line{}, map[string][]time.Time{}
	}
	c.when[key] = append(recent, now)
	c.last = max(c.last+1, now.UnixMilli()) // still new after a restart
	l.ID, l.At = c.last, now.UnixMilli()
	list := append(c.all[party], l)
	if len(list) > maxMessages {
		list = slices.Clone(list[len(list)-maxMessages:])
	}
	c.all[party] = list
	tell(l)
	return nil
}

// unsay takes a message away: its writer's own, or any for the host.
func (c *talk) unsay(party string, id int64, user string, host bool, tell func()) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.all[party], func(l line) bool { return l.ID == id && (host || l.User == user) })
	if i < 0 {
		return errGone
	}
	c.all[party] = slices.Delete(c.all[party], i, i+1)
	tell()
	return nil
}

// catchUp gives all messages, while no other can come between.
func (c *talk) catchUp(party string, tell func([]line)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tell(append([]line{}, c.all[party]...))
}

// keep forgets the chats of parties that are over.
func (c *talk) keep(open func(party string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.all {
		if !open(id) {
			delete(c.all, id)
		}
	}
	for key := range c.when {
		if id, _, _ := strings.Cut(key, "/"); !open(id) {
			delete(c.when, key)
		}
	}
}
