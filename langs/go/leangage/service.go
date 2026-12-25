package leangage

import (
	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage/gen/httpformat"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/sql"
)

// Served is a reply of the kernel with the answer the generated service made of it.
type Served[Reply any] struct {
	Reply    Reply
	Response httpformat.Response
}

// Domain is a kernel with its storage, its functions on the wire and the two entry points of its
// generated service (`run` and `loadRun`), each implemented by delegating to generated functions.
// Its Scoped gives run a kernel that is a Domain too.
type Domain[Principal, Snapshot, Command, WriteSet, Reply, Error any] interface {
	Storage[Principal, Snapshot, Command, WriteSet, Reply, Error]
	Api[Principal, Command, Reply, Error]
	// Run decides a command on a snapshot. A non-nil response is the answer to a refusal; the
	// write set then holds nothing to release.
	Run(actor Principal, snap Snapshot, cmd Command) (WriteSet, Served[Reply], *httpformat.Response)
	// LoadRun is Load and Run in one call, with its values in the region. False when a row is not
	// one the kernel stores; there are then no values to release.
	LoadRun(region *leanfran.Region, actor Principal, rows [][][]sql.Val, cmd Command) (
		Snapshot, WriteSet, Served[Reply], *httpformat.Response, bool)
}

// Service is the domain as an engine and [RpcHandler] take it: the engine runs the generated
// service, whose decision carries the answer, and stores a reply with the domain's codec.
type Service[Principal, Snapshot, Command, WriteSet, Reply, Error any] struct {
	domain Domain[Principal, Snapshot, Command, WriteSet, Reply, Error]
}

func NewService[Principal, Snapshot, Command, WriteSet, Reply, Error any](
	domain Domain[Principal, Snapshot, Command, WriteSet, Reply, Error],
) Service[Principal, Snapshot, Command, WriteSet, Reply, Error] {
	return Service[Principal, Snapshot, Command, WriteSet, Reply, Error]{domain}
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Init() Snapshot {
	return s.domain.Init()
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Tenant(actor Principal) uint64 {
	return s.domain.Tenant(actor)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Scoped(
	region *leanfran.Region,
	run func(Kernel[Principal, Snapshot, Command, WriteSet, Served[Reply], httpformat.Response]),
) {
	s.domain.Scoped(region, func(k Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
		run(NewService(k.(Domain[Principal, Snapshot, Command, WriteSet, Reply, Error])))
	})
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Transition(
	actor Principal, snap Snapshot, cmd Command,
) (WriteSet, Served[Reply], *httpformat.Response) {
	return s.domain.Run(actor, snap, cmd)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) LoadTransition(
	region *leanfran.Region, actor Principal, rows [][][]sql.Val, cmd Command,
) (Snapshot, WriteSet, Served[Reply], *httpformat.Response, bool) {
	return s.domain.LoadRun(region, actor, rows, cmd)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Apply(snap Snapshot, ws WriteSet) Snapshot {
	return s.domain.Apply(snap, ws)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Release(snap Snapshot) {
	s.domain.Release(snap)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) ReadOnly(cmd Command) bool {
	return s.domain.ReadOnly(cmd)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Tables() []sql.Tab {
	return s.domain.Tables()
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Load(rows [][][]sql.Val) (Snapshot, bool) {
	return s.domain.Load(rows)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Writes(ws WriteSet) []sql.Write {
	return s.domain.Writes(ws)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) EncodeStoredReply(reply Served[Reply]) []byte {
	return s.domain.EncodeStoredReply(reply.Reply)
}

// DecodeStoredReply is the stored reply of the domain with the answer Respond gives it.
func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) DecodeStoredReply(
	stored []byte,
) (Served[Reply], bool) {
	reply, ok := s.domain.DecodeStoredReply(stored)
	if !ok {
		return Served[Reply]{}, false
	}
	return Served[Reply]{reply, s.domain.Respond(reply, nil)}, true
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Request(
	tenant, user, expiry, now uint64, body httpformat.Body,
) (Principal, Command, *httpformat.Response) {
	return s.domain.Request(tenant, user, expiry, now, body)
}

// Respond is the answer the service made with its decision.
func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Respond(
	reply Served[Reply], refusal *httpformat.Response,
) httpformat.Response {
	if refusal != nil {
		return *refusal
	}
	return reply.Response
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Fingerprint(cmd Command) []byte {
	return s.domain.Fingerprint(cmd)
}

func (s Service[Principal, Snapshot, Command, WriteSet, Reply, Error]) Scope(actor Principal) string {
	return s.domain.Scope(actor)
}
