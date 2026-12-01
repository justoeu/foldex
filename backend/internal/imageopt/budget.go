package imageopt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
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
	now := b.inUse.Add(need)
	for {
		p := b.peak.Load()
		if now <= p || b.peak.CompareAndSwap(p, now) {
			break
		}
	}
	var once atomic.Bool
	return func() {
		if once.CompareAndSwap(false, true) {
			// The budget counts bytes HELD; the Go heap also carries bytes
			// released but not yet collected, and with GOGC=100 a just-freed
			// 100 MiB frame can sit there while the next waiter decodes its
			// own. Measured: 20 parallel decodes under a 256 MiB budget
			// peaked at 311 MiB HeapInuse without this, 190 MiB with it.
			// Collecting BEFORE handing the room on is what makes the budget
			// a bound on the heap and not only on the ledger. The frames are
			// pointer-free, so the cycle is cheap, and it only runs for
			// reservations large enough to matter.
			if need >= b.total/8 {
				runtime.GC()
			}
			b.inUse.Add(-need)
			b.sem.Release(need)
		}
	}, nil
}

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
