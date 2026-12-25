//! An engine that keeps every tenant's snapshot in this process.

use std::collections::{BTreeMap, HashMap};
use std::sync::Mutex;

use crate::{Engine, EngineError, Executed, Idempotency, Kernel};

/// The replies an engine keeps for each tenant unless it is given another number.
pub const MAX_REPLIES: usize = 10_000;

/// Scope and idempotency key.
type Slot = (String, String);

struct Stored<R> {
    fingerprint: Vec<u8>,
    reply: R,
    used: u64,
}

/// The replies stored for one tenant, at most `capacity`: the one used least recently goes first.
struct Replies<R> {
    clock: u64,
    stored: HashMap<Slot, Stored<R>>,
    /// The slots by the time of their last use.
    order: BTreeMap<u64, Slot>,
}

impl<R> Default for Replies<R> {
    fn default() -> Self {
        Self {
            clock: 0,
            stored: HashMap::new(),
            order: BTreeMap::new(),
        }
    }
}

impl<R> Replies<R> {
    /// The reply stored in `slot`, which becomes the one used last.
    fn get(&mut self, slot: &Slot) -> Option<&Stored<R>> {
        let stored = self.stored.get_mut(slot)?;
        self.clock += 1;
        if let Some(slot) = self.order.remove(&stored.used) {
            self.order.insert(self.clock, slot);
        }
        stored.used = self.clock;
        Some(stored)
    }

    fn insert(&mut self, slot: Slot, fingerprint: Vec<u8>, reply: R, capacity: usize) {
        if capacity == 0 {
            return;
        }
        self.clock += 1;
        self.order.insert(self.clock, slot.clone());
        let used = self.clock;
        self.stored.insert(
            slot,
            Stored {
                fingerprint,
                reply,
                used,
            },
        );
        if self.stored.len() > capacity
            && let Some((_, oldest)) = self.order.pop_first()
        {
            self.stored.remove(&oldest);
        }
    }
}

/// Every tenant's snapshot and the stored replies.
struct Core<K: Kernel> {
    tenants: HashMap<u64, K::Snapshot>,
    replies: HashMap<u64, Replies<K::Reply>>,
    max_replies: usize,
}

impl<K: Kernel> Core<K> {
    fn run(&mut self, actor: &K::Principal, cmd: &K::Command) -> Result<K::Reply, K::Error> {
        let snap = self.tenants.entry(K::tenant(actor)).or_insert_with(K::init);
        K::lend(snap, |view| match K::transition(actor, &view, cmd) {
            Ok((ws, reply)) => (K::apply(view, ws), Ok(reply)),
            Err(e) => (view, Err(e)),
        })
    }

    fn execute(
        &mut self,
        actor: &K::Principal,
        cmd: &K::Command,
        idempotency: Option<Idempotency>,
    ) -> Executed<K> {
        let Some(idempotency) = idempotency else {
            return Ok(self.run(actor, cmd));
        };
        let tenant = K::tenant(actor);
        let slot = (idempotency.scope, idempotency.key);
        if let Some(stored) = self.replies.get_mut(&tenant).and_then(|r| r.get(&slot)) {
            return if stored.fingerprint == idempotency.fingerprint {
                Ok(Ok(stored.reply.clone()))
            } else {
                Err(EngineError::IdempotencyConflict)
            };
        }
        let result = self.run(actor, cmd);
        if let Ok(reply) = &result {
            self.replies.entry(tenant).or_default().insert(
                slot,
                idempotency.fingerprint,
                reply.clone(),
                self.max_replies,
            );
        }
        Ok(result)
    }
}

/// One lock around every tenant's snapshot: commands run one at a time, on the caller's thread. The
/// engine keeps, for each tenant, the replies of the idempotency keys used last; a request with a
/// key it no longer keeps runs again.
pub struct MemoryEngine<K: Kernel> {
    core: Mutex<Core<K>>,
}

impl<K: Kernel> Default for MemoryEngine<K> {
    fn default() -> Self {
        Self::with_max_replies(MAX_REPLIES)
    }
}

impl<K: Kernel> MemoryEngine<K> {
    pub fn new() -> Self {
        Self::default()
    }

    /// An engine that keeps at most `max_replies` replies for each tenant; 0 keeps none.
    pub fn with_max_replies(max_replies: usize) -> Self {
        Self {
            core: Mutex::new(Core {
                tenants: HashMap::new(),
                replies: HashMap::new(),
                max_replies,
            }),
        }
    }

    /// Shows `f` the tenant's snapshot; `None` before the tenant's first command or after the
    /// engine lock is poisoned by a panic.
    pub fn inspect<R>(&self, tenant: u64, f: impl FnOnce(&K::View) -> R) -> Option<R> {
        let mut core = self.core.lock().ok()?;
        let snap = core.tenants.get_mut(&tenant)?;
        Some(K::lend(snap, |view| {
            let seen = f(&view);
            (view, seen)
        }))
    }
}

impl<K: Kernel> Engine<K> for MemoryEngine<K> {
    async fn execute(
        &self,
        actor: K::Principal,
        cmd: K::Command,
        idempotency: Option<Idempotency>,
    ) -> Executed<K> {
        match self.core.lock() {
            Ok(mut core) => core.execute(&actor, &cmd, idempotency),
            Err(_) => Err(EngineError::Stopped),
        }
    }

    /// Whether no command has panicked while it held the snapshots.
    async fn ready(&self) -> bool {
        !self.core.is_poisoned()
    }
}
