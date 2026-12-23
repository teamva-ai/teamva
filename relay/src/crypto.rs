use aes_gcm::aead::{Aead, KeyInit, Payload};
use aes_gcm::{Aes256Gcm, Nonce};
use base64::engine::general_purpose::STANDARD as B64;
use base64::Engine;
use hkdf::Hkdf;
use hmac::{Hmac, Mac};
use rand::rngs::OsRng;
use rand::RngCore;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use x25519_dalek::{PublicKey, StaticSecret};

type HmacSha256 = Hmac<Sha256>;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Envelope {
    #[serde(rename = "type")]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub client_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub payload: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HandshakeC2H {
    pub c_pub: String,
    pub c_nonce: String,
    pub c_proof: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HandshakeH2C {
    pub h_pub: String,
    pub h_nonce: String,
    pub h_proof: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TunnelMessage {
    pub op: String,
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub method: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<u16>,
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub headers: std::collections::BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub set_cookies: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub body_b64: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub data: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
}

const PSK_PBKDF2_ITERATIONS: u32 = 100_000;

pub fn derive_psk(tunnel_id: &str, passphrase: &str) -> [u8; 32] {
    let salt = format!("teamva-e2e-v1-psk:{tunnel_id}");
    pbkdf2_hmac_sha256_32(passphrase.as_bytes(), salt.as_bytes(), PSK_PBKDF2_ITERATIONS)
}

fn pbkdf2_hmac_sha256_32(password: &[u8], salt: &[u8], iterations: u32) -> [u8; 32] {
    let mut mac = <HmacSha256 as Mac>::new_from_slice(password).expect("HMAC key");
    mac.update(salt);
    mac.update(&1u32.to_be_bytes());
    let mut u: [u8; 32] = mac.finalize().into_bytes().into();
    let mut dk = u;
    for _ in 1..iterations {
        let mut mac = <HmacSha256 as Mac>::new_from_slice(password).expect("HMAC key");
        mac.update(&u);
        u = mac.finalize().into_bytes().into();
        for (d, b) in dk.iter_mut().zip(u.iter()) {
            *d ^= b;
        }
    }
    dk
}

fn compute_c2h_proof(psk: &[u8; 32], tunnel_id: &str, c_pub: &[u8; 32], c_nonce: &[u8; 16]) -> [u8; 32] {
    let mut mac = <HmacSha256 as Mac>::new_from_slice(psk).expect("HMAC key");
    mac.update(b"c2h");
    mac.update(tunnel_id.as_bytes());
    mac.update(c_pub);
    mac.update(c_nonce);
    mac.finalize().into_bytes().into()
}

fn compute_transcript(
    tunnel_id: &str,
    c_pub: &[u8; 32],
    c_nonce: &[u8; 16],
    h_pub: &[u8; 32],
    h_nonce: &[u8; 16],
) -> [u8; 32] {
    let mut hasher = Sha256::new();
    hasher.update(b"teamva-e2e-v1");
    hasher.update(tunnel_id.as_bytes());
    hasher.update(c_pub);
    hasher.update(c_nonce);
    hasher.update(h_pub);
    hasher.update(h_nonce);
    hasher.finalize().into()
}

fn compute_h2c_proof(psk: &[u8; 32], transcript: &[u8; 32]) -> [u8; 32] {
    let mut mac = <HmacSha256 as Mac>::new_from_slice(psk).expect("HMAC key");
    mac.update(b"h2c");
    mac.update(transcript);
    mac.finalize().into_bytes().into()
}

fn derive_session_keys(shared: &[u8; 32], psk: &[u8; 32], transcript: &[u8; 32]) -> ([u8; 32], [u8; 32]) {
    let mut ikm = [0u8; 64];
    ikm[..32].copy_from_slice(shared);
    ikm[32..].copy_from_slice(psk);
    let hk = Hkdf::<Sha256>::new(Some(transcript), &ikm);
    let mut okm = [0u8; 64];
    hk.expand(b"teamva-e2e-v1-keys", &mut okm).expect("HKDF expand");
    let mut c2h = [0u8; 32];
    let mut h2c = [0u8; 32];
    c2h.copy_from_slice(&okm[..32]);
    h2c.copy_from_slice(&okm[32..]);
    (c2h, h2c)
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0u8;
    for (x, y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}

pub struct ClientHandshake {
    tunnel_id: String,
    psk: [u8; 32],
    c_secret: StaticSecret,
    c_pub: [u8; 32],
    c_nonce: [u8; 16],
}

impl ClientHandshake {
    pub fn start(tunnel_id: &str, passphrase: &str) -> (Self, HandshakeC2H) {
        let psk = derive_psk(tunnel_id, passphrase);
        let c_secret = StaticSecret::random_from_rng(OsRng);
        let c_pub = PublicKey::from(&c_secret).to_bytes();
        let mut c_nonce = [0u8; 16];
        OsRng.fill_bytes(&mut c_nonce);
        let proof = compute_c2h_proof(&psk, tunnel_id, &c_pub, &c_nonce);
        let msg = HandshakeC2H {
            c_pub: B64.encode(c_pub),
            c_nonce: B64.encode(c_nonce),
            c_proof: B64.encode(proof),
        };
        (
            Self {
                tunnel_id: tunnel_id.to_string(),
                psk,
                c_secret,
                c_pub,
                c_nonce,
            },
            msg,
        )
    }

    pub fn finish(self, client_id: &str, h2c: &HandshakeH2C) -> Result<SessionCipher, String> {
        let h_pub_bytes = B64.decode(&h2c.h_pub).map_err(|_| "invalid h_pub")?;
        let h_nonce_bytes = B64.decode(&h2c.h_nonce).map_err(|_| "invalid h_nonce")?;
        let h_proof_bytes = B64.decode(&h2c.h_proof).map_err(|_| "invalid h_proof")?;
        let h_pub: [u8; 32] = h_pub_bytes.try_into().map_err(|_| "bad h_pub len")?;
        let h_nonce: [u8; 16] = h_nonce_bytes.try_into().map_err(|_| "bad h_nonce len")?;
        let transcript = compute_transcript(&self.tunnel_id, &self.c_pub, &self.c_nonce, &h_pub, &h_nonce);
        let expected_proof = compute_h2c_proof(&self.psk, &transcript);
        if !constant_time_eq(&expected_proof, &h_proof_bytes) {
            return Err("host authentication failed: wrong passphrase or MITM detected".to_string());
        }
        let shared = self.c_secret.diffie_hellman(&PublicKey::from(h_pub)).to_bytes();
        let (key_c2h, key_h2c) = derive_session_keys(&shared, &self.psk, &transcript);
        Ok(SessionCipher::new(
            self.tunnel_id,
            client_id.to_string(),
            key_c2h,
            key_h2c,
            true,
        ))
    }
}

pub struct SessionCipher {
    tunnel_id: String,
    client_id: String,
    tx_cipher: Aes256Gcm,
    rx_cipher: Aes256Gcm,
    tx_prefix: [u8; 4],
    rx_prefix: [u8; 4],
    tx_seq: u64,
    rx_seq: u64,
}

impl SessionCipher {
    pub fn new(
        tunnel_id: String,
        client_id: String,
        key_c2h: [u8; 32],
        key_h2c: [u8; 32],
        is_client: bool,
    ) -> Self {
        let (tx_key, rx_key, tx_prefix, rx_prefix) = if is_client {
            (key_c2h, key_h2c, *b"C2H\0", *b"H2C\0")
        } else {
            (key_h2c, key_c2h, *b"H2C\0", *b"C2H\0")
        };
        Self {
            tunnel_id,
            client_id,
            tx_cipher: Aes256Gcm::new(&tx_key.into()),
            rx_cipher: Aes256Gcm::new(&rx_key.into()),
            tx_prefix,
            rx_prefix,
            tx_seq: 0,
            rx_seq: 0,
        }
    }

    pub fn encrypt(&mut self, plaintext: &[u8]) -> Result<String, String> {
        self.tx_seq = self.tx_seq.checked_add(1).ok_or("sequence overflow")?;
        let seq = self.tx_seq;
        let mut nonce_bytes = [0u8; 12];
        nonce_bytes[..4].copy_from_slice(&self.tx_prefix);
        nonce_bytes[4..].copy_from_slice(&seq.to_be_bytes());
        let aad = format!("{}:{}:{}", self.tunnel_id, self.client_id, seq);
        let ct = self
            .tx_cipher
            .encrypt(
                Nonce::from_slice(&nonce_bytes),
                Payload {
                    msg: plaintext,
                    aad: aad.as_bytes(),
                },
            )
            .map_err(|_| "encrypt failed")?;
        let mut frame = Vec::with_capacity(8 + ct.len());
        frame.extend_from_slice(&seq.to_be_bytes());
        frame.extend_from_slice(&ct);
        Ok(B64.encode(frame))
    }

    pub fn decrypt(&mut self, payload_b64: &str) -> Result<Vec<u8>, String> {
        let raw = B64.decode(payload_b64).map_err(|_| "invalid base64 frame")?;
        if raw.len() < 8 + 16 {
            return Err("frame too short".to_string());
        }
        let seq = u64::from_be_bytes(raw[..8].try_into().unwrap());
        if seq <= self.rx_seq {
            return Err("replayed or out-of-order frame".to_string());
        }
        let mut nonce_bytes = [0u8; 12];
        nonce_bytes[..4].copy_from_slice(&self.rx_prefix);
        nonce_bytes[4..].copy_from_slice(&seq.to_be_bytes());
        let aad = format!("{}:{}:{}", self.tunnel_id, self.client_id, seq);
        let pt = self
            .rx_cipher
            .decrypt(
                Nonce::from_slice(&nonce_bytes),
                Payload {
                    msg: &raw[8..],
                    aad: aad.as_bytes(),
                },
            )
            .map_err(|_| "decrypt authentication failed")?;
        self.rx_seq = seq;
        Ok(pt)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn host_accept(tunnel_id: &str, client_id: &str, passphrase: &str, c2h: &HandshakeC2H) -> Result<(SessionCipher, HandshakeH2C), String> {
        let psk = derive_psk(tunnel_id, passphrase);
        let c_pub: [u8; 32] = B64.decode(&c2h.c_pub).unwrap().try_into().unwrap();
        let c_nonce: [u8; 16] = B64.decode(&c2h.c_nonce).unwrap().try_into().unwrap();
        let c_proof = B64.decode(&c2h.c_proof).unwrap();
        let expected = compute_c2h_proof(&psk, tunnel_id, &c_pub, &c_nonce);
        if !constant_time_eq(&expected, &c_proof) {
            return Err("bad client proof".into());
        }
        let h_secret = StaticSecret::random_from_rng(OsRng);
        let h_pub = PublicKey::from(&h_secret).to_bytes();
        let mut h_nonce = [0u8; 16];
        OsRng.fill_bytes(&mut h_nonce);
        let transcript = compute_transcript(tunnel_id, &c_pub, &c_nonce, &h_pub, &h_nonce);
        let h_proof = compute_h2c_proof(&psk, &transcript);
        let shared = h_secret.diffie_hellman(&PublicKey::from(c_pub)).to_bytes();
        let (k_c2h, k_h2c) = derive_session_keys(&shared, &psk, &transcript);
        Ok((
            SessionCipher::new(tunnel_id.to_string(), client_id.to_string(), k_c2h, k_h2c, false),
            HandshakeH2C {
                h_pub: B64.encode(h_pub),
                h_nonce: B64.encode(h_nonce),
                h_proof: B64.encode(h_proof),
            },
        ))
    }

    #[test]
    fn roundtrip_and_replay_protection() {
        let (ch, c2h) = ClientHandshake::start("tun-1", "my-secret-pass");
        let (mut host, h2c) = host_accept("tun-1", "cli-1", "my-secret-pass", &c2h).unwrap();
        let mut client = ch.finish("cli-1", &h2c).unwrap();

        let ct = client.encrypt(b"hello teamva").unwrap();
        assert_eq!(host.decrypt(&ct).unwrap(), b"hello teamva");
        assert!(host.decrypt(&ct).is_err(), "replay must fail");

        let reply = host.encrypt(b"pong").unwrap();
        assert_eq!(client.decrypt(&reply).unwrap(), b"pong");
    }

    #[test]
    fn wrong_passphrase_fails_authentication() {
        let (ch, c2h) = ClientHandshake::start("tun-1", "pass-a");
        assert!(host_accept("tun-1", "cli-1", "pass-b", &c2h).is_err());
        let (_host, h2c) = host_accept("tun-1", "cli-1", "pass-a", &c2h).unwrap();
        let mut tampered = h2c;
        tampered.h_proof = B64.encode([0u8; 32]);
        assert!(ch.finish("cli-1", &tampered).is_err());
    }

    #[test]
    fn pbkdf2_hmac_sha256_matches_standard_vectors() {
        fn to_hex(bytes: &[u8]) -> String {
            bytes.iter().map(|b| format!("{b:02x}")).collect()
        }
        assert_eq!(
            to_hex(&pbkdf2_hmac_sha256_32(b"password", b"salt", 1)),
            "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b"
        );
        assert_eq!(
            to_hex(&pbkdf2_hmac_sha256_32(b"password", b"salt", 2)),
            "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43"
        );
    }
}
