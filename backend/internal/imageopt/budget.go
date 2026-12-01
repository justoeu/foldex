package imageopt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"
)

// DefaultBudgetBytes is the process-wide ceiling on memory held by image
// decodes in flight. The pixel cap alone never bounded memory: it bounds AREA,
// and the bytes an area costs depend on the colour model — a 16-bit PNG decodes
// to 8 bytes per pixel, so a 1.3 MiB upload at the old 50 MP cap became a
// ~400 MB framebuffer plus a ~220 MB scaling buffer, and nothing stopped twenty
// of them (one user's hourly image quota, which is a window, not a rate) from
// running at once on a host with no container memory limit. 256 MiB admits one
// worst-case 50 MP 8-bit image, or several ordinary ones, while leaving the
// rest of a 512 MiB container to the server itself. IMAGE_DECODE_BUDGET_MB
// overrides it (internal/config).
const DefaultBudgetBytes int64 = 256 << 20

// MinBudgetBytes floors an operator override: below it a single 1024 px
// screenshot plus its scaling buffers would no longer fit, and every image
// operation would fail as too large instead of merely queueing.
const MinBudgetBytes int64 = 64 << 20

// budgetWait is how long a caller queues for room before being told to come
// back. Short on purpose: an HTTP upload is a person watching a spinner, and a
// near-cap decode takes a couple of seconds, so waiting longer than one of
// those only stacks requests (and their already-read bodies) up in memory.
const budgetWait = 2 * time.Second

// RetryAfterSeconds is what a 503 for ErrBusy tells the client to wait —
// about one budgetWait, the time a held slot typically takes to drain.
const RetryAfterSeconds = 2

// ErrBusy reports that the decode budget stayed full for the whole bounded
// wait. It is a transient, server-side condition — the image itself is fine —
// so the HTTP layer answers 503 with Retry-After, never 400.
var ErrBusy = errors.New("imageopt: image decode budget is busy")

// budget is a weighted semaphore over estimated decode bytes. A struct rather
// than package globals so SetBudget can swap it atomically: a holder releases
// into the budget it acquired from, even if the process was reconfigured
// meanwhile.
type budget struct {
	sem   *semaphore.Weighted
	total int64
	wait  time.Duration

	inUse atomic.Int64
	peak  atomic.Int64

	// The heap ledger. The semaphore bounds bytes HELD; the Go heap also
	// carries reservations released but not yet collected. mu guards garbage
	// and every change to inUse, so "held + uncollected" is read consistently;
	// gcMu serialises the forced collections so two admissions that both find
	// the room dirty run one cycle, not two.
	mu      sync.Mutex
	gcMu    sync.Mutex
	garbage []released
	seq     uint64
}

// released is a run of reservations given back during one GC cycle.
type released struct {
	bytes int64
	cycle uint64 // completed GC cycles when the last of them was released
	seq   uint64 // release sequence number of the last of them
}

func newBudget(total int64, wait time.Duration) *budget {
	return &budget{sem: semaphore.NewWeighted(total), total: total, wait: wait}
}

var current atomic.Pointer[budget]

func init() { current.Store(newBudget(DefaultBudgetBytes, budgetWait)) }

// SetBudget installs the process-wide decode budget. Called once at boot from
// config; values below MinBudgetBytes are raised to it.
func SetBudget(total int64) {
	if total < MinBudgetBytes {
		total = MinBudgetBytes
	}
	current.Store(newBudget(total, budgetWait))
}

// BudgetBytes reports the installed budget.
func BudgetBytes() int64 { return current.Load().total }

// acquire reserves need bytes, waiting at most b.wait. need must already be
// ≤ b.total (Optimize rejects larger estimates as ErrTooLarge first): x/sync's
// Acquire with n > size blocks until ctx ends, which here would turn a
// too-large image into a 2 s stall followed by a misleading "busy".
func (b *budget) acquire(ctx context.Context, need int64) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, b.wait)
	defer cancel()
	if err := b.sem.Acquire(waitCtx, need); err != nil {
		// The caller's own context ending (client gone, worker stopping) is
		// not "busy"; only our bounded wait running out is.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%w: needed ~%d MiB of %d MiB", ErrBusy, need>>20, b.total>>20)
	}
	b.admit(need)
	var once atomic.Bool
	return func() {
		if once.CompareAndSwap(false, true) {
			b.release(need)
		}
	}, nil
}

// admit books need bytes the semaphore already granted, first making sure
// the heap has the room the ledger promises. Bytes released but not yet
// collected still occupy the heap; if they exceed the room left after this
// reservation, the decode about to run would push the heap past the budget,
// so one collection runs first — on the goroutine that needs the room, before
// it allocates. When the room is clean (the common, uncontended case, or the
// runtime's own cycles already reclaimed it) nothing is forced.
//
// The previous policy forced a cycle at every release ≥ total/8, needed or
// not. Measured with a 123 MiB pointer-rich live heap standing in for the rest
// of the server: 40 sequential 3000×2000 PNGs forced 40 cycles and 7.3 s of GC
// CPU, 200 sequential 1280×900 screenshots forced 200 cycles and 37 s of GC
// CPU — each forced cycle marks the whole live heap. Charging the
// collection to the admission that actually needs the room keeps the heap
// bound and removes those cycles: TestBudget_UncontendedDecodesDoNotForceACollectionEach
// pins the count, TestBudget_TwentyParallelOptimizationsNeverExceedIt the heap.
func (b *budget) admit(need int64) {
	b.mu.Lock()
	if !b.dirtyLocked(need) {
		b.bookLocked(need)
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	b.gcMu.Lock()
	defer b.gcMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dirtyLocked(need) { // another admission may have collected meanwhile
		upTo := b.seq
		b.mu.Unlock()
		forceGC()
		b.mu.Lock()
		// runtime.GC returns after a full cycle that began after the call,
		// so everything released before it is gone. Runs released during the
		// cycle may have been marked live and stay on the books.
		kept := b.garbage[:0]
		for _, r := range b.garbage {
			if r.seq > upTo {
				kept = append(kept, r)
			}
		}
		b.garbage = kept
	}
	b.bookLocked(need)
}

// dirtyLocked reports whether uncollected released bytes exceed the room left
// once need is booked. Runs the runtime has certainly swept are dropped first:
// a cycle that STARTED after a release reclaims it, and the cycle two
// completions later is the first one guaranteed to have started after it.
func (b *budget) dirtyLocked(need int64) bool {
	now := completedGCCycles()
	var dirty int64
	kept := b.garbage[:0]
	for _, r := range b.garbage {
		if now < r.cycle+2 {
			kept = append(kept, r)
			dirty += r.bytes
		}
	}
	b.garbage = kept
	return b.inUse.Load()+need+dirty > b.total
}

func (b *budget) bookLocked(need int64) {
	now := b.inUse.Add(need)
	for {
		p := b.peak.Load()
		if now <= p || b.peak.CompareAndSwap(p, now) {
			break
		}
	}
}

// release moves need bytes from held to uncollected, then hands the room on.
// It never collects: the admission that needs the room decides that.
func (b *budget) release(need int64) {
	b.mu.Lock()
	b.seq++
	cycle := completedGCCycles()
	if n := len(b.garbage); n > 0 && b.garbage[n-1].cycle == cycle {
		b.garbage[n-1].bytes += need
		b.garbage[n-1].seq = b.seq
	} else {
		b.garbage = append(b.garbage, released{bytes: need, cycle: cycle, seq: b.seq})
	}
	b.inUse.Add(-need)
	b.mu.Unlock()
	b.sem.Release(need)
}

// forceGC and completedGCCycles are variables so a test can drive the ledger
// deterministically; production uses the runtime's own.
var (
	forceGC           = runtime.GC
	completedGCCycles = func() uint64 {
		s := [1]metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
		metrics.Read(s[:])
		return s[0].Value.Uint64()
	}
)

// SetRetryAfter adds the Retry-After header when err is ErrBusy. Handlers call
// it before writing the envelope RejectHTTP/AdmitHTTP chose, so the header and
// the 503 cannot drift apart.
func SetRetryAfter(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBusy) {
		w.Header().Set("Retry-After", strconv.Itoa(RetryAfterSeconds))
	}
}

// HoldBudgetForTest reserves n bytes of the installed budget until release is
// called, so a test in another package (an HTTP handler, the restore path) can
// put the process in the "budget full" state deterministically instead of
// racing a real decode for it. Production code has no reason to call it: the
// only legitimate holder of the budget is Optimize.
func HoldBudgetForTest(ctx context.Context, n int64) (release func(), err error) {
	return current.Load().acquire(ctx, n)
}
