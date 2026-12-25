//! `POST /rpc` of the calculator: the status and the body of each answer.

use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode};
use leangage::http::{ready_router, rpc_router, rpc_router_with_body_limit};
use leangage::memory::MemoryEngine;
use leangage::service::Served;
use leangage::token::{Claims, issue};
use leangage_calculator::Calculator;
use tower::ServiceExt;

const SECRET: &[u8] = b"secret";

/// The `Authorization` header, the idempotency key, the body, and the status and the body of
/// the answer.
type Step = (
    Option<String>,
    Option<&'static str>,
    &'static str,
    u16,
    &'static str,
);

fn token(secret: &[u8], user: u64, expiry: u64) -> String {
    issue(
        secret,
        Claims {
            tenant: 1,
            user,
            expiry,
        },
    )
}

async fn post(
    router: &axum::Router,
    authorization: Option<String>,
    key: Option<&str>,
    body: Vec<u8>,
) -> (StatusCode, String) {
    let mut request = Request::post("/rpc");
    if let Some(authorization) = authorization {
        request = request.header("authorization", authorization);
    }
    if let Some(key) = key {
        request = request.header("idempotency-key", key);
    }
    let response = router
        .clone()
        .oneshot(request.body(Body::from(body)).expect("a request"))
        .await
        .expect("the router answers");
    let status = response.status();
    assert_eq!(
        response.headers().get("content-type").map(|v| v.as_bytes()),
        Some(&b"application/json"[..])
    );
    let bytes = to_bytes(response.into_body(), usize::MAX)
        .await
        .expect("a body");
    (status, String::from_utf8(bytes.to_vec()).expect("UTF-8"))
}

#[tokio::test]
async fn statuses_and_bodies() {
    let router = rpc_router::<Served<Calculator>, Served<Calculator>, _>(
        Arc::new(MemoryEngine::<Served<Calculator>>::new()),
        SECRET.to_vec(),
    );
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .expect("after 1970")
        .as_secs();
    let good = format!("Bearer {}", token(SECRET, 7, now + 600));
    let steps: Vec<Step> = vec![
        (
            None,
            None,
            "{",
            401,
            r#"{"error":"missing authorization header"}"#,
        ),
        (
            Some(format!("Basic {}", token(SECRET, 7, now + 600))),
            None,
            "{",
            401,
            r#"{"error":"authorization is not a bearer token"}"#,
        ),
        (
            Some("Bearer v1.1.1".to_owned()),
            None,
            "{",
            401,
            r#"{"error":"malformed token"}"#,
        ),
        (
            Some(format!("Bearer {}", token(b"other", 7, now + 600))),
            None,
            "{",
            401,
            r#"{"error":"bad token signature"}"#,
        ),
        (
            Some(format!("Bearer {}", token(b"other", 7, 1))),
            None,
            "{",
            401,
            r#"{"error":"bad token signature"}"#,
        ),
        (
            Some(format!("Bearer {}", token(SECRET, 7, 1))),
            None,
            "{",
            401,
            r#"{"error":"token expired"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"set","value":6}"#,
            200,
            r#"{"value":6}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#" { "value" : 7 , "cmd" : "set" } "#,
            200,
            r#"{"value":7}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"apply","op":"mul","arg":6}"#,
            200,
            r#"{"value":42}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"get"}"#,
            200,
            r#"{"value":42}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"apply","op":"div","arg":0}"#,
            422,
            r#"{"error":"division_by_zero"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"apply","op":"mul","arg":18446744073709551615}"#,
            422,
            r#"{"error":"overflow"}"#,
        ),
        (
            Some(good.clone()),
            Some("k"),
            r#"{"cmd":"apply","op":"add","arg":1}"#,
            200,
            r#"{"value":43}"#,
        ),
        (
            Some(good.clone()),
            Some("k"),
            r#"{"cmd":"apply","op":"add","arg":1}"#,
            200,
            r#"{"value":43}"#,
        ),
        (
            Some(good.clone()),
            Some("k"),
            r#"{"cmd":"apply","op":"add","arg":2}"#,
            422,
            r#"{"error":"idempotency key reused"}"#,
        ),
        (
            Some(good.clone()),
            None,
            "{",
            400,
            r#"{"error":"body is not JSON"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"get"} x"#,
            400,
            r#"{"error":"body is not JSON"}"#,
        ),
        (
            Some(good.clone()),
            None,
            "",
            400,
            r#"{"error":"body is not JSON"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"set"}"#,
            400,
            r#"{"error":"not a calculator command"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"set","value":6,"arg":1}"#,
            400,
            r#"{"error":"not a calculator command"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"get","cmd":"get"}"#,
            400,
            r#"{"error":"not a calculator command"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"apply","op":"pow","arg":1}"#,
            400,
            r#"{"error":"not a calculator command"}"#,
        ),
        (
            Some(good.clone()),
            None,
            "[]",
            400,
            r#"{"error":"not a calculator command"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"CMD":"get"}"#,
            400,
            r#"{"error":"missing field `cmd`"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"set","value":6.0}"#,
            400,
            r#"{"error":"`value` must be an integer below 2^64"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"set","value":18446744073709551616}"#,
            400,
            r#"{"error":"`value` must be an integer below 2^64"}"#,
        ),
        (
            Some(good.clone()),
            None,
            r#"{"cmd":"apply","op":"add","arg":-1}"#,
            400,
            r#"{"error":"`arg` must be an integer below 2^64"}"#,
        ),
    ];
    for (i, (authorization, key, body, status, want)) in steps.into_iter().enumerate() {
        let (got_status, got) = post(&router, authorization, key, body.as_bytes().to_vec()).await;
        assert_eq!(
            (got_status.as_u16(), got.as_str()),
            (status, want),
            "step {}",
            i + 1
        );
    }
    let (status, body) = post(&router, Some(good.clone()), None, vec![0xff, 0xfe]).await;
    assert_eq!(
        (status.as_u16(), body.as_str()),
        (400, r#"{"error":"body is not JSON"}"#)
    );
}

/// A body of nothing but `[`, as long as the route reads, is answered and not a crash.
#[tokio::test]
async fn a_deep_body_is_refused() {
    let router = rpc_router::<Served<Calculator>, Served<Calculator>, _>(
        Arc::new(MemoryEngine::<Served<Calculator>>::new()),
        SECRET.to_vec(),
    );
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .expect("after 1970")
        .as_secs();
    let good = format!("Bearer {}", token(SECRET, 7, now + 600));
    let deep = vec![b'['; 2 * 1024 * 1024 - 1];
    let (status, body) = post(&router, Some(good.clone()), None, deep).await;
    assert_eq!(
        (status.as_u16(), body.as_str()),
        (400, r#"{"error":"body is not JSON"}"#)
    );
    let mut nested = vec![b'['; 500_000];
    nested.extend(vec![b']'; 500_000]);
    let (status, body) = post(&router, Some(good.clone()), None, nested).await;
    assert_eq!(
        (status.as_u16(), body.as_str()),
        (400, r#"{"error":"body is not JSON"}"#)
    );
    let mut shallow = vec![b'['; 100];
    shallow.extend(vec![b']'; 100]);
    let (status, body) = post(&router, Some(good), None, shallow).await;
    assert_eq!(
        (status.as_u16(), body.as_str()),
        (400, r#"{"error":"not a calculator command"}"#)
    );
}

#[tokio::test]
async fn rpc_router_with_custom_body_limit() {
    let set = br#"{"cmd":"set","value":6}"#;
    let get = br#"{"cmd":"get"}"#;
    let router = rpc_router_with_body_limit::<Served<Calculator>, Served<Calculator>, _>(
        Arc::new(MemoryEngine::<Served<Calculator>>::new()),
        SECRET.to_vec(),
        set.len(),
    );
    let authorization = format!("Bearer {}", token(SECRET, 7, u64::MAX));
    let mut oversized = set.to_vec();
    oversized.push(b' ');
    let request = Request::post("/rpc")
        .header("authorization", authorization.as_str())
        .body(Body::from(oversized))
        .unwrap();
    let response = router.clone().oneshot(request).await.unwrap();
    assert_eq!(response.status(), StatusCode::PAYLOAD_TOO_LARGE);

    let (status, body) = post(&router, Some(authorization.clone()), None, get.to_vec()).await;
    assert_eq!((status, body.as_str()), (StatusCode::OK, r#"{"value":0}"#));
    let (status, body) = post(&router, Some(authorization), None, set.to_vec()).await;
    assert_eq!((status, body.as_str()), (StatusCode::OK, r#"{"value":6}"#));
}

#[tokio::test]
async fn flat_ten_thousand_element_array_is_refused() {
    let router = rpc_router::<Served<Calculator>, Served<Calculator>, _>(
        Arc::new(MemoryEngine::<Served<Calculator>>::new()),
        SECRET.to_vec(),
    );
    let authorization = format!("Bearer {}", token(SECRET, 7, u64::MAX));
    let mut flat = Vec::with_capacity(20_005);
    flat.push(b'[');
    for i in 0..10_000 {
        if i > 0 {
            flat.push(b',');
        }
        flat.push(b'0');
    }
    flat.push(b']');
    let (status, body) = post(&router, Some(authorization), None, flat).await;
    assert_eq!(
        (status.as_u16(), body.as_str()),
        (400, r#"{"error":"not a calculator command"}"#)
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn transport_conformance_cases() {
    use std::io::{Read, Write};
    use std::net::TcpStream;

    use axum::Router;
    use axum::routing::get;

    let engine = Arc::new(MemoryEngine::<Served<Calculator>>::new());
    let rpc = rpc_router_with_body_limit::<Served<Calculator>, Served<Calculator>, _>(
        engine.clone(),
        SECRET.to_vec(),
        64,
    );
    let app = Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .merge(ready_router::<Served<Calculator>, _>(engine))
        .merge(rpc);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs();
    let valid_tok = token(SECRET, 7, now + 600);
    let expired_tok = token(SECRET, 7, 1);
    let cases = include_str!("../../../../testdata/http-cases.txt");

    for raw_line in cases.lines() {
        let line = raw_line.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        let parts: Vec<&str> = line.split('|').map(str::trim).collect();
        let (case_id, req_line, auth_kind, body_kind, key_kind, want_status, want_body) = (
            parts[0],
            parts[1],
            parts[2],
            parts[3],
            parts[4],
            parts[5].parse::<u16>().unwrap(),
            parts[6],
        );
        let mut raw = Vec::new();
        raw.extend_from_slice(
            format!("{req_line} HTTP/1.1\r\nHost: x\r\nConnection: close\r\n").as_bytes(),
        );
        match auth_kind {
            "none" => {}
            "valid" => {
                raw.extend_from_slice(format!("Authorization: Bearer {valid_tok}\r\n").as_bytes())
            }
            "expired" => {
                raw.extend_from_slice(format!("Authorization: Bearer {expired_tok}\r\n").as_bytes())
            }
            "non-ascii" => raw.extend_from_slice(b"Authorization: Bearer \xff\r\n"),
            "duplicate" => {
                raw.extend_from_slice(format!("Authorization: Bearer {valid_tok}\r\n").as_bytes());
                raw.extend_from_slice(format!("Authorization: Bearer {valid_tok}\r\n").as_bytes());
            }
            other => panic!("unknown auth {other}"),
        }
        match key_kind {
            "none" => {}
            "non-ascii" => raw.extend_from_slice(b"Idempotency-Key: k\xff\r\n"),
            "nul" => raw.extend_from_slice(b"Idempotency-Key: k\x00v\r\n"),
            "duplicate" => raw.extend_from_slice(b"Idempotency-Key: a\r\nIdempotency-Key: b\r\n"),
            "empty" => raw.extend_from_slice(b"Idempotency-Key: \r\n"),
            "ok" => raw.extend_from_slice(b"Idempotency-Key: ok-1\r\n"),
            "longest" | "long" => {
                let length = if key_kind == "longest" { 255 } else { 256 };
                raw.extend_from_slice(
                    format!("Idempotency-Key: {}\r\n", "k".repeat(length)).as_bytes(),
                );
            }
            other => panic!("unknown key {other}"),
        }
        let payload: Vec<u8> = match body_kind {
            "empty" => Vec::new(),
            "valid" => br#"{"cmd":"apply","op":"add","arg":1}"#.to_vec(),
            "oversized" => {
                let mut b = br#"{"cmd":"set","value":1"#.to_vec();
                b.extend(vec![b' '; 80]);
                b.push(b'}');
                b
            }
            "dup-cl" => {
                let b = br#"{"cmd":"apply","op":"add","arg":1}"#.to_vec();
                raw.extend_from_slice(b"Content-Length: 34\r\nContent-Length: 2\r\n\r\n");
                raw.extend_from_slice(&b);
                Vec::new()
            }
            other => panic!("unknown body {other}"),
        };
        if body_kind != "dup-cl" {
            if !payload.is_empty() {
                raw.extend_from_slice(
                    format!(
                        "Content-Type: application/json\r\nContent-Length: {}\r\n",
                        payload.len()
                    )
                    .as_bytes(),
                );
            }
            raw.extend_from_slice(b"\r\n");
            raw.extend_from_slice(&payload);
        }

        let runs = if key_kind == "ok" { 2 } else { 1 };
        for _ in 0..runs {
            let req_bytes = raw.clone();
            let (status, resp_body) = tokio::task::spawn_blocking(move || {
                let mut stream = TcpStream::connect(addr).unwrap();
                let _ = stream.write_all(&req_bytes);
                let mut buf = Vec::new();
                stream.read_to_end(&mut buf).unwrap();
                let text = String::from_utf8_lossy(&buf).into_owned();
                let (head, body) = text.split_once("\r\n\r\n").unwrap();
                let code = head
                    .lines()
                    .next()
                    .unwrap()
                    .split_whitespace()
                    .nth(1)
                    .unwrap()
                    .parse::<u16>()
                    .unwrap();
                (code, body.to_owned())
            })
            .await
            .unwrap();
            assert_eq!(status, want_status, "case {case_id}: body={resp_body}");
            if want_body != "*" {
                assert_eq!(resp_body, want_body, "case {case_id}");
            }
        }
    }
    server.abort();
}
