package admission_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"foldex/internal/pkg/admission"
	"foldex/internal/pkg/resourcebudget"
)

func TestAdmission_AFreeSlotDoesNotWait(t *testing.T) {
	h := admission.Middleware(2, 200*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Less(t, time.Since(start), 50*time.Millisecond)
}

func TestAdmission_AFullGateAnswers503AndLetsTheHolderFinish(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	finished := make(chan int, 2)
	h := admission.Middleware(2, 200*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
			finished <- rec.Code
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("holder did not take a slot")
		}
	}

	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
	elapsed := time.Since(start)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), `"overloaded"`)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
	assert.GreaterOrEqual(t, elapsed, 150*time.Millisecond)
	assert.Less(t, elapsed, time.Second)
	assert.Zero(t, len(finished))

	close(release)
	wg.Wait()
	for range 2 {
		assert.Equal(t, http.StatusOK, <-finished)
	}

	again := httptest.NewRecorder()
	h.ServeHTTP(again, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
	assert.Equal(t, http.StatusOK, again.Code)
}

func TestAdmission_ASlotFreedDuringTheWaitRunsTheHandler(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan int, 1)
	h := admission.Middleware(1, 200*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
		holderDone <- rec.Code
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("holder did not take a slot")
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
		done <- rec
	}()
	time.Sleep(40 * time.Millisecond)
	select {
	case <-holderDone:
		t.Fatal("holder finished before its slot was released")
	default:
	}
	close(release)

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(time.Second):
		t.Fatal("waiter did not run after the slot was freed")
	}
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "overloaded")
	select {
	case code := <-holderDone:
		assert.Equal(t, http.StatusOK, code)
	case <-time.After(time.Second):
		t.Fatal("holder did not finish")
	}
}

func TestAdmission_CancelWhileWaitingDoesNotRunTheHandler(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	h := admission.Middleware(1, time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/entries", nil))
	<-entered

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/entries", nil).WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		done <- rec
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	rec := <-done
	assert.Empty(t, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "overloaded")

	close(release)
}

func TestAdmission_APanickedHandlerReturnsItsSlot(t *testing.T) {
	h := admission.Middleware(1, 200*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("panic") == "1" {
			panic("boom")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	assert.Panics(t, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/entries?panic=1", nil))
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/entries", nil))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

func TestAdmissionBudgetMatchesTheMeasuredQueue(t *testing.T) {
	assert.Equal(t, 8, resourcebudget.HTTPHeadroom(resourcebudget.PoolMaxConns))
	assert.Equal(t, time.Second, resourcebudget.AdmissionWait)
}
