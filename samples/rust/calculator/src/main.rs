#[path = "../../cli.rs"]
mod cli;

use leangage::memory::MemoryEngine;
use leangage::service::Served;
use leangage_calculator::Calculator;
use leangage_pg::{Config, PgEngine};

#[tokio::main]
async fn main() {
    let secret = cli::required("LEANGAGE_SECRET").into_bytes();
    let database = cli::optional("LEANGAGE_DATABASE_URL");
    if cli::run_admin::<Calculator>(&secret, database.as_deref()).await {
        return;
    }
    let Some(url) = database else {
        let engine = MemoryEngine::<Served<Calculator>>::new();
        return cli::serve::<Served<Calculator>, Served<Calculator>, _>(engine, secret).await;
    };
    match PgEngine::<Served<Calculator>>::connect(&url, cli::POOL_SIZE, Config::default()).await {
        Ok(engine) => cli::serve::<Served<Calculator>, Served<Calculator>, _>(engine, secret).await,
        Err(e) => cli::exit(cli::FAILED, &format!("LEANGAGE_DATABASE_URL: {e}")),
    }
}
