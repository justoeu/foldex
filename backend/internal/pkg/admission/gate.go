package admission

import (
	"net/http"
	"strconv"
	"time"

	"foldex/internal/pkg/httperr"
)

// Middleware bounds how many HTTP handlers may run at once.
//
// The bound is the HTTP half of the pgx pool. A handler that already took a
// slot runs to completion, including the query it is in the middle of. A
// request that still has no slot when wait elapses is answered 503 and does
// not run the next handler. Which routes sit inside this gate is the
// router's decision.
func Middleware(slots int, wait time.Duration) func(http.Handler) http.Handler {
	if slots < 1 {
		slots = 1
	}
	if wait <= 0 {
		wait = time.Second
	}
	sem := make(chan struct{}, slots)
	for range slots {
		sem <- struct{}{}
	}
	busy := httperr.New(http.StatusServiceUnavailable, "overloaded", "the server is busy; try again shortly")
	retryAfter := retryAfterHeader(wait)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-sem:
				defer func() { sem <- struct{}{} }()
				next.ServeHTTP(w, r)
				return
			default:
			}

			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-sem:
				defer func() { sem <- struct{}{} }()
				next.ServeHTTP(w, r)
			case <-timer.C:
				w.Header().Set("Retry-After", retryAfter)
				httperr.Write(w, busy)
			case <-r.Context().Done():
			}
		})
	}
}

func retryAfterHeader(wait time.Duration) string {
	seconds := int(wait / time.Second)
	if wait%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	return strconv.Itoa(seconds)
}
