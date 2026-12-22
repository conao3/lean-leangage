use std::time::{SystemTime, UNIX_EPOCH};

use axum::Router;
use axum::routing::get;
use leangage::Storage;
use leangage::token::{Claims, issue};
use leangage_pg::lockdown;

/// Connections of the PostgreSQL engine's pool.
pub const POOL_SIZE: usize = 16;

pub fn required(name: &str) -> String {
    std::env::var(name).unwrap_or_else(|_| {
        eprintln!("{name} is required");
        std::process::exit(255)
    })
}

pub async fn run_admin<K: Storage>(secret: &[u8], database: Option<&str>) -> bool {
    if let Ok(who) = std::env::var("LEANGAGE_ISSUE") {
        let ids = who
            .split_once(':')
            .and_then(|(org, user)| Some((org.parse::<u64>().ok()?, user.parse::<u64>().ok()?)));
        let Some((tenant, user)) = ids else {
            eprintln!("LEANGAGE_ISSUE must be <org>:<user>");
            std::process::exit(252)
        };
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        let claims = Claims {
            tenant,
            user,
            expiry: now.saturating_add(86_400),
        };
        println!("{}", issue(secret, claims));
        return true;
    }
    if let Ok(roles) = std::env::var("LEANGAGE_LOCKDOWN") {
        let (Some(url), Some((owner, engine))) = (database, roles.split_once(':')) else {
            eprintln!("LEANGAGE_LOCKDOWN=<owner>:<engine role> needs LEANGAGE_DATABASE_URL");
            std::process::exit(252)
        };
        if let Err(e) = lockdown::<K>(url, owner, engine).await {
            eprintln!("lockdown: {e}");
            std::process::exit(255)
        }
        return true;
    }
    false
}

pub async fn serve(rpc: Router) -> std::io::Result<()> {
    let router = Router::new()
        .route("/healthz", get(|| async { "ok" }))
        .merge(rpc);
    let listener = tokio::net::TcpListener::bind(required("LEANGAGE_LISTEN")).await?;
    axum::serve(listener, router)
        .with_graceful_shutdown(shutdown_signal())
        .await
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
