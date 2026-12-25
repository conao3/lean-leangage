//! `connect_tls` and `lockdown_tls` through a proxy that ends TLS in front of the server's Unix
//! socket, on which PostgreSQL offers none.

mod common;

use std::sync::Arc;

use common::*;
use leangage::{Engine, EngineError};
use leangage_pg::testing::{ENGINE_ROLE, OWNER, cluster};
use leangage_pg::{Config, PgEngine, lockdown_tls};
use rcgen::{CertifiedKey, generate_simple_self_signed};
use rustls::pki_types::{PrivateKeyDer, PrivatePkcs8KeyDer};
use rustls::{ClientConfig, RootCertStore, ServerConfig};
use tokio::io::{AsyncReadExt, AsyncWriteExt, copy_bidirectional};
use tokio_postgres_rustls::MakeRustlsConnect;
use tokio_rustls::TlsAcceptor;

/// The message a client sends first to ask for TLS.
const SSL_REQUEST: [u8; 8] = [0, 0, 0, 8, 4, 210, 22, 47];

/// The port of the proxy, and a connector that trusts its certificate, which is for `localhost`.
async fn proxy() -> (u16, MakeRustlsConnect) {
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let CertifiedKey { cert, signing_key } =
        generate_simple_self_signed(["localhost".to_owned()]).unwrap();
    let key = PrivateKeyDer::Pkcs8(PrivatePkcs8KeyDer::from(signing_key.serialize_der()));
    let server = ServerConfig::builder_with_provider(provider.clone())
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_no_client_auth()
        .with_single_cert(vec![cert.der().clone()], key)
        .unwrap();
    let mut roots = RootCertStore::empty();
    roots.add(cert.der().clone()).unwrap();
    let client = ClientConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_root_certificates(roots)
        .with_no_client_auth();
    let acceptor = TlsAcceptor::from(Arc::new(server));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    tokio::spawn(async move {
        while let Ok((mut tcp, _)) = listener.accept().await {
            let acceptor = acceptor.clone();
            tokio::spawn(async move {
                let mut first = [0; 8];
                tcp.read_exact(&mut first).await.unwrap();
                assert_eq!(first, SSL_REQUEST);
                tcp.write_all(b"S").await.unwrap();
                let Ok(mut client) = acceptor.accept(tcp).await else {
                    return;
                };
                let mut server = tokio::net::UnixStream::connect(cluster().socket())
                    .await
                    .unwrap();
                let _ = copy_bidirectional(&mut client, &mut server).await;
            });
        }
    });
    (port, MakeRustlsConnect::new(client))
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn engine_and_lockdown_over_tls() {
    cluster().database("tls").await;
    let (port, tls) = proxy().await;
    let url = |host: &str, user: &str| {
        format!("host={host} hostaddr=127.0.0.1 port={port} user={user} dbname=tls sslmode=require")
    };
    lockdown_tls::<Cells, _>(
        &url("localhost", "postgres"),
        OWNER,
        ENGINE_ROLE,
        tls.clone(),
    )
    .await
    .unwrap();
    let pg = PgEngine::<Cells>::connect_tls(
        &url("localhost", ENGINE_ROLE),
        2,
        Config::default(),
        tls.clone(),
    )
    .await
    .unwrap();
    assert_eq!(pg.execute(actor(1), add(0, 2), None).await, Ok(Ok(2)));
    assert!(pg.ready().await);

    let other = url("example.com", ENGINE_ROLE);
    let refused = PgEngine::<Cells>::connect_tls(&other, 1, Config::default(), tls).await;
    assert!(
        matches!(refused, Err(EngineError::Database(_))),
        "a certificate for another host"
    );
    let localhost = url("localhost", ENGINE_ROLE);
    let plain = PgEngine::<Cells>::connect(&localhost, 1, Config::default());
    assert!(
        matches!(plain.await, Err(EngineError::Database(_))),
        "sslmode=require without TLS"
    );
}
