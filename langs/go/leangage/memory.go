package leangage

import (
	"bytes"
	"container/list"
	"sync"
	"sync/atomic"

	"github.com/conao3/leanfran-go"
)

type slot struct {
	scope string
	key   string
}

type stored[Reply any] struct {
	slot        slot
	fingerprint []byte
	reply       Reply
}

// MaxReplies is the number of replies an engine keeps for each tenant unless it is given another.
const MaxReplies = 10_000

// replies are the replies stored for one tenant, at most capacity: the one used least recently
// goes first. order holds them from the one used last.
type replies[Reply any] struct {
	capacity int
	order    *list.List
	stored   map[slot]*list.Element
}

func newReplies[Reply any](capacity int) *replies[Reply] {
	return &replies[Reply]{capacity: capacity, order: list.New(), stored: map[slot]*list.Element{}}
}

// get is the reply stored at, which becomes the one used last; nil without one.
func (r *replies[Reply]) get(at slot) *stored[Reply] {
	found, ok := r.stored[at]
	if !ok {
		return nil
	}
	r.order.MoveToFront(found)
	return found.Value.(*stored[Reply])
}

func (r *replies[Reply]) put(s *stored[Reply]) {
	if r.capacity <= 0 {
		return
	}
	r.stored[s.slot] = r.order.PushFront(s)
	if r.order.Len() > r.capacity {
		oldest := r.order.Remove(r.order.Back()).(*stored[Reply])
		delete(r.stored, oldest.slot)
	}
}

// tenant is one tenant's snapshot, in a region of its own, and the replies stored under its
// idempotency keys. mu is held across each of the tenant's commands.
type tenant[Snapshot, Reply any] struct {
	mu      sync.Mutex
	region  *leanfran.Region
	snap    Snapshot
	ready   bool
	replies *replies[Reply]
}

// MemoryEngine keeps every tenant's snapshot in this process, each in a [leanfran.Region] of
// its own. The commands of one tenant run one at a time and those of different tenants in
// parallel, on the callers' goroutines; a lock held only to look a tenant up guards the table
// of tenants. The engine keeps, for each tenant, the replies of the idempotency keys used last; a
// request with a key it no longer keeps runs again.
type MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error any] struct {
	kernel  Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]
	mu      sync.Mutex
	tenants map[uint64]*tenant[Snapshot, Reply]
	stopped atomic.Bool
	// maxReplies is the number of replies kept for each tenant.
	maxReplies int
}

// NewMemoryEngine is an engine that keeps [MaxReplies] replies for each tenant.
func NewMemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error any](
	kernel Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error],
) *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error] {
	return NewMemoryEngineWithMaxReplies(kernel, MaxReplies)
}

// NewMemoryEngineWithMaxReplies is an engine that keeps at most maxReplies replies for each
// tenant; zero or less keeps none.
func NewMemoryEngineWithMaxReplies[Principal, Snapshot, Command, WriteSet, Reply, Error any](
	kernel Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error], maxReplies int,
) *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error] {
	return &MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]{
		kernel:     kernel,
		tenants:    map[uint64]*tenant[Snapshot, Reply]{},
		maxReplies: maxReplies,
	}
}

// lookup is the tenant's entry, created when create is set; nil when it is not and the tenant
// has none.
func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) lookup(
	id uint64, create bool,
) *tenant[Snapshot, Reply] {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.tenants[id]
	if !ok && create {
		if e.stopped.Load() {
			return nil
		}
		t = &tenant[Snapshot, Reply]{region: leanfran.NewRegion(), replies: newReplies[Reply](e.maxReplies)}
		e.tenants[id] = t
	}
	return t
}

func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) run(
	t *tenant[Snapshot, Reply], actor Principal, cmd Command,
) (Reply, *Error) {
	var reply Reply
	var refusal *Error
	e.kernel.Scoped(t.region, func(kernel Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
		if !t.ready {
			t.snap = kernel.Init()
			t.ready = true
		}
		var ws WriteSet
		ws, reply, refusal = kernel.Transition(actor, t.snap, cmd)
		if refusal == nil {
			t.snap = kernel.Apply(t.snap, ws)
		}
	})
	return reply, refusal
}

func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) execute(
	t *tenant[Snapshot, Reply], actor Principal, cmd Command, idempotency *Idempotency,
) (Reply, *Error, error) {
	if idempotency == nil {
		reply, refusal := e.run(t, actor, cmd)
		return reply, refusal, nil
	}
	at := slot{idempotency.Scope, idempotency.Key}
	if found := t.replies.get(at); found != nil {
		if !bytes.Equal(found.fingerprint, idempotency.Fingerprint) {
			var zero Reply
			return zero, nil, ErrIdempotencyConflict
		}
		return found.reply, nil, nil
	}
	reply, refusal := e.run(t, actor, cmd)
	if refusal == nil {
		t.replies.put(&stored[Reply]{at, idempotency.Fingerprint, reply})
	}
	return reply, refusal, nil
}

// Inspect shows f the tenant's snapshot; it reports false before the tenant's first command.
func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Inspect(
	id uint64, f func(Snapshot),
) bool {
	t := e.lookup(id, false)
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ready {
		f(t.snap)
	}
	return t.ready
}

func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Execute(
	actor Principal, cmd Command, idempotency *Idempotency,
) (Reply, *Error, error) {
	if e.stopped.Load() {
		var zero Reply
		return zero, nil, ErrStopped
	}
	t := e.lookup(e.kernel.Tenant(actor), true)
	if t == nil {
		var zero Reply
		return zero, nil, ErrStopped
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e.stopped.Load() {
		var zero Reply
		return zero, nil, ErrStopped
	}
	finished := false
	defer func() {
		if !finished {
			e.stopped.Store(true)
		}
	}()
	reply, refusal, err := e.execute(t, actor, cmd, idempotency)
	finished = true
	return reply, refusal, err
}

// Ready is whether the engine runs commands: it was not closed, and no command panicked.
func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Ready() bool {
	return !e.stopped.Load()
}

// Close stops the engine and releases every tenant's snapshot. It waits for the commands that
// run; later ones fail with [ErrStopped].
func (e *MemoryEngine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopped.Store(true)
	for _, t := range e.tenants {
		t.mu.Lock()
		if t.ready {
			e.kernel.Release(t.snap)
			var zero Snapshot
			t.snap, t.ready = zero, false
		}
		t.mu.Unlock()
	}
}
