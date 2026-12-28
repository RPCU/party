package store

import (
	"time"

	"github.com/RPCU/party/internal/jellyfin"
)

const maxTastes = 300 // shows for each person

type taste struct {
	jellyfin.Taste
	At time.Time `json:"at"`
}

// Taste is the audio and subtitles someone chose in a show.
func (s *Store) Taste(user, show string) jellyfin.Taste {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tastes[user][show].Taste
}

// KeepTaste keeps it for the next episodes.
func (s *Store) KeepTaste(user, show string, t jellyfin.Taste) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tastes == nil {
		s.tastes = map[string]map[string]taste{}
	}
	mine := s.tastes[user]
	if mine == nil {
		mine = map[string]taste{}
		s.tastes[user] = mine
	}
	mine[show] = taste{t, time.Now()}
	if len(mine) > maxTastes {
		oldest := show
		for k, v := range mine {
			if v.At.Before(mine[oldest].At) {
				oldest = k
			}
		}
		delete(mine, oldest)
	}
}
