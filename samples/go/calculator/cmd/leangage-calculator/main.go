// Command leangage-calculator serves the calculator, or with LEANGAGE_ISSUE prints a
// one-day token and exits. With LEANGAGE_DATABASE_URL it stores the numbers in PostgreSQL;
// with LEANGAGE_LOCKDOWN=<owner>:<engine role> and an administrator's connection string it
// creates the tables for those roles and exits.
package main

import (
	"context"
	"errors"
	"fmt"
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

func required(name string) string {
	value, ok := os.LookupEnv(name)
	if !ok {
		fmt.Fprintf(os.Stderr, "%s is required\n", name)
		os.Exit(255)
	}
	return value
}

func main() {
	secret := []byte(required("LEANGAGE_SECRET"))
	if who, ok := os.LookupEnv("LEANGAGE_ISSUE"); ok {
		org, user, found := strings.Cut(who, ":")
		tenant, errTenant := strconv.ParseUint(org, 10, 64)
		id, errUser := strconv.ParseUint(user, 10, 64)
		if !found || errTenant != nil || errUser != nil {
			fmt.Fprintln(os.Stderr, "LEANGAGE_ISSUE must be <org>:<user>")
			os.Exit(252)
		}
		expiry := uint64(max(time.Now().Unix(), 0)) + 86_400
		fmt.Println(leangage.Issue(secret, leangage.Claims{Tenant: tenant, User: id, Expiry: expiry}))
		return
	}
	database, stored := os.LookupEnv("LEANGAGE_DATABASE_URL")
	if roles, ok := os.LookupEnv("LEANGAGE_LOCKDOWN"); ok {
		owner, engine, found := strings.Cut(roles, ":")
		if !stored || !found {
			fmt.Fprintln(os.Stderr, "LEANGAGE_LOCKDOWN=<owner>:<engine role> needs LEANGAGE_DATABASE_URL")
			os.Exit(252)
		}
		if err := pg.Lockdown(calculator.Calculator{}.Tables(), database, owner, engine); err != nil {
			fmt.Fprintf(os.Stderr, "lockdown: %v\n", err)
			os.Exit(255)
		}
		return
	}
	var rpc http.Handler
	var closeEngine func()
	service := calculator.Service{}
	if stored {
		engine, err := pg.Connect(service, database, poolSize, pg.DefaultConfig())
		if err != nil {
			fmt.Fprintf(os.Stderr, "LEANGAGE_DATABASE_URL: %v\n", err)
			os.Exit(255)
		}
		closeEngine = engine.Close
		rpc = leangage.RpcHandler(engine, service, secret)
	} else {
		engine := leangage.NewMemoryEngine(service)
		closeEngine = engine.Close
		rpc = leangage.RpcHandler(engine, service, secret)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("POST /rpc", rpc)
	server := &http.Server{
		Addr:              required("LEANGAGE_LISTEN"),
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
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		closeEngine()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
