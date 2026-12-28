package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// A player that loses its connection keeps its place this long.
	comeback   = 8 * time.Second
	keepalive  = 15 * time.Second
	maxStreams = 20 // per person
)

// stream is one open connection. It keeps the latest event of each kind: a slow
// connection skips old states instead of getting them late.
type stream struct {
	party, member, user string

	mu      sync.Mutex
	pending map[string][]byte
	order   []string
	extra   [][]byte  // events that don't replace each other
	spoke   time.Time // the last reaction
	wake    chan struct{}
	gone    chan struct{} // closed when another connection takes the place
}

func (s *stream) send(kind string, v any) {
	if b, err := json.Marshal(v); err == nil {
		s.put(kind, b)
	}
}

// put is send for what is JSON already.
func (s *stream) put(kind string, b []byte) {
	s.mu.Lock()
	if s.pending[kind] == nil {
		s.order = append(s.order, kind)
	}
	s.pending[kind] = b
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// add is send for events that each count, like reactions. Of too many, the
// oldest are lost.
func (s *stream) add(kind string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	if len(s.extra) >= 30 {
		s.extra = s.extra[1:]
	}
	s.extra = append(s.extra, fmt.Appendf(nil, "event: %s\ndata: %s\n\n", kind, b))
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// maySpeak keeps one page from flooding the others.
func (s *stream) maySpeak() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.spoke) < 200*time.Millisecond {
		return false
	}
	s.spoke = time.Now()
	return true
}

func (s *stream) take() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []byte
	for _, kind := range s.order {
		out = fmt.Appendf(out, "event: %s\ndata: %s\n\n", kind, s.pending[kind])
	}
	for _, b := range s.extra {
		out = append(out, b...)
	}
	s.order, s.extra = nil, nil
	clear(s.pending)
	return out
}

// hub knows the open connections.
type hub struct {
	mu      sync.Mutex
	streams map[string]*stream // by party and member
	closing chan struct{}
	once    sync.Once
}

func newHub() *hub { return &hub{streams: map[string]*stream{}, closing: make(chan struct{})} }

func (h *hub) close() { h.once.Do(func() { close(h.closing) }) }

// open adds a connection. It refuses a member that is someone else's.
func (h *hub) open(party, member, user string) *stream {
	h.mu.Lock()
	defer h.mu.Unlock()
	mine := 0
	for _, s := range h.streams {
		if s.user == user {
			mine++
		}
	}
	old := h.streams[party+"/"+member]
	if (old != nil && old.user != user) || (old == nil && mine >= maxStreams) {
		return nil
	}
	if old != nil {
		select {
		case <-old.gone:
		default:
			close(old.gone)
		}
	}
	s := &stream{party: party, member: member, user: user, pending: map[string][]byte{}, wake: make(chan struct{}, 1), gone: make(chan struct{})}
	h.streams[party+"/"+member] = s
	return s
}

// drop removes a connection unless a newer one took its place.
func (h *hub) drop(s *stream) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streams[s.party+"/"+s.member] != s {
		return false
	}
	delete(h.streams, s.party+"/"+s.member)
	return true
}

func (h *hub) owns(party, member, user string) *stream {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.streams[party+"/"+member]; s != nil && s.user == user {
		return s
	}
	return nil
}

func (h *hub) each(party string, f func(*stream)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.streams {
		if s.party == party {
			f(s)
		}
	}
}

// end tells everyone that a party is over, then closes their connections.
func (h *hub) end(party string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, s := range h.streams {
		if s.party == party {
			delete(h.streams, key)
			s.send("over", struct{}{})
			time.AfterFunc(time.Second, func() {
				select {
				case <-s.gone:
				default:
					close(s.gone)
				}
			})
		}
	}
}

// serve writes events until the connection ends, or allowed says no: someone
// signed out, unlinked the program or lost the account.
func (h *hub) serve(w http.ResponseWriter, r *http.Request, s *stream, allowed func() bool) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	beat := time.NewTicker(keepalive)
	defer beat.Stop()
	for {
		var b []byte
		select {
		case <-r.Context().Done():
			return
		case <-h.closing:
			return
		case <-s.gone:
			return
		case <-beat.C:
			if !allowed() {
				return
			}
			b = []byte("event: beat\ndata: {}\n\n") // a page can't see a comment
		case <-s.wake:
			b = s.take()
		}
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write(b); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}
