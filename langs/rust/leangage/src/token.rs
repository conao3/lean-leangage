//! Bearer tokens: `v1.<tenant>.<user>.<expiry unix seconds>.<hex hmac-sha256>`, where the tag
//! signs every byte before the last dot. The bytes are written by functions generated from
//! `langs/lean/Leangage/Token.lean` (`crate::token_format`: `encode_payload` and `join`), and the
//! `Authorization` header is read by `crate::http_format::authenticate`, generated from
//! `langs/lean/Leangage/Http.lean`. This module computes and compares the tag. A [`Verifier`]
//! remembers the headers it accepted, so a header is read and its tag computed once.
//!
//! A secret is a key of HMAC-SHA256: at least 32 random bytes. An empty one signs what anyone can
//! sign, and every function that takes a secret panics on it.

use std::collections::HashMap;
use std::sync::RwLock;

use hmac::{Hmac, KeyInit, Mac};
use sha2::Sha256;

use crate::http_format::{self, Failure, Response};
use crate::token_format;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Claims {
    pub tenant: u64,
    pub user: u64,
    pub expiry: u64,
}

fn mac(secret: &[u8], payload: &[u8]) -> Hmac<Sha256> {
    nonempty(secret);
    let mut mac = Hmac::<Sha256>::new_from_slice(secret).expect("HMAC takes a key of any length");
    mac.update(payload);
    mac
}

fn nonempty(secret: &[u8]) {
    assert!(!secret.is_empty(), "the secret is empty");
}

/// A token of `claims`, signed with `secret`.
///
/// # Panics
///
/// If `secret` is empty.
pub fn issue(secret: &[u8], claims: Claims) -> String {
    let payload = token_format::encode_payload(claims.tenant, claims.user, claims.expiry);
    let tag = mac(secret, &payload).finalize().into_bytes().to_vec();
    String::from_utf8(token_format::join(payload, tag)).expect("a token is ASCII")
}

/// The claims of the token in the `Authorization` header when its tag is the HMAC of its
/// payload, or the answer to the request. The expiry is checked by the kernel's `request`.
///
/// # Panics
///
/// If `secret` is empty.
pub fn admit(secret: &[u8], header: Option<&str>) -> Result<Claims, Response> {
    nonempty(secret);
    admit_any(&[secret], header)
}

/// [`admit`] with the tag of any of `secrets`.
fn admit_any(secrets: &[impl AsRef<[u8]>], header: Option<&str>) -> Result<Claims, Response> {
    let bearer = http_format::authenticate(header.map(str::to_owned))?;
    let signed = secrets.iter().any(|secret| {
        mac(secret.as_ref(), &bearer.payload)
            .verify_slice(&bearer.sig)
            .is_ok()
    });
    if !signed {
        return Err(http_format::failed(Failure::BadSignature));
    }
    Ok(Claims {
        tenant: bearer.tenant,
        user: bearer.user,
        expiry: bearer.exp,
    })
}

const REMEMBERED: usize = 4096;

/// Admits the headers signed with one of its secrets: the current one, and the previous ones while
/// tokens signed with them are still in use. A header that it accepted is remembered by its exact
/// bytes with its claims, and a later request with the same header gets them without a second
/// reading.
pub struct Verifier {
    secrets: Vec<Vec<u8>>,
    accepted: RwLock<HashMap<String, Claims>>,
}

impl Verifier {
    /// # Panics
    ///
    /// If `secret` is empty.
    pub fn new(secret: Vec<u8>) -> Self {
        Self::with_previous(secret, Vec::new())
    }

    /// A verifier that also admits the headers signed with one of `previous`.
    ///
    /// # Panics
    ///
    /// If a secret is empty.
    pub fn with_previous(secret: Vec<u8>, previous: Vec<Vec<u8>>) -> Self {
        let mut secrets = vec![secret];
        secrets.extend(previous);
        secrets.iter().for_each(|secret| nonempty(secret));
        Self {
            secrets,
            accepted: RwLock::new(HashMap::new()),
        }
    }

    pub fn admit(&self, header: Option<&str>) -> Result<Claims, Response> {
        let Some(text) = header else {
            return admit_any(&self.secrets, None);
        };
        let known = self
            .accepted
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .get(text)
            .copied();
        if let Some(claims) = known {
            return Ok(claims);
        }
        let claims = admit_any(&self.secrets, header)?;
        let mut accepted = self.accepted.write().unwrap_or_else(|e| e.into_inner());
        if accepted.len() >= REMEMBERED {
            accepted.clear();
        }
        accepted.insert(text.to_owned(), claims);
        Ok(claims)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CLAIMS: Claims = Claims {
        tenant: 12,
        user: 3,
        expiry: 100,
    };

    fn refusal(result: Result<Claims, Response>) -> (u16, String) {
        let response = result.expect_err("the header is refused");
        (
            response.status,
            String::from_utf8(response.body).expect("a body is UTF-8"),
        )
    }

    #[test]
    fn round_trip() {
        let token = issue(b"secret", CLAIMS);
        assert_eq!(
            token,
            "v1.12.3.100.92d8dbd227b10b563128870c7c8bdef0313f9c5ae04a1b121b159d263a14239b"
        );
        assert_eq!(
            admit(b"secret", Some(&format!("Bearer {token}"))).ok(),
            Some(CLAIMS)
        );
    }

    #[test]
    fn verifier_remembers_only_what_it_accepted() {
        let verifier = Verifier::new(b"secret".to_vec());
        let header = format!("Bearer {}", issue(b"secret", CLAIMS));
        assert_eq!(verifier.admit(Some(&header)).ok(), Some(CLAIMS));
        assert_eq!(verifier.admit(Some(&header)).ok(), Some(CLAIMS));
        let forged = header.replacen("v1.12.", "v1.13.", 1);
        let bad = (401, r#"{"error":"bad token signature"}"#.to_owned());
        assert_eq!(refusal(verifier.admit(Some(&forged))), bad);
        assert_eq!(refusal(verifier.admit(Some(&forged))), bad);
    }

    #[test]
    fn previous_secrets_admit_and_do_not_sign() {
        let old = format!("Bearer {}", issue(b"old", CLAIMS));
        let new = format!("Bearer {}", issue(b"new", CLAIMS));
        let other = format!("Bearer {}", issue(b"other", CLAIMS));
        let bad = (401, r#"{"error":"bad token signature"}"#.to_owned());
        let rotating = Verifier::with_previous(b"new".to_vec(), vec![b"old".to_vec()]);
        assert_eq!(rotating.admit(Some(&new)).ok(), Some(CLAIMS));
        assert_eq!(rotating.admit(Some(&old)).ok(), Some(CLAIMS));
        assert_eq!(refusal(rotating.admit(Some(&other))), bad);
        let rotated = Verifier::new(b"new".to_vec());
        assert_eq!(rotated.admit(Some(&new)).ok(), Some(CLAIMS));
        assert_eq!(refusal(rotated.admit(Some(&old))), bad);
    }

    #[test]
    fn empty_secrets_panic() {
        let calls: [fn(); 4] = [
            || drop(issue(b"", CLAIMS)),
            || drop(admit(b"", None)),
            || drop(Verifier::new(Vec::new())),
            || drop(Verifier::with_previous(b"new".to_vec(), vec![Vec::new()])),
        ];
        for call in calls {
            assert!(std::panic::catch_unwind(call).is_err());
        }
    }

    #[test]
    fn rejects() {
        let header = format!("Bearer {}", issue(b"secret", CLAIMS));
        let bad = (401, r#"{"error":"bad token signature"}"#.to_owned());
        assert_eq!(refusal(admit(b"other", Some(&header))), bad);
        let forged = header.replacen("v1.12.", "v1.13.", 1);
        assert_eq!(refusal(admit(b"secret", Some(&forged))), bad);
        let malformed = (401, r#"{"error":"malformed token"}"#.to_owned());
        assert_eq!(
            refusal(admit(b"secret", Some("Bearer v1.012.3.100.00"))),
            malformed
        );
        assert_eq!(
            refusal(admit(b"secret", Some("Bearer v1.12.3.100"))),
            malformed
        );
        assert_eq!(
            refusal(admit(b"secret", None)),
            (
                401,
                r#"{"error":"missing authorization header"}"#.to_owned()
            )
        );
        assert_eq!(
            refusal(admit(b"secret", Some(&header[7..]))),
            (
                401,
                r#"{"error":"authorization is not a bearer token"}"#.to_owned()
            )
        );
    }
}
