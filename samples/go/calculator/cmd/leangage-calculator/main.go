// Command leangage-calculator serves the calculator, or with LEANGAGE_ISSUE prints a token and
// exits; the token is valid for a day or LEANGAGE_ISSUE_TTL seconds. The server also admits the
// tokens signed with LEANGAGE_SECRET_PREVIOUS. With LEANGAGE_DATABASE_URL it stores the numbers in PostgreSQL;
// with LEANGAGE_LOCKDOWN=<owner>:<engine role> and an administrator's connection string it
// creates the tables for those roles and exits.
package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg"
	"github.com/conao3/lean-leangage/samples/go/calculator"
)

// poolSize is the number of connections of the PostgreSQL engine's pool.
const poolSize = 16

// issueTTL is how many seconds an issued token is valid unless LEANGAGE_ISSUE_TTL says otherwise.
const issueTTL = 86_400

// Exit codes: an environment variable set to a malformed value; one that is required and missing, or
// set to nothing; a server or a task that fails to run.
const (
	malformed = 252
	missing   = 253
	failed    = 255
)

func exit(code int, format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(code)
}

// optional is the value of an environment variable, which may be unset but not empty.
func optional(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	if ok && value == "" {
		exit(missing, "%s is empty", name)
	}
	return value, ok
}

func required(name string) string {
	value, ok := optional(name)
	if !ok {
		exit(missing, "%s is required", name)
	}
	return value
}

// issue prints a token for who, which is <org>:<user>.
func issue(secret []byte, who string) {
	org, user, found := strings.Cut(who, ":")
	tenant, errTenant := strconv.ParseUint(org, 10, 64)
	id, errUser := strconv.ParseUint(user, 10, 64)
	if !found || errTenant != nil || errUser != nil {
		exit(malformed, "LEANGAGE_ISSUE must be <org>:<user>")
	}
	ttl := uint64(issueTTL)
	if text, ok := optional("LEANGAGE_ISSUE_TTL"); ok {
		seconds, err := strconv.ParseUint(text, 10, 64)
		if err != nil || seconds == 0 {
			exit(malformed, "LEANGAGE_ISSUE_TTL must be a number of seconds above 0")
		}
		ttl = seconds
	}
	now := uint64(max(time.Now().Unix(), 0))
	expiry := now + min(ttl, math.MaxUint64-now)
	fmt.Println(leangage.Issue(secret, leangage.Claims{Tenant: tenant, User: id, Expiry: expiry}))
}

// listenAddr is LEANGAGE_LISTEN, which is <host>:<port>.
func listenAddr() string {
	addr := required("LEANGAGE_LISTEN")
	_, port, err := net.SplitHostPort(addr)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	if err != nil {
		exit(malformed, "LEANGAGE_LISTEN must be <host>:<port>")
	}
	return addr
}

func main() {
	secret := []byte(required("LEANGAGE_SECRET"))
	if who, ok := optional("LEANGAGE_ISSUE"); ok {
		issue(secret, who)
		return
	}
	database, stored := optional("LEANGAGE_DATABASE_URL")
	if roles, ok := optional("LEANGAGE_LOCKDOWN"); ok {
		owner, engine, found := strings.Cut(roles, ":")
		if !found {
			exit(malformed, "LEANGAGE_LOCKDOWN must be <owner>:<engine role>")
		}
		if !stored {
			exit(missing, "LEANGAGE_LOCKDOWN needs LEANGAGE_DATABASE_URL")
		}
		if err := pg.Lockdown(calculator.Calculator{}.Tables(), database, owner, engine); err != nil {
			exit(failed, "lockdown: %v", err)
		}
		return
	}
	addr := listenAddr()
	var previous [][]byte
	if text, ok := optional("LEANGAGE_SECRET_PREVIOUS"); ok {
		previous = append(previous, []byte(text))
	}
	verifier := leangage.NewVerifier(secret, previous...)
	var rpc, ready http.Handler
	var closeEngine func()
	service := calculator.NewService()
	if stored {
		engine, err := pg.Connect(service, database, poolSize, pg.DefaultConfig())
		if err != nil {
			exit(failed, "LEANGAGE_DATABASE_URL: %v", err)
		}
		closeEngine = engine.Close
		ready = leangage.ReadyHandler(engine)
		rpc = leangage.RpcHandlerWithVerifier(engine, service, verifier, leangage.MaxBodyBytes())
	} else {
		engine := leangage.NewMemoryEngine(service)
		closeEngine = engine.Close
		ready = leangage.ReadyHandler(engine)
		rpc = leangage.RpcHandlerWithVerifier(engine, service, verifier, leangage.MaxBodyBytes())
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("GET /readyz", ready)
	mux.Handle("POST /rpc", rpc)
	server := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		closeEngine()
		if !errors.Is(err, http.ErrServerClosed) {
			exit(failed, "LEANGAGE_LISTEN=%s: %v", addr, err)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		closeEngine()
		if err != nil {
			exit(failed, "shutdown: %v", err)
		}
	}
}
