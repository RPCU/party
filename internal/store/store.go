// Package store keeps the parties and the linked devices in one JSON file, so
// that a restart of the server doesn't end an evening.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/RPCU/party/internal/discord"
	"github.com/RPCU/party/internal/jellyfin"
	"github.com/RPCU/party/internal/room"
)

// Limits.
const (
	keep       = 48 * time.Hour // an empty party
	maxParties = 500
	maxHosted  = 20 // parties per person
	linkTTL    = 10 * time.Minute
	maxLinks   = 5000
	maxDevices = 10 // per person
	tokenIdle  = 180 * 24 * time.Hour
)

// Errors.
var (
	ErrFull    = errors.New("too many parties are open")
	ErrMany    = errors.New("this person has too many parties")
	ErrNoLink  = errors.New("this code is wrong or too old")
	ErrPending = errors.New("not approved yet")
)

// Person is who a device belongs to.
type Person struct {
	Subject  string `json:"sub"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

// Device is a linked program, such as nixbook. Only its token's hash is kept.
type Device struct {
	ID   string    `json:"id"`
	Hash string    `json:"hash"`
	Name string    `json:"name"`
	Who  Person    `json:"who"`
	Made time.Time `json:"made"`
	Used time.Time `json:"used"`
}

// Post is the Discord message about a party, and what it says.
type Post struct {
	Message string        `json:"message"`
	Shown   discord.Party `json:"shown"`
}

// App is a Jellyfin app that is in a party without the page being open.
type App struct {
	Party  string `json:"party"`
	Who    Person `json:"who"`
	Screen string `json:"screen"`
}

type link struct {
	secret, name string
	who          *Person
	until        time.Time
}

type file struct {
	Parties []room.Saved `json:"parties"`
	Devices []Device     `json:"devices"`
	// Accounts by subject, and signed-out sessions until they would have expired.
	Accounts map[string]*account  `json:"accounts,omitempty"`
	Ended    map[string]time.Time `json:"ended,omitempty"`
	Posts    map[string]Post      `json:"posts,omitempty"` // by party
	// Jellyfin has the accounts that people linked or sign in with, by subject.
	Jellyfin map[string]jellyfin.Account `json:"jellyfin,omitempty"`
	Apps     []App                       `json:"apps,omitempty"`
	Evenings []Evening                   `json:"evenings,omitempty"`
	Tastes   map[string]map[string]taste `json:"tastes,omitempty"` // by subject and show
}

// Store is safe for concurrent use.
type Store struct {
	path    string
	mu      sync.Mutex
	rooms   map[string]*room.Room
	devices []Device
	links   map[string]*link // by code

	accounts map[string]*account
	ended    map[string]time.Time
	posts    map[string]Post
	jellyfin map[string]jellyfin.Account
	apps     []App
	evenings []Evening
	tastes   map[string]map[string]taste

	written []byte
	Changed func(id string, s room.State)
}

// Open reads the file, if there is one. An empty path keeps nothing.
func Open(path string, changed func(string, room.State)) (*Store, error) {
	s := &Store{
		path:     path,
		rooms:    map[string]*room.Room{},
		links:    map[string]*link{},
		accounts: map[string]*account{},
		ended:    map[string]time.Time{},
		posts:    map[string]Post{},
		jellyfin: map[string]jellyfin.Account{},
		Changed:  changed,
	}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	for _, p := range f.Parties {
		s.rooms[p.ID] = room.Restore(p, time.Now, s.tell(p.ID))
	}
	s.devices, s.apps, s.evenings = f.Devices, f.Apps, f.Evenings
	s.tastes = f.Tastes
	if f.Accounts != nil {
		s.accounts = f.Accounts
	}
	if f.Ended != nil {
		s.ended = f.Ended
	}
	if f.Posts != nil {
		s.posts = f.Posts
	}
	if f.Jellyfin != nil {
		s.jellyfin = f.Jellyfin
	}
	for _, d := range s.devices {
		if s.accounts[d.Who.Subject] == nil { // linked before accounts were checked
			now := time.Now()
			s.accounts[d.Who.Subject] = &account{Confirmed: now, SignedIn: now}
		}
	}
	return s, nil
}

func (s *Store) tell(id string) func(room.State) { return func(v room.State) { s.Changed(id, v) } }

// NewParty makes one. Its id is the invitation: it can't be guessed.
func (s *Store) NewParty(name, host string) (*room.Room, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rooms) >= maxParties {
		return nil, "", ErrFull
	}
	hosted := 0
	for _, r := range s.rooms {
		if r.Host() == host {
			hosted++
		}
	}
	if hosted >= maxHosted {
		return nil, "", ErrMany
	}
	id := rand.Text()[:16]
	r := room.New(id, name, host, time.Now, s.tell(id))
	s.rooms[id] = r
	return r, id, nil
}

// Party returns one, or nil.
func (s *Store) Party(id string) *room.Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rooms[id]
}

// End removes a party.
func (s *Store) End(id string) {
	s.mu.Lock()
	r := s.rooms[id]
	delete(s.rooms, id)
	s.mu.Unlock()
	if r != nil {
		r.Close()
	}
}

// Posts returns the Discord messages by party, also of parties that ended.
func (s *Store) Posts() map[string]Post {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.posts)
}

// SetPost remembers a party's message.
func (s *Store) SetPost(id string, p Post) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts[id] = p
}

// DropPost forgets it.
func (s *Store) DropPost(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.posts, id)
}

// Parties returns them all.
func (s *Store) Parties() map[string]*room.Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]*room.Room, len(s.rooms))
	for k, v := range s.rooms {
		m[k] = v
	}
	return m
}

// Save forgets what is over and writes the file when something changed.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := file{Parties: []room.Saved{}}
	for id, r := range s.rooms {
		if r.Idle() > keep {
			r.Close()
			delete(s.rooms, id)
			continue
		}
		f.Parties = append(f.Parties, r.Save())
	}
	slices.SortFunc(f.Parties, func(a, b room.Saved) int {
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	s.devices = slices.DeleteFunc(s.devices, func(d Device) bool { return time.Since(d.Used) > tokenIdle })
	s.tidy()
	f.Evenings, f.Tastes = s.evenings, s.tastes
	f.Devices, f.Accounts, f.Ended, f.Posts, f.Jellyfin, f.Apps = s.devices, s.accounts, s.ended, s.posts, s.jellyfin, s.apps
	for code, l := range s.links {
		if time.Now().After(l.until) {
			delete(s.links, code)
		}
	}
	if s.path == "" {
		return nil
	}
	b, err := json.Marshal(f)
	if err != nil || string(b) == string(s.written) {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.written = b
	return nil
}

func hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// NewLink starts linking a device: the person types or opens the code, the
// device keeps the secret. Anyone can ask, before any sign-in: of too many, the
// oldest goes, first of those nobody accepted: asking a lot keeps no one out.
func (s *Store) NewLink(name string) (code, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.links) >= maxLinks {
		oldest := ""
		for code, l := range s.links {
			o := s.links[oldest]
			if o == nil || (l.who == nil && o.who != nil) || ((l.who == nil) == (o.who == nil) && l.until.Before(o.until)) {
				oldest = code
			}
		}
		delete(s.links, oldest)
	}
	code, secret = rand.Text()[:8], rand.Text()+rand.Text()
	s.links[code] = &link{secret: hash(secret), name: name, until: time.Now().Add(linkTTL)}
	return code, secret
}

// Link names the device that waits behind a code.
func (s *Store) Link(code string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.links[code]
	if l == nil || time.Now().After(l.until) || l.who != nil {
		return "", ErrNoLink
	}
	return l.name, nil
}

// Approve gives the device to a person.
func (s *Store) Approve(code string, who Person) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.links[code]
	if l == nil || time.Now().After(l.until) || l.who != nil {
		return ErrNoLink
	}
	l.who = &who
	return nil
}

// Claim gives the device its token, once.
func (s *Store) Claim(secret string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := hash(secret)
	for code, l := range s.links {
		if l.secret != h {
			continue
		}
		if time.Now().After(l.until) {
			break
		}
		if l.who == nil {
			return "", ErrPending
		}
		delete(s.links, code)
		token, now := "party_"+rand.Text()+rand.Text(), time.Now()
		s.devices = append(s.devices, Device{ID: rand.Text()[:10], Hash: hash(token), Name: l.name, Who: *l.who, Made: now, Used: now})
		if s.accounts[l.who.Subject] == nil { // demo mode: nobody signs in
			s.accounts[l.who.Subject] = &account{Confirmed: now, SignedIn: now}
		}
		mine := 0
		for i := len(s.devices) - 1; i >= 0; i-- { // the oldest of too many goes
			if s.devices[i].Who.Subject == l.who.Subject {
				if mine++; mine > maxDevices {
					s.devices = slices.Delete(s.devices, i, i+1)
				}
			}
		}
		return token, nil
	}
	return "", ErrNoLink
}

// Token returns whose token it is, as long as that person's account works.
func (s *Store) Token(token string) (Device, bool) {
	h := hash(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		if s.devices[i].Hash == h {
			if !s.accounts[s.devices[i].Who.Subject].works() {
				break
			}
			if time.Since(s.devices[i].Used) > time.Hour {
				s.devices[i].Used = time.Now()
			}
			return s.devices[i], true
		}
	}
	return Device{}, false
}

// Devices lists a person's linked devices.
func (s *Store) Devices(subject string) []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := []Device{}
	for _, d := range s.devices {
		if d.Who.Subject == subject {
			d.Hash = ""
			list = append(list, d)
		}
	}
	return list
}

// Unlink cuts one off.
func (s *Store) Unlink(subject, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices = slices.DeleteFunc(s.devices, func(d Device) bool { return d.Who.Subject == subject && d.ID == id })
}
