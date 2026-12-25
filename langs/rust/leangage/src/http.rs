//! `POST /rpc`: one kernel command per request; `GET /readyz`: whether the engine takes requests.
//!
//! The handler passes the request to generated functions and sends what they return. It reads the
//! `Authorization` header and gives it to [`token::Verifier::admit`] or
//! [`crate::http_format::authenticate_header`]; it gives the claims, the time and the body to
//! [`Api::request`]; it validates `Idempotency-Key` with [`crate::http_format::idempotency_key`];
//! it runs the command on the engine; and it gives the kernel's decision to [`Api::respond`] and
//! a failure of the engine to [`crate::http_format::failed`]. The status and the body of every
//! answer come from those functions, which are generated from `langs/lean/Leangage/Http.lean` and
//! from the kernel's module beside it (`samples/lean/Calculator/Wire.lean`).
//!
//! `GET /readyz` asks [`Engine::ready`] and sends what [`crate::http_format::readiness`] makes of
//! the answer.

use std::marker::PhantomData;
use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};

use axum::Router;
use axum::body::{Body as AxumBody, to_bytes};
use axum::extract::State;
use axum::http::header::{AUTHORIZATION, CONTENT_TYPE};
use axum::http::{HeaderMap, Request, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};

use crate::http_format::{self, Body, Failure, Header};
use crate::json_text;
use crate::{Engine, EngineError, Idempotency, Kernel, token};

/// A kernel's functions on the wire, implemented by delegating to functions generated from Lean.
pub trait Api<K: Kernel>: Send + Sync + 'static {
    /// What the engine runs for a request whose token, checked, claims `tenant`, `user` and
    /// `expiry`, at the time `now`; or the answer to the request.
    fn request(
        tenant: u64,
        user: u64,
        expiry: u64,
        now: u64,
        body: Body,
    ) -> Result<(K::Principal, K::Command), http_format::Response>;
    /// The answer to a command the kernel accepted or refused.
    fn respond(decision: Result<K::Reply, K::Error>) -> http_format::Response;
    /// Identifies the command under an idempotency key.
    fn fingerprint(cmd: &K::Command) -> Vec<u8>;
    /// Separates the idempotency keys of principals of one tenant.
    fn scope(actor: &K::Principal) -> String;
}

/// The bytes of the longest body a router reads unless it is given another limit: the generated
/// `maxBody`, 2 MiB.
pub fn max_body_bytes() -> usize {
    usize::try_from(http_format::max_body()).unwrap_or(usize::MAX)
}

struct App<K: Kernel, A, E> {
    engine: Arc<E>,
    verifier: token::Verifier,
    max_body_bytes: usize,
    marker: PhantomData<fn() -> (K, A)>,
}

fn visible(value: &str) -> bool {
    value
        .bytes()
        .all(|b| b == b'\t' || (0x20..=0x7e).contains(&b))
}

fn header_state(headers: &HeaderMap, name: impl axum::http::header::AsHeaderName) -> Header {
    let mut values = headers.get_all(name).iter();
    let Some(first) = values.next() else {
        return Header::Absent;
    };
    if values.next().is_some() {
        return Header::Invalid;
    }
    match first.to_str() {
        Ok(text) if visible(text) => Header::Value { s: text.to_owned() },
        _ => Header::Invalid,
    }
}

fn admit_header(
    verifier: &token::Verifier,
    header: Header,
) -> Result<token::Claims, http_format::Response> {
    match header {
        Header::Absent => verifier.admit(None),
        Header::Value { s } => verifier.admit(Some(&s)),
        Header::Invalid => match http_format::authenticate_header(Header::Invalid) {
            Err(answer) => Err(answer),
            Ok(_) => Err(http_format::failed(Failure::Broken)),
        },
    }
}

/// Sends a generated answer.
pub fn send(answer: http_format::Response) -> Response {
    let status = StatusCode::from_u16(answer.status).expect("a generated status is a status code");
    (status, [(CONTENT_TYPE, "application/json")], answer.body).into_response()
}

/// The failure a generated answer is made of.
pub fn failure(error: &EngineError) -> Failure {
    match error {
        EngineError::IdempotencyConflict => Failure::Conflict,
        EngineError::Stopped => Failure::Stopped,
        EngineError::RetriesExhausted => Failure::RetriesExhausted,
        EngineError::Database(_) => Failure::Database,
        EngineError::CommitUnknown => Failure::CommitUnknown,
        EngineError::Broken(_) => Failure::Broken,
    }
}

/// The body as the generated functions take it.
pub fn body_of(bytes: &[u8]) -> Body {
    match json_text::tokens(bytes) {
        Some(packed) => Body::Json { packed },
        None => Body::NotJson,
    }
}

/// Seconds since the Unix epoch.
///
/// If the system clock is set before the Unix epoch, returns `u64::MAX` so
/// expired tokens are never admitted.
pub fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(u64::MAX, |d| d.as_secs())
}

async fn read_body(body: AxumBody, limit: usize) -> Body {
    match to_bytes(body, limit).await {
        Ok(bytes) => body_of(&bytes),
        Err(err) => {
            if err.to_string().contains("length limit exceeded") {
                Body::TooLarge
            } else {
                Body::Unreadable
            }
        }
    }
}

async fn rpc<K: Kernel, A: Api<K>, E: Engine<K>>(
    State(app): State<Arc<App<K, A, E>>>,
    req: Request<AxumBody>,
) -> Response {
    let (parts, raw_body) = req.into_parts();
    let claims = match admit_header(&app.verifier, header_state(&parts.headers, AUTHORIZATION)) {
        Ok(claims) => claims,
        Err(answer) => return send(answer),
    };
    let parsed = read_body(raw_body, app.max_body_bytes).await;
    let (actor, cmd) = match A::request(claims.tenant, claims.user, claims.expiry, now(), parsed) {
        Ok(call) => call,
        Err(answer) => return send(answer),
    };
    let key = match http_format::idempotency_key(header_state(&parts.headers, "idempotency-key")) {
        Ok(key) => key,
        Err(answer) => return send(answer),
    };
    let idempotency = key.map(|key| Idempotency {
        scope: A::scope(&actor),
        key,
        fingerprint: A::fingerprint(&cmd),
    });
    match app.engine.execute(actor, cmd, idempotency).await {
        Ok(decision) => send(A::respond(decision)),
        Err(error) => send(http_format::failed(failure(&error))),
    }
}

/// A router with `POST /rpc` that authenticates with `secret` and runs commands on `engine`. It
/// reads a body of at most [`max_body_bytes`].
///
/// # Panics
///
/// If `secret` is empty.
pub fn rpc_router<K: Kernel, A: Api<K>, E: Engine<K>>(engine: Arc<E>, secret: Vec<u8>) -> Router {
    rpc_router_with_body_limit::<K, A, E>(engine, secret, max_body_bytes())
}

/// Like [`rpc_router`], but with a custom request body limit in bytes.
///
/// # Panics
///
/// If `secret` is empty.
pub fn rpc_router_with_body_limit<K: Kernel, A: Api<K>, E: Engine<K>>(
    engine: Arc<E>,
    secret: Vec<u8>,
    max_body_bytes: usize,
) -> Router {
    rpc_router_with_verifier::<K, A, E>(engine, token::Verifier::new(secret), max_body_bytes)
}

/// Like [`rpc_router_with_body_limit`], but with a verifier, which can admit the tokens of
/// previous secrets ([`token::Verifier::with_previous`]).
pub fn rpc_router_with_verifier<K: Kernel, A: Api<K>, E: Engine<K>>(
    engine: Arc<E>,
    verifier: token::Verifier,
    max_body_bytes: usize,
) -> Router {
    let app = Arc::new(App::<K, A, E> {
        engine,
        verifier,
        max_body_bytes,
        marker: PhantomData,
    });
    Router::new()
        .route("/rpc", post(rpc::<K, A, E>))
        .with_state(app)
}

/// A router with `GET /readyz`, which asks `engine` whether it can take a request now.
pub fn ready_router<K: Kernel, E: Engine<K>>(engine: Arc<E>) -> Router {
    Router::new().route(
        "/readyz",
        get(async move || send(http_format::readiness(engine.ready().await))),
    )
}
