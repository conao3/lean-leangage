package calculator

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/conao3/lean-leangage/langs/go/leangage"
)

// Requests to `POST /rpc` get the statuses and bodies of the Rust server.
func TestRpc(t *testing.T) {
	secret := []byte("secret")
	engine := leangage.NewMemoryEngine(NewService())
	defer engine.Close()
	handler := leangage.RpcHandler(engine, NewService(), secret)
	bearer := func(user uint64) string {
		return "Bearer " + leangage.Issue(secret, leangage.Claims{Tenant: 1, User: user, Expiry: 1 << 62})
	}
	steps := []struct {
		user   uint64
		key    string
		body   string
		status int
		want   string
	}{
		{7, "", `{"cmd":"set","value":6}`, 200, `{"value":6}`},
		{7, "", `{"cmd":"apply","op":"mul","arg":7}`, 200, `{"value":42}`},
		{7, "", `{"cmd":"get"}`, 200, `{"value":42}`},
		{7, "", `{"cmd":"apply","op":"div","arg":0}`, 422, `{"error":"division_by_zero"}`},
		{7, "", `{"cmd":"apply","op":"sub","arg":43}`, 422, `{"error":"underflow"}`},
		{7, "", `{"cmd":"apply","op":"add","arg":18446744073709551615}`, 422, `{"error":"overflow"}`},
		{8, "", ` { "value" : 18446744073709551615 , "cmd" : "set" } `, 200, `{"value":18446744073709551615}`},
		{8, "", `{"cmd":"get"}`, 200, `{"value":18446744073709551615}`},
		{7, "", `{"cmd":"get"}`, 200, `{"value":42}`},
		{7, "k", `{"cmd":"apply","op":"add","arg":1}`, 200, `{"value":43}`},
		{7, "k", `{"cmd":"apply","op":"add","arg":1}`, 200, `{"value":43}`},
		{7, "k", `{"cmd":"apply","op":"add","arg":2}`, 422, `{"error":"idempotency key reused"}`},
		{8, "k", `{"cmd":"set","value":1}`, 200, `{"value":1}`},
		{7, "r", `{"cmd":"apply","op":"div","arg":0}`, 422, `{"error":"division_by_zero"}`},
		{7, "r", `{"cmd":"apply","op":"div","arg":43}`, 200, `{"value":1}`},
		{7, "", `{"cmd":"set"}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"set","value":6,"arg":1}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"get","value":6}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"apply","op":"pow","arg":1}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"apply","op":null,"arg":1}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"CMD":"get"}`, 400, "{\"error\":\"missing field `cmd`\"}"},
		{7, "", `{"cmd":"set","Value":6}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"set","value":"6"}`, 400, "{\"error\":\"`value` must be an integer below 2^64\"}"},
		{7, "", `{"cmd":"set","value":6.0}`, 400, "{\"error\":\"`value` must be an integer below 2^64\"}"},
		{7, "", `{"cmd":"set","value":-1}`, 400, "{\"error\":\"`value` must be an integer below 2^64\"}"},
		{7, "", `{"cmd":"set","value":null}`, 400, "{\"error\":\"`value` must be an integer below 2^64\"}"},
		{7, "", `{"cmd":"set","value":18446744073709551616}`, 400, "{\"error\":\"`value` must be an integer below 2^64\"}"},
		{7, "", `[]`, 400, `{"error":"not a calculator command"}`},
		{7, "", `null`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"get"} x`, 400, `{"error":"body is not JSON"}`},
		{7, "", `{"cmd":"get","cmd":"get"}`, 400, `{"error":"not a calculator command"}`},
		{7, "", `{"cmd":"apply","op":"add","arg":1.5}`, 400, "{\"error\":\"`arg` must be an integer below 2^64\"}"},
		{7, "", "\xff", 400, `{"error":"body is not JSON"}`},
		{7, "", strings.Repeat("[", 2<<20), 400, `{"error":"body is not JSON"}`},
		{7, "", strings.Repeat("[", 10_000) + strings.Repeat("]", 10_000), 400, `{"error":"not a calculator command"}`},
		{7, "", strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001), 400, `{"error":"body is not JSON"}`},
		{7, "", strings.Repeat("[", 2<<20+1), 413, `{"error":"request body too large"}`},
		{7, "", `{"cmd":"get"}`, 200, `{"value":1}`},
	}
	for i, step := range steps {
		request := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(step.body))
		request.Header.Set("Authorization", bearer(step.user))
		if step.key != "" {
			request.Header.Set("Idempotency-Key", step.key)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != step.status || response.Body.String() != step.want {
			t.Fatalf("step %d: %.60s: got %d %s", i, step.body, response.Code, response.Body.String())
		}
		if got := response.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("step %d: content type %q", i, got)
		}
	}
}

func TestFlatTenThousandElementArrayIsRefused(t *testing.T) {
	secret := []byte("secret")
	engine := leangage.NewMemoryEngine(NewService())
	defer engine.Close()
	handler := leangage.RpcHandler(engine, NewService(), secret)
	tok := leangage.Issue(secret, leangage.Claims{Tenant: 1, User: 7, Expiry: 1 << 62})

	var buf bytes.Buffer
	buf.WriteByte('[')
	for i := range 10_000 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('0')
	}
	buf.WriteByte(']')

	req := httptest.NewRequest(http.MethodPost, "/rpc", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != 400 || resp.Body.String() != `{"error":"not a calculator command"}` {
		t.Fatalf("flat 10k array: got %d %s", resp.Code, resp.Body.String())
	}
}

func TestTransportConformanceCases(t *testing.T) {
	secretBytes := []byte("secret")
	engine := leangage.NewMemoryEngine(NewService())
	defer engine.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("GET /readyz", leangage.ReadyHandler(engine))
	mux.Handle("POST /rpc", leangage.RpcHandlerWithBodyLimit(engine, NewService(), secretBytes, 64))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := srv.Listener.Addr().String()

	now := uint64(max(time.Now().Unix(), 0))
	validTok := leangage.Issue(secretBytes, leangage.Claims{Tenant: 1, User: 7, Expiry: now + 600})
	expiredTok := leangage.Issue(secretBytes, leangage.Claims{Tenant: 1, User: 7, Expiry: 1})

	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "http-cases.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		caseID, reqLine, authKind, bodyKind, keyKind, statusText, wantBody :=
			parts[0], parts[1], parts[2], parts[3], parts[4], parts[5], parts[6]
		wantStatus, err := strconv.Atoi(statusText)
		if err != nil {
			t.Fatal(err)
		}

		var raw bytes.Buffer
		raw.WriteString(reqLine + " HTTP/1.1\r\nHost: x\r\nConnection: close\r\n")
		switch authKind {
		case "none":
		case "valid":
			raw.WriteString("Authorization: Bearer " + validTok + "\r\n")
		case "expired":
			raw.WriteString("Authorization: Bearer " + expiredTok + "\r\n")
		case "non-ascii":
			raw.WriteString("Authorization: Bearer \xff\r\n")
		case "duplicate":
			raw.WriteString("Authorization: Bearer " + validTok + "\r\n")
			raw.WriteString("Authorization: Bearer " + validTok + "\r\n")
		default:
			t.Fatalf("unknown auth %q", authKind)
		}
		switch keyKind {
		case "none":
		case "non-ascii":
			raw.WriteString("Idempotency-Key: k\xff\r\n")
		case "nul":
			raw.WriteString("Idempotency-Key: k\x00v\r\n")
		case "duplicate":
			raw.WriteString("Idempotency-Key: a\r\nIdempotency-Key: b\r\n")
		case "empty":
			raw.WriteString("Idempotency-Key: \r\n")
		case "ok":
			raw.WriteString("Idempotency-Key: ok-1\r\n")
		case "longest":
			raw.WriteString("Idempotency-Key: " + strings.Repeat("k", 255) + "\r\n")
		case "long":
			raw.WriteString("Idempotency-Key: " + strings.Repeat("k", 256) + "\r\n")
		default:
			t.Fatalf("unknown key %q", keyKind)
		}
		var payload []byte
		switch bodyKind {
		case "empty":
		case "valid":
			payload = []byte(`{"cmd":"apply","op":"add","arg":1}`)
		case "oversized":
			payload = []byte(`{"cmd":"set","value":1` + strings.Repeat(" ", 80) + `}`)
		case "dup-cl":
			raw.WriteString("Content-Length: 34\r\nContent-Length: 2\r\n\r\n")
			raw.WriteString(`{"cmd":"apply","op":"add","arg":1}`)
		default:
			t.Fatalf("unknown body %q", bodyKind)
		}
		if bodyKind != "dup-cl" {
			if len(payload) > 0 {
				raw.WriteString("Content-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(payload)) + "\r\n")
			}
			raw.WriteString("\r\n")
			raw.Write(payload)
		}

		runs := 1
		if keyKind == "ok" {
			runs = 2
		}
		for range runs {
			conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
			if err != nil {
				t.Fatalf("case %s dial: %v", caseID, err)
			}
			_, _ = conn.Write(raw.Bytes())
			respBytes, err := io.ReadAll(conn)
			_ = conn.Close()
			if err != nil {
				t.Fatalf("case %s read: %v", caseID, err)
			}
			head, body, ok := strings.Cut(string(respBytes), "\r\n\r\n")
			if !ok {
				t.Fatalf("case %s malformed response: %q", caseID, respBytes)
			}
			fields := strings.Fields(strings.Split(head, "\r\n")[0])
			gotStatus, err := strconv.Atoi(fields[1])
			if err != nil {
				t.Fatalf("case %s status parse: %v", caseID, err)
			}
			if gotStatus != wantStatus {
				t.Fatalf("case %s: got status %d (%s), want %d", caseID, gotStatus, body, wantStatus)
			}
			if wantBody != "*" && body != wantBody {
				t.Fatalf("case %s: got body %q, want %q", caseID, body, wantBody)
			}
		}
	}
}
