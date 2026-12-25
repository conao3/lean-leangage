package leangage

import (
	"errors"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage/gen/httpformat"
)

// Api is a kernel's functions on the wire, implemented by delegating to functions generated
// from Lean.
type Api[Principal, Command, Reply, Error any] interface {
	// Request is what the engine runs for a request whose token, checked, claims tenant, user
	// and expiry, at the time now; or the answer to the request.
	Request(tenant, user, expiry, now uint64, body httpformat.Body) (Principal, Command, *httpformat.Response)
	// Respond is the answer to a command the kernel accepted (refusal is nil) or refused.
	Respond(reply Reply, refusal *Error) httpformat.Response
	// Fingerprint identifies the command under an idempotency key.
	Fingerprint(cmd Command) []byte
	// Scope separates the idempotency keys of principals of one tenant.
	Scope(actor Principal) string
}

// MaxBodyBytes is the length of the longest body RpcHandler reads: the generated
// httpformat.MaxBody, 2 MiB.
func MaxBodyBytes() int64 {
	return int64(httpformat.MaxBody())
}

// send writes a generated answer.
func send(w http.ResponseWriter, answer httpformat.Response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(answer.Status))
	_, _ = w.Write(answer.Body)
}

func visible(s string) bool {
	for _, b := range []byte(s) {
		if b != '\t' && (b < 0x20 || b > 0x7e) {
			return false
		}
	}
	return true
}

func headerState(r *http.Request, name string) httpformat.Header {
	values := r.Header[http.CanonicalHeaderKey(name)]
	if len(values) == 0 {
		return httpformat.HeaderAbsent{}
	}
	if len(values) != 1 || !visible(values[0]) {
		return httpformat.HeaderInvalid{}
	}
	return httpformat.HeaderValue{S: values[0]}
}

func admitHeader(verifier *Verifier, header httpformat.Header) (Claims, *httpformat.Response) {
	switch h := header.(type) {
	case httpformat.HeaderAbsent:
		return verifier.Admit(nil)
	case httpformat.HeaderValue:
		return verifier.Admit(&h.S)
	default:
		_, err := httpformat.AuthenticateHeader(header)
		if refusal, ok := errors.AsType[*leanfran.ExceptError[httpformat.Response]](err); ok {
			return Claims{}, &refusal.Value
		}
		broken := httpformat.Failed(httpformat.FailureBroken())
		return Claims{}, &broken
	}
}

// bodyOf reads the body as the generated functions take it.
func bodyOf(w http.ResponseWriter, r *http.Request, maxBodyBytes int64) httpformat.Body {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return httpformat.BodyTooLarge{}
	case err != nil:
		return httpformat.BodyUnreadable{}
	}
	return BodyOf(body)
}

// BodyOf is the bytes of a body as the generated functions take them: its tokens, or that it is
// not a JSON text.
func BodyOf(body []byte) httpformat.Body {
	tokens, ok := Tokens(body)
	if !ok {
		return httpformat.BodyNotJson{}
	}
	return httpformat.BodyJson{Packed: tokens}
}

// failure is the failure a generated answer is made of.
func failure(err error) httpformat.Failure {
	switch {
	case errors.Is(err, ErrIdempotencyConflict):
		return httpformat.FailureConflict()
	case errors.Is(err, ErrStopped):
		return httpformat.FailureStopped()
	case errors.Is(err, ErrRetriesExhausted):
		return httpformat.FailureRetriesExhausted()
	case errors.Is(err, ErrDatabase):
		return httpformat.FailureDatabase()
	case errors.Is(err, ErrCommitUnknown):
		return httpformat.FailureCommitUnknown()
	}
	return httpformat.FailureBroken()
}

// RpcHandler serves one kernel command per request, authenticated with secret and run on
// engine. Mount it at `POST /rpc`. It limits the request body to [MaxBodyBytes], and panics when
// secret is empty.
//
// The handler passes the request to generated functions and sends what they return. It gives
// the `Authorization` header to Verifier.Admit or httpformat.AuthenticateHeader; it gives the
// claims, the time and the body to Api.Request; it validates `Idempotency-Key` with
// httpformat.IdempotencyKey; it runs the command on the engine; and it gives the kernel's
// decision to Api.Respond and a failure of the engine to httpformat.Failed. The status and the
// body of every answer come from those functions, which are generated from
// `langs/lean/Leangage/Http.lean` and from the kernel's module beside it
// (`samples/lean/Calculator/Wire.lean`).
func RpcHandler[Principal, Command, Reply, Error any](
	engine Engine[Principal, Command, Reply, Error],
	api Api[Principal, Command, Reply, Error],
	secret []byte,
) http.Handler {
	return RpcHandlerWithBodyLimit(engine, api, secret, MaxBodyBytes())
}

// RpcHandlerWithBodyLimit is RpcHandler with a custom request body limit in bytes.
// A limit of zero or less accepts only an empty request body at the transport layer.
func RpcHandlerWithBodyLimit[Principal, Command, Reply, Error any](
	engine Engine[Principal, Command, Reply, Error],
	api Api[Principal, Command, Reply, Error],
	secret []byte,
	maxBodyBytes int64,
) http.Handler {
	return RpcHandlerWithVerifier(engine, api, NewVerifier(secret), maxBodyBytes)
}

// RpcHandlerWithVerifier is RpcHandlerWithBodyLimit with a verifier, which can admit the tokens
// of previous secrets.
func RpcHandlerWithVerifier[Principal, Command, Reply, Error any](
	engine Engine[Principal, Command, Reply, Error],
	api Api[Principal, Command, Reply, Error],
	verifier *Verifier,
	maxBodyBytes int64,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			send(w, httpformat.MethodNotAllowed())
			return
		}
		claims, answer := admitHeader(verifier, headerState(r, "Authorization"))
		if answer != nil {
			send(w, *answer)
			return
		}
		unix := time.Now().Unix()
		now := uint64(math.MaxUint64)
		if unix >= 0 {
			now = uint64(unix)
		}
		actor, cmd, answer := api.Request(claims.Tenant, claims.User, claims.Expiry, now, bodyOf(w, r, maxBodyBytes))
		if answer != nil {
			send(w, *answer)
			return
		}
		key, err := httpformat.IdempotencyKey(headerState(r, "Idempotency-Key"))
		if refusal, ok := errors.AsType[*leanfran.ExceptError[httpformat.Response]](err); ok {
			send(w, refusal.Value)
			return
		}
		if err != nil {
			send(w, httpformat.Failed(httpformat.FailureBroken()))
			return
		}
		var idempotency *Idempotency
		if key != nil {
			idempotency = &Idempotency{
				Scope:       api.Scope(actor),
				Key:         *key,
				Fingerprint: api.Fingerprint(cmd),
			}
		}
		reply, refusal, err := engine.Execute(actor, cmd, idempotency)
		if err != nil {
			send(w, httpformat.Failed(failure(err)))
			return
		}
		send(w, api.Respond(reply, refusal))
	})
}

// ReadyHandler answers whether engine can take a request now: what its method Ready says, sent as
// httpformat.Readiness makes it. An engine without [Readiness] is always ready. Mount it at
// `GET /readyz`.
func ReadyHandler[Principal, Command, Reply, Error any](
	engine Engine[Principal, Command, Reply, Error],
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probed, asks := engine.(Readiness)
		send(w, httpformat.Readiness(!asks || probed.Ready()))
	})
}
