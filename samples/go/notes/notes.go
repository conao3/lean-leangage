// Package notes is the notes: the kernel is `samples/lean/Notes/Kernel.lean` and its tables
// `samples/lean/Notes/Store.lean`, generated to the packages kernel and store. Its Transition is
// the kernel's `handle` behind the guard of `langs/lean/Leangage/Authz.lean`.
package notes

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/sql"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg"
	"github.com/conao3/lean-leangage/samples/go/notes/gen/kernel"
	"github.com/conao3/lean-leangage/samples/go/notes/gen/store"
)

// Snapshot is one tenant's state, kept as a Lean value.
type Snapshot = leanfran.Value[kernel.Snapshot]

// WriteSet is the writes of an accepted command, kept as a Lean value.
type WriteSet = leanfran.Value[leanfran.ListType[kernel.Write]]

// Refusal is a refusal of the guarded kernel: the kernel's own, or the guard's.
type Refusal = kernel.LeangageAuthzGuardedNotesKernelError

// Notes implements the kernel and storage contracts of the notes.
type Notes struct {
	scope *leanfran.ValueScope
}

// Engine is the memory engine of the notes.
type Engine = leangage.MemoryEngine[kernel.Principal, Snapshot, kernel.Command, WriteSet, kernel.Reply, Refusal]

func NewEngine() *Engine {
	return leangage.NewMemoryEngine(Notes{})
}

// PgEngine is the PostgreSQL engine of the notes.
type PgEngine = pg.Engine[kernel.Principal, Snapshot, kernel.Command, WriteSet, kernel.Reply, Refusal]

// ConnectEngine opens a PostgreSQL engine for the notes.
func ConnectEngine(url string, size int, config pg.Config) (*PgEngine, error) {
	return pg.Connect(Notes{}, url, size, config)
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func (n Notes) Init() Snapshot {
	return kernel.Handle.In(n.scope).Init()
}

func (Notes) Tenant(actor kernel.Principal) uint64 {
	return kernel.Tenant(actor)
}

func (Notes) Scoped(
	region *leanfran.Region,
	run func(leangage.Kernel[kernel.Principal, Snapshot, kernel.Command, WriteSet, kernel.Reply, Refusal]),
) {
	region.WithValues(func(scope *leanfran.ValueScope) {
		run(Notes{scope})
	})
}

func (n Notes) Transition(
	actor kernel.Principal, snap Snapshot, cmd kernel.Command,
) (WriteSet, kernel.Reply, *Refusal) {
	values, handle := kernel.Value.In(n.scope), kernel.Handle.In(n.scope)
	who := values.NewPrincipal(actor)
	what := must(values.NewCommand(cmd))
	ws, reply, err := handle.Transition(who.Take(), snap.Borrow(), what.Take())
	if refusal, ok := errors.AsType[*leanfran.ExceptError[Refusal]](err); ok {
		return WriteSet{}, nil, &refusal.Value
	}
	if err != nil {
		panic(err)
	}
	defer reply.CloseIn(n.scope)
	return ws, values.ReadReply(reply), nil
}

func (n Notes) Apply(snap Snapshot, ws WriteSet) Snapshot {
	return kernel.Handle.In(n.scope).Apply(snap.Take(), ws.Take())
}

func (n Notes) Release(snap Snapshot) {
	snap.CloseIn(n.scope)
}

func (Notes) ReadOnly(cmd kernel.Command) bool {
	return must(kernel.ReadOnly(cmd))
}

func (Notes) Tables() []sql.Tab {
	return store.Tables()
}

func (n Notes) Load(rows [][][]sql.Val) (Snapshot, bool) {
	snap, err := store.Load(rows)
	if err != nil || snap == nil {
		return Snapshot{}, false
	}
	return must(kernel.Value.In(n.scope).NewSnapshot(*snap)), true
}

func (n Notes) Writes(ws WriteSet) []sql.Write {
	return must(store.Writes(kernel.Value.In(n.scope).ReadListWrite(ws)))
}

type storedReply struct {
	Kind    string          `json:"k"`
	Note    *kernel.Note    `json:"n,omitempty"`
	Notes   []kernel.Note   `json:"ns,omitempty"`
	Members []kernel.Member `json:"ms,omitempty"`
}

func (Notes) EncodeStoredReply(reply kernel.Reply) []byte {
	var sr storedReply
	switch r := reply.(type) {
	case kernel.ReplyDone:
		sr.Kind = "done"
	case kernel.ReplyFound:
		n := r.N
		sr.Kind = "found"
		sr.Note = &n
	case kernel.ReplyNotes:
		sr.Kind = "notes"
		sr.Notes = r.Ns
	case kernel.ReplyMembers:
		sr.Kind = "members"
		sr.Members = r.Ms
	default:
		panic(fmt.Sprintf("unknown reply %T", reply))
	}
	return must(json.Marshal(sr))
}

func (Notes) DecodeStoredReply(data []byte) (kernel.Reply, bool) {
	var sr storedReply
	if err := json.Unmarshal(data, &sr); err != nil {
		return nil, false
	}
	switch sr.Kind {
	case "done":
		return kernel.ReplyDone{}, true
	case "found":
		if sr.Note == nil {
			return nil, false
		}
		return kernel.ReplyFound{N: *sr.Note}, true
	case "notes":
		return kernel.ReplyNotes{Ns: sr.Notes}, true
	case "members":
		return kernel.ReplyMembers{Ms: sr.Members}, true
	}
	return nil, false
}

// RefusalName is the name of a refusal.
func RefusalName(refusal Refusal) string {
	switch r := refusal.(type) {
	case kernel.LeangageAuthzGuardedNotesKernelErrorDenied:
		return "denied"
	case kernel.LeangageAuthzGuardedNotesKernelErrorApp:
		switch r.E {
		case kernel.ErrorNotFound():
			return "not_found"
		case kernel.ErrorBadText():
			return "bad_text"
		}
	}
	panic(fmt.Sprintf("unknown refusal %v", refusal))
}
