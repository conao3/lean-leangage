//! The replies the memory engine keeps, and when it is ready.

use std::sync::Arc;
use std::task::{Context, Poll, Waker};

use leangage::memory::MemoryEngine;
use leangage::{Engine, EngineError, Idempotency, Kernel};

/// A counter per tenant. The command 0 panics.
struct Counter;

impl Kernel for Counter {
    type Principal = u64;
    type Snapshot = u64;
    type View = u64;
    type Command = u64;
    type WriteSet = u64;
    type Reply = u64;
    type Error = ();

    fn init() -> u64 {
        0
    }

    fn tenant(actor: &u64) -> u64 {
        *actor
    }

    fn lend<R>(snap: &mut u64, f: impl FnOnce(u64) -> (u64, R)) -> R {
        let (view, r) = f(*snap);
        *snap = view;
        r
    }

    fn transition(_: &u64, snap: &u64, cmd: &u64) -> Result<(u64, u64), ()> {
        assert_ne!(*cmd, 0);
        Ok((snap + cmd, snap + cmd))
    }

    fn apply(_: u64, ws: u64) -> u64 {
        ws
    }

    fn read_only(_: &u64) -> bool {
        false
    }
}

/// The memory engine never waits.
fn now<T>(future: impl Future<Output = T>) -> T {
    let mut future = std::pin::pin!(future);
    match future
        .as_mut()
        .poll(&mut Context::from_waker(Waker::noop()))
    {
        Poll::Ready(value) => value,
        Poll::Pending => panic!("the memory engine waits"),
    }
}

fn keyed(
    engine: &MemoryEngine<Counter>,
    tenant: u64,
    key: &str,
    cmd: u64,
) -> Result<u64, EngineError> {
    let idempotency = Idempotency {
        scope: String::new(),
        key: key.to_owned(),
        fingerprint: cmd.to_be_bytes().to_vec(),
    };
    now(engine.execute(tenant, cmd, Some(idempotency))).map(|decision| decision.unwrap())
}

#[test]
fn keeps_the_replies_used_last() {
    let engine = MemoryEngine::<Counter>::with_max_replies(2);
    assert_eq!(keyed(&engine, 1, "a", 1), Ok(1));
    assert_eq!(keyed(&engine, 1, "b", 1), Ok(2));
    assert_eq!(keyed(&engine, 1, "a", 1), Ok(1), "replayed");
    assert_eq!(keyed(&engine, 1, "c", 1), Ok(3), "forgets b");
    assert_eq!(keyed(&engine, 2, "x", 1), Ok(1), "another tenant");
    assert_eq!(keyed(&engine, 2, "y", 1), Ok(2));
    assert_eq!(keyed(&engine, 1, "a", 1), Ok(1), "replayed");
    assert_eq!(
        keyed(&engine, 1, "c", 2),
        Err(EngineError::IdempotencyConflict)
    );
    assert_eq!(keyed(&engine, 1, "b", 1), Ok(4), "runs again");
}

#[test]
fn keeps_no_reply_with_zero() {
    let engine = MemoryEngine::<Counter>::with_max_replies(0);
    assert_eq!(keyed(&engine, 1, "a", 1), Ok(1));
    assert_eq!(keyed(&engine, 1, "a", 1), Ok(2));
}

#[test]
fn ready_until_a_command_panics() {
    let engine = Arc::new(MemoryEngine::<Counter>::new());
    assert!(now(engine.ready()));
    let panics = engine.clone();
    assert!(
        std::thread::spawn(move || keyed(&panics, 1, "a", 0))
            .join()
            .is_err()
    );
    assert!(!now(engine.ready()));
}
