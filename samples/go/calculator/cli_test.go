package calculator

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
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

func TestCliGracefulShutdownOnSigterm(t *testing.T) {
	t.Parallel()
	binary := goServer(t)
	addr := freeAddr(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"LEANGAGE_SECRET=" + secret,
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
