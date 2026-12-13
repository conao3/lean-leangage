//! Run a generated service through the ordinary engine protocol.
//! Fresh decisions carry a response. A replay reuses the kernel's existing storage codec.

use std::marker::PhantomData;

use crate::http::Api;
use crate::http_format::{Body, Response};
use crate::{Kernel, Storage, sql};

pub type Decision<K> =
    Result<(<K as Kernel>::WriteSet, (<K as Kernel>::Reply, Response)), Response>;
pub type Loaded<K> = Option<(<K as Kernel>::Snapshot, Decision<K>)>;

/// Implement with the two specializations of Leangage.Service.
pub trait Service: Storage + Api<Self> + Sized {
    fn run(actor: &Self::Principal, snap: &Self::View, cmd: &Self::Command) -> Decision<Self>;
    fn load_run(actor: &Self::Principal, rows: crate::Rows, cmd: &Self::Command) -> Loaded<Self>;
}

/// Use as the kernel and API of an HTTP server. The domain kernel remains usable on its own.
pub struct Served<K>(PhantomData<fn() -> K>);

impl<K: Service> Kernel for Served<K> {
    type Principal = K::Principal;
    type Command = K::Command;
    type Snapshot = K::Snapshot;
    type View = K::View;
    type WriteSet = K::WriteSet;
    type Reply = (K::Reply, Response);
    type Error = Response;

    fn init() -> K::Snapshot {
        K::init()
    }

    fn tenant(actor: &K::Principal) -> u64 {
        K::tenant(actor)
    }

    fn lend<R>(snap: &mut K::Snapshot, f: impl FnOnce(K::View) -> (K::View, R)) -> R {
        K::lend(snap, f)
    }

    fn transition(actor: &K::Principal, snap: &K::View, cmd: &K::Command) -> Decision<K> {
        K::run(actor, snap, cmd)
    }

    fn apply(snap: K::View, ws: K::WriteSet) -> K::View {
        K::apply(snap, ws)
    }

    fn read_only(cmd: &K::Command) -> bool {
        K::read_only(cmd)
    }
}

impl<K: Service> Storage for Served<K> {
    fn tables() -> Vec<sql::Tab> {
        K::tables()
    }

    fn load(rows: crate::Rows) -> Option<K::Snapshot> {
        K::load(rows)
    }

    fn load_transition(actor: &K::Principal, rows: crate::Rows, cmd: &K::Command) -> Loaded<K> {
        K::load_run(actor, rows, cmd)
    }

    fn writes(ws: &K::WriteSet) -> Vec<sql::Write> {
        K::writes(ws)
    }

    fn encode_reply(reply: &Self::Reply) -> Vec<u8> {
        K::encode_reply(&reply.0)
    }

    fn decode_reply(bytes: &[u8]) -> Option<Self::Reply> {
        let reply = K::decode_reply(bytes)?;
        let response = K::respond(Ok(reply.clone()));
        Some((reply, response))
    }
}

impl<K: Service> Api<Self> for Served<K> {
    fn request(
        tenant: u64,
        user: u64,
        expiry: u64,
        now: u64,
        body: Body,
    ) -> Result<(K::Principal, K::Command), Response> {
        K::request(tenant, user, expiry, now, body)
    }

    fn respond(decision: Result<(K::Reply, Response), Response>) -> Response {
        match decision {
            Ok((_, response)) | Err(response) => response,
        }
    }

    fn fingerprint(cmd: &K::Command) -> Vec<u8> {
        K::fingerprint(cmd)
    }

    fn scope(actor: &K::Principal) -> String {
        K::scope(actor)
    }
}
