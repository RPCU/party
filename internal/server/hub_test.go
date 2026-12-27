package server

import (
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamEndsWithTheAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHub()
		var refused, done atomic.Bool
		c := h.open("p", "m", "u1")
		go func() {
			h.serve(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), c, func() bool { return !refused.Load() })
			done.Store(true)
		}()
		time.Sleep(3 * keepalive)
		synctest.Wait()
		if done.Load() {
			t.Fatal("ended for no reason")
		}
		refused.Store(true)
		time.Sleep(keepalive)
		synctest.Wait()
		if !done.Load() {
			t.Error("still open after the account was cut off")
		}
	})
}
