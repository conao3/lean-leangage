#[path = "../../cli.rs"]
mod cli;

use std::sync::Arc;

use leangage::http::rpc_router;
use leangage::memory::MemoryEngine;
use leangage::service::Served;
use leangage_calculator::Calculator;
use leangage_pg::{Config, PgEngine};

#[tokio::main]
async fn main() -> std::io::Result<()> {
    let secret = cli::required("LEANGAGE_SECRET").into_bytes();
    let database = std::env::var("LEANGAGE_DATABASE_URL").ok();
    if cli::run_admin::<Calculator>(&secret, database.as_deref()).await {
        return Ok(());
    }
    let rpc = match database {
        Some(url) => {
            match PgEngine::<Served<Calculator>>::connect(&url, cli::POOL_SIZE, Config::default())
                .await
            {
                Ok(engine) => rpc_router::<Served<Calculator>, Served<Calculator>, _>(
                    Arc::new(engine),
                    secret,
                ),
                Err(e) => {
                    eprintln!("LEANGAGE_DATABASE_URL: {e}");
                    std::process::exit(255)
                }
            }
        }
        None => {
            let engine = Arc::new(MemoryEngine::<Served<Calculator>>::new());
            rpc_router::<Served<Calculator>, Served<Calculator>, _>(engine, secret)
        }
    };
    cli::serve(rpc).await
}
