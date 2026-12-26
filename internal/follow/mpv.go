package follow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// event is what mpv says by itself.
type event struct {
	Event  string          `json:"event"`
	Name   string          `json:"name"`
	Data   json.RawMessage `json:"data"`
	Reason string          `json:"reason"`
	ID     int             `json:"request_id"`
	Error  string          `json:"error"`
}

// mpv is a player behind its JSON socket.
type mpv struct {
	conn   net.Conn
	events chan event

	mu      sync.Mutex
	id      int
	waiting map[int]chan event
	dead    bool
}

func dial(ctx context.Context, socket string) (*mpv, error) {
	var conn net.Conn
	var err error
	for range 100 { // mpv makes the socket a moment after it starts
		if conn, err = (&net.Dialer{}).DialContext(ctx, "unix", socket); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("mpv didn't answer: %w", err)
	}
	p := &mpv{conn: conn, events: make(chan event, 256), waiting: map[int]chan event{}}
	go p.read()
	return p, nil
}

func (p *mpv) read() {
	in := bufio.NewScanner(p.conn)
	in.Buffer(nil, 4<<20)
	for in.Scan() {
		var e event
		if json.Unmarshal(in.Bytes(), &e) != nil {
			continue
		}
		if e.Event == "" {
			p.mu.Lock()
			if c := p.waiting[e.ID]; c != nil {
				c <- e
				delete(p.waiting, e.ID)
			}
			p.mu.Unlock()
			continue
		}
		p.events <- e
	}
	p.mu.Lock()
	p.dead = true
	for _, c := range p.waiting {
		close(c)
	}
	p.waiting = nil
	p.mu.Unlock()
	close(p.events)
}

var errClosed = errors.New("mpv was closed")

func (p *mpv) call(args ...any) (json.RawMessage, error) {
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return nil, errClosed
	}
	p.id++
	answer := make(chan event, 1)
	p.waiting[p.id] = answer
	b, err := json.Marshal(map[string]any{"command": args, "request_id": p.id})
	if err == nil {
		_, err = p.conn.Write(append(b, '\n'))
	}
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case e, ok := <-answer:
		switch {
		case !ok:
			return nil, errClosed
		case e.Error != "success":
			return nil, errors.New(e.Error)
		}
		return e.Data, nil
	case <-time.After(5 * time.Second):
		return nil, errors.New("mpv hangs")
	}
}

func (p *mpv) set(name string, v any) error {
	_, err := p.call("set_property", name, v)
	return err
}

func (p *mpv) number(name string) (float64, bool) {
	b, err := p.call("get_property", name)
	var v *float64
	if err != nil || json.Unmarshal(b, &v) != nil || v == nil {
		return 0, false
	}
	return *v, true
}
