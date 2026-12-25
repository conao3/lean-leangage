use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};

use axum::Router;
use axum::routing::get;
use leangage::http::{Api, max_body_bytes, ready_router, rpc_router_with_verifier};
use leangage::token::{Claims, Verifier, issue};
use leangage::{Engine, Kernel, Storage};
use leangage_pg::lockdown;

/// Connections of the PostgreSQL engine's pool.
pub const POOL_SIZE: usize = 16;

/// The exit code for an environment variable that is set to a malformed value.
pub const MALFORMED: i32 = 252;
/// The exit code for an environment variable that is required and missing, or set to nothing.
pub const MISSING: i32 = 253;
/// The exit code for a server or a task that fails to run.
pub const FAILED: i32 = 255;

/// The seconds an issued token is valid for unless `LEANGAGE_ISSUE_TTL` says otherwise.
const ISSUE_TTL: u64 = 86_400;

pub fn exit(code: i32, message: &str) -> ! {
    eprintln!("{message}");
    std::process::exit(code)
}

/// The value of an environment variable, which may be unset but not empty.
pub fn optional(name: &str) -> Option<String> {
    let value = std::env::var_os(name)?;
    match value.into_string() {
        Ok(value) if value.is_empty() => exit(MISSING, &format!("{name} is empty")),
        Ok(value) => Some(value),
        Err(_) => exit(MALFORMED, &format!("{name} is not UTF-8")),
    }
}

pub fn required(name: &str) -> String {
    optional(name).unwrap_or_else(|| exit(MISSING, &format!("{name} is required")))
}

/// A number in decimal digits, without a sign.
fn decimal(text: &str) -> Option<u64> {
    text.bytes()
        .all(|b| b.is_ascii_digit())
        .then(|| text.parse().ok())
        .flatten()
}

pub async fn run_admin<K: Storage>(secret: &[u8], database: Option<&str>) -> bool {
    if let Some(who) = optional("LEANGAGE_ISSUE") {
        let ids = who
            .split_once(':')
            .and_then(|(org, user)| Some((decimal(org)?, decimal(user)?)));
        let Some((tenant, user)) = ids else {
            exit(MALFORMED, "LEANGAGE_ISSUE must be <org>:<user>")
        };
        let ttl = match optional("LEANGAGE_ISSUE_TTL") {
            None => ISSUE_TTL,
            Some(text) => decimal(&text).filter(|ttl| *ttl > 0).unwrap_or_else(|| {
                exit(
                    MALFORMED,
                    "LEANGAGE_ISSUE_TTL must be a number of seconds above 0",
                )
            }),
        };
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        let claims = Claims {
            tenant,
            user,
            expiry: now.saturating_add(ttl),
        };
        println!("{}", issue(secret, claims));
        return true;
    }
    if let Some(roles) = optional("LEANGAGE_LOCKDOWN") {
        let Some((owner, engine)) = roles.split_once(':') else {
            exit(MALFORMED, "LEANGAGE_LOCKDOWN must be <owner>:<engine role>")
        };
        let Some(url) = database else {
            exit(MISSING, "LEANGAGE_LOCKDOWN needs LEANGAGE_DATABASE_URL")
        };
        if let Err(e) = lockdown::<K>(url, owner, engine).await {
            exit(FAILED, &format!("lockdown: {e}"))
        }
        return true;
    }
    false
}

/// The verifier of `secret` and of `LEANGAGE_SECRET_PREVIOUS`, whose tokens are still admitted.
fn verifier(secret: Vec<u8>) -> Verifier {
    let previous = optional("LEANGAGE_SECRET_PREVIOUS").map(String::into_bytes);
    Verifier::with_previous(secret, previous.into_iter().collect())
}

/// Whether the text is `<host>:<port>`, with an IPv6 address in brackets.
fn listens(text: &str) -> bool {
    text.rsplit_once(':').is_some_and(|(host, port)| {
        let bracketed = host.strip_prefix('[').and_then(|h| h.strip_suffix(']'));
        let named = bracketed.map_or(!host.contains([':', '[', ']']), |h| h.contains(':'));
        !host.is_empty() && named && decimal(port).is_some_and(|p| u16::try_from(p).is_ok())
    })
}

/// Serves `/healthz`, `/readyz` and `/rpc` on `LEANGAGE_LISTEN` until SIGINT or SIGTERM.
pub async fn serve<K: Kernel, A: Api<K>, E: Engine<K>>(engine: E, secret: Vec<u8>) {
    let listen = required("LEANGAGE_LISTEN");
    if !listens(&listen) {
        exit(MALFORMED, "LEANGAGE_LISTEN must be <host>:<port>")
    }
    let engine = Arc::new(engine);
    let router = Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .merge(ready_router::<K, E>(engine.clone()))
        .merge(rpc_router_with_verifier::<K, A, E>(
            engine,
            verifier(secret),
            max_body_bytes(),
        ));
    let served = async {
        let listener = tokio::net::TcpListener::bind(&listen).await?;
        axum::serve(listener, router)
            .with_graceful_shutdown(shutdown_signal())
            .await
    };
    if let Err(e) = served.await {
        exit(FAILED, &format!("LEANGAGE_LISTEN={listen}: {e}"))
    }
}

async fn shutdown_signal() {
    let ctrl_c = async {
        let _ = tokio::signal::ctrl_c().await;
    };
    #[cfg(unix)]
    let terminate = async {
        if let Ok(mut sig) =
            tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
        {
            sig.recv().await;
        } else {
            std::future::pending::<()>().await;
        }
    };
    #[cfg(not(unix))]
    let terminate = std::future::pending::<()>();
    tokio::select! {
        () = ctrl_c => {},
        () = terminate => {},
    }
}
