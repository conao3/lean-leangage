package leangage

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"slices"
	"sync"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage/gen/httpformat"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/token"
)

// Claims are what a bearer token states. A token is
// `v1.<tenant>.<user>.<expiry unix seconds>.<hex hmac-sha256>`, where the tag signs every byte
// before the last dot. The bytes are written by functions generated from
// `langs/lean/Leangage/Token.lean` (package token), and the `Authorization` header is read by
// httpformat.Authenticate, generated from `langs/lean/Leangage/Http.lean`. This file computes and
// compares the tag.
//
// A secret is a key of HMAC-SHA256: at least 32 random bytes. An empty one signs what anyone can
// sign, and every function that takes a secret panics on it.
type Claims struct {
	Tenant uint64
	User   uint64
	Expiry uint64
}

func nonempty(secret []byte) {
	if len(secret) == 0 {
		panic("leangage: the secret is empty")
	}
}

func tag(secret []byte, payload []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	return mac.Sum(nil)
}

// Issue is a token of claims, signed with secret. It panics when secret is empty.
func Issue(secret []byte, claims Claims) string {
	nonempty(secret)
	payload := token.EncodePayload(claims.Tenant, claims.User, claims.Expiry)
	return string(token.Join(payload, tag(secret, payload)))
}

// Admit is the claims of the token in the `Authorization` header when its tag is the HMAC of
// its payload, or the answer to the request. A nil header is a request without one. The expiry
// is checked by the kernel's Request. Admit panics when secret is empty.
func Admit(secret []byte, header *string) (Claims, *httpformat.Response) {
	nonempty(secret)
	return admitAny([][]byte{secret}, header)
}

// admitAny is Admit with the tag of any of the secrets.
func admitAny(secrets [][]byte, header *string) (Claims, *httpformat.Response) {
	bearer, err := httpformat.Authenticate(header)
	if answer, ok := errors.AsType[*leanfran.ExceptError[httpformat.Response]](err); ok {
		return Claims{}, &answer.Value
	}
	if err != nil {
		panic(err)
	}
	signed := slices.ContainsFunc(secrets, func(secret []byte) bool {
		return hmac.Equal(tag(secret, bearer.Payload), bearer.Sig)
	})
	if !signed {
		answer := httpformat.Failed(httpformat.FailureBadSignature())
		return Claims{}, &answer
	}
	return Claims{Tenant: bearer.Tenant, User: bearer.User, Expiry: bearer.Exp}, nil
}

const remembered = 4096

// Verifier admits the headers signed with one of its secrets: the current one, and the previous
// ones while tokens signed with them are still in use. A header that it accepted is remembered by
// its exact bytes with its claims, and a later request with the same header gets them without a
// second reading.
type Verifier struct {
	secrets  [][]byte
	mu       sync.RWMutex
	accepted map[string]Claims
}

// NewVerifier is a verifier of secret and of the previous secrets. It panics when one is empty.
func NewVerifier(secret []byte, previous ...[]byte) *Verifier {
	secrets := append([][]byte{secret}, previous...)
	for _, s := range secrets {
		nonempty(s)
	}
	return &Verifier{secrets: secrets, accepted: map[string]Claims{}}
}

func (v *Verifier) Admit(header *string) (Claims, *httpformat.Response) {
	if header == nil {
		return admitAny(v.secrets, nil)
	}
	v.mu.RLock()
	claims, known := v.accepted[*header]
	v.mu.RUnlock()
	if known {
		return claims, nil
	}
	claims, answer := admitAny(v.secrets, header)
	if answer != nil {
		return Claims{}, answer
	}
	v.mu.Lock()
	if len(v.accepted) >= remembered {
		clear(v.accepted)
	}
	v.accepted[*header] = claims
	v.mu.Unlock()
	return claims, nil
}
