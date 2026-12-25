package calculator

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCliIssueValidation(t *testing.T) {
	t.Parallel()
	binary := goServer(t)
	badCases := []string{
		"\uff11:\uff12",
		"18446744073709551616:1",
		"1:18446744073709551616",
		"1",
		":1",
		"1:",
		"-1:1",
		"1:abc",
	}
	for _, bad := range badCases {
		cmd := exec.Command(binary)
		cmd.Env = []string{
			"LEANGAGE_SECRET=" + secret,
			"LEANGAGE_ISSUE=" + bad,
		}
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 252 {
			t.Fatalf("LEANGAGE_ISSUE=%q: got err=%v out=%s, want exit 252", bad, err, out)
		}
	}

	cmd := exec.Command(binary)
	cmd.Env = []string{
		"LEANGAGE_SECRET=" + secret,
		"LEANGAGE_ISSUE=0:18446744073709551615",
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("valid LEANGAGE_ISSUE failed: %v", err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(out)), "v1.0.18446744073709551615.") {
		t.Fatalf("unexpected token output: %q", out)
	}
}

func TestCliExitCodes(t *testing.T) {
	t.Parallel()
	binary := goServer(t)
	const key, listen = "LEANGAGE_SECRET=" + secret, "LEANGAGE_LISTEN=127.0.0.1:0"
	const who = "LEANGAGE_ISSUE=1:7"
	for _, c := range []struct {
		env  []string
		code int
		name string
	}{
		{nil, 253, "LEANGAGE_SECRET"},
		{[]string{"LEANGAGE_SECRET=", who}, 253, "LEANGAGE_SECRET"},
		{[]string{key}, 253, "LEANGAGE_LISTEN"},
		{[]string{key, "LEANGAGE_LISTEN="}, 253, "LEANGAGE_LISTEN"},
		{[]string{key, "LEANGAGE_ISSUE="}, 253, "LEANGAGE_ISSUE"},
		{[]string{key, listen, "LEANGAGE_SECRET_PREVIOUS="}, 253, "LEANGAGE_SECRET_PREVIOUS"},
		{[]string{key, listen, "LEANGAGE_DATABASE_URL="}, 253, "LEANGAGE_DATABASE_URL"},
		{[]string{key, "LEANGAGE_LOCKDOWN=a:b"}, 253, "LEANGAGE_DATABASE_URL"},
		{[]string{key, "LEANGAGE_LOCKDOWN=a"}, 252, "LEANGAGE_LOCKDOWN"},
		{[]string{key, who, "LEANGAGE_ISSUE_TTL=0"}, 252, "LEANGAGE_ISSUE_TTL"},
		{[]string{key, who, "LEANGAGE_ISSUE_TTL=-1"}, 252, "LEANGAGE_ISSUE_TTL"},
		{[]string{key, who, "LEANGAGE_ISSUE_TTL=1h"}, 252, "LEANGAGE_ISSUE_TTL"},
		{[]string{key, "LEANGAGE_LISTEN=127.0.0.1"}, 252, "LEANGAGE_LISTEN"},
		{[]string{key, "LEANGAGE_LISTEN=127.0.0.1:65536"}, 252, "LEANGAGE_LISTEN"},
		{[]string{key, "LEANGAGE_LISTEN=::1:8080"}, 252, "LEANGAGE_LISTEN"},
		{[]string{key, listen, "LEANGAGE_DATABASE_URL=host=/nowhere"}, 255, "LEANGAGE_DATABASE_URL"},
		{[]string{key, "LEANGAGE_LISTEN=192.0.2.1:1"}, 255, "LEANGAGE_LISTEN"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, binary)
		cmd.Env = append([]string{}, c.env...)
		out, err := cmd.CombinedOutput()
		cancel()
		exitErr, ok := errors.AsType[*exec.ExitError](err)
		if !ok || exitErr.ExitCode() != c.code || !strings.Contains(string(out), c.name) {
			t.Errorf("%q: got err=%v out=%s, want exit %d and %s", c.env, err, out, c.code, c.name)
		}
	}
}

func TestCliIssueTTL(t *testing.T) {
	t.Parallel()
	binary := goServer(t)
	expiry := func(env ...string) uint64 {
		t.Helper()
		cmd := exec.Command(binary)
		cmd.Env = append([]string{"LEANGAGE_SECRET=" + secret, "LEANGAGE_ISSUE=1:7"}, env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.ParseUint(strings.Split(string(out), ".")[3], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := uint64(time.Now().Unix())
	day, minute := expiry(), expiry("LEANGAGE_ISSUE_TTL=60")
	after := uint64(time.Now().Unix())
	if day < before+86_400 || day > after+86_400 || minute < before+60 || minute > after+60 {
		t.Fatalf("a day: %d, a minute: %d, now: %d", day, minute, after)
	}
	if n := expiry("LEANGAGE_ISSUE_TTL=18446744073709551615"); n != math.MaxUint64 {
		t.Fatalf("got %d", n)
	}
}

func TestCliGracefulShutdownOnSigterm(t *testing.T) {
	t.Parallel()
	binary := goServer(t)
	addr := freeAddr(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"LEANGAGE_SECRET=new",
		"LEANGAGE_SECRET_PREVIOUS=" + secret,
		"LEANGAGE_LISTEN=" + addr,
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Go server: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start listening")
		}
		time.Sleep(20 * time.Millisecond)
	}
	res, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("healthz: %d %q", res.StatusCode, body)
	}
	res, err = http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != `{"ready":true}` {
		t.Fatalf("readyz: %d %q", res.StatusCode, body)
	}
	tok := bearer(1, 7)
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/rpc", strings.NewReader(`{"cmd":"set","value":9}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	rpcRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /rpc: %v", err)
	}
	_, _ = io.ReadAll(rpcRes.Body)
	_ = rpcRes.Body.Close()
	if rpcRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /rpc status: %d", rpcRes.StatusCode)
	}
	if err := cmd.Process.Signal(os.Signal(syscall.SIGTERM)); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server exited with error on SIGTERM: %v", err)
	}
}
