use crate::crypto::{ClientHandshake, Envelope, HandshakeH2C, SessionCipher, TunnelMessage};
use axum::body::Body;
use axum::extract::State;
use axum::http::{HeaderMap, HeaderName, HeaderValue, Request, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Router;
use base64::engine::general_purpose::STANDARD as B64;
use base64::Engine;
use futures_util::{SinkExt, StreamExt};
use std::collections::{BTreeMap, HashMap};
use std::net::SocketAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use tokio::sync::{mpsc, oneshot, Mutex, RwLock};
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;
use tokio_tungstenite::tungstenite::Message as WsMessage;
use tracing::{error, info, warn};

const MAX_WS_FRAME_BYTES: usize = 24 * 1024 * 1024;
const MAX_RELAY_BODY_BYTES: usize = 12 * 1024 * 1024;
const HANDSHAKE_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(15);
const READ_IDLE_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(90);

#[derive(Clone)]
struct ProxyState {
    tx_plain: Arc<RwLock<Option<mpsc::Sender<TunnelMessage>>>>,
    pending_http: Arc<Mutex<HashMap<String, oneshot::Sender<TunnelMessage>>>>,
    pending_sse: Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>>,
    next_id: Arc<AtomicU64>,
}

pub async fn run_client_proxy(
    relay_url: String,
    tunnel_id: String,
    passphrase: String,
    listen: SocketAddr,
) -> Result<(), String> {
    let state = ProxyState {
        tx_plain: Arc::new(RwLock::new(None)),
        pending_http: Arc::new(Mutex::new(HashMap::new())),
        pending_sse: Arc::new(Mutex::new(HashMap::new())),
        next_id: Arc::new(AtomicU64::new(1)),
    };

    // Background reconnect loop with exponential backoff so transient network
    // drops, laptop sleep/wake, or relay restarts recover automatically.
    let bg_state = state.clone();
    tokio::spawn(async move {
        let mut backoff = std::time::Duration::from_secs(1);
        loop {
            match run_tunnel_session(&relay_url, &tunnel_id, &passphrase, &bg_state).await {
                Ok(()) => {
                    warn!("E2E relay session ended; reconnecting");
                    backoff = std::time::Duration::from_secs(1);
                }
                Err(err) => {
                    warn!(error = %err, delay_sec = backoff.as_secs(), "E2E relay connection failed; retrying");
                }
            }
            // Clear active sender and fail in-flight requests cleanly on drop.
            *bg_state.tx_plain.write().await = None;
            {
                let mut http_map = bg_state.pending_http.lock().await;
                http_map.clear();
            }
            {
                let mut sse_map = bg_state.pending_sse.lock().await;
                for (_, tx) in sse_map.drain() {
                    let _ = tx.try_send(Err("E2E relay disconnected".into()));
                }
            }
            tokio::time::sleep(backoff).await;
            if backoff < std::time::Duration::from_secs(15) {
                backoff = (backoff * 2).min(std::time::Duration::from_secs(15));
            }
        }
    });

    let app = Router::new().fallback(proxy_handler).with_state(state);
    let listener = tokio::net::TcpListener::bind(listen)
        .await
        .map_err(|e| format!("bind {listen}: {e}"))?;
    info!(url = %format!("http://{listen}"), "local E2E proxy ready — open this URL in your browser or Teamva app");
    axum::serve(listener, app)
        .with_graceful_shutdown(async {
            let _ = tokio::signal::ctrl_c().await;
        })
        .await
        .map_err(|e| format!("local proxy error: {e}"))
}

async fn run_tunnel_session(
    relay_url: &str,
    tunnel_id: &str,
    passphrase: &str,
    state: &ProxyState,
) -> Result<(), String> {
    let ws_url = build_client_ws_url(relay_url, tunnel_id);
    info!(url = %ws_url, "connecting to E2E relay");
    let mut ws_config = WebSocketConfig::default();
    ws_config.max_message_size = Some(MAX_WS_FRAME_BYTES);
    ws_config.max_frame_size = Some(MAX_WS_FRAME_BYTES);
    let (ws_stream, _) = tokio::time::timeout(
        HANDSHAKE_TIMEOUT,
        tokio_tungstenite::connect_async_with_config(&ws_url, Some(ws_config), false),
    )
    .await
    .map_err(|_| "connect relay timed out".to_string())?
    .map_err(|e| format!("connect relay failed: {e}"))?;
    let (mut ws_tx, mut ws_rx) = ws_stream.split();

    // 1. Wait for hello with assigned client_id.
    let hello_deadline = tokio::time::Instant::now() + HANDSHAKE_TIMEOUT;
    let client_id = loop {
        match tokio::time::timeout_at(hello_deadline, ws_rx.next()).await {
            Err(_) => return Err("timed out waiting for relay hello".into()),
            Ok(Some(Ok(WsMessage::Text(txt)))) => {
                if let Ok(env) = serde_json::from_str::<Envelope>(&txt) {
                    if env.kind == "hello" && !env.client_id.is_empty() {
                        break env.client_id;
                    }
                }
            }
            Ok(Some(Ok(_))) => continue,
            Ok(_) => return Err("relay closed before hello".into()),
        }
    };

    // 2. X25519 + PSK mutual authentication handshake.
    let (handshake, c2h) = ClientHandshake::start(tunnel_id, passphrase);
    let c2h_env = Envelope {
        kind: "handshake_c2h".into(),
        client_id: client_id.clone(),
        payload: serde_json::to_string(&c2h).unwrap(),
    };
    tokio::time::timeout(
        HANDSHAKE_TIMEOUT,
        ws_tx.send(WsMessage::Text(serde_json::to_string(&c2h_env).unwrap().into())),
    )
    .await
    .map_err(|_| "send handshake timed out".to_string())?
    .map_err(|e| format!("send handshake failed: {e}"))?;

    let hs_deadline = tokio::time::Instant::now() + HANDSHAKE_TIMEOUT;
    let cipher: SessionCipher = loop {
        match tokio::time::timeout_at(hs_deadline, ws_rx.next()).await {
            Err(_) => return Err("timed out waiting for host handshake".into()),
            Ok(Some(Ok(WsMessage::Text(txt)))) => {
                if let Ok(env) = serde_json::from_str::<Envelope>(&txt) {
                    if env.kind == "error" {
                        return Err(format!("host rejected handshake: {}", env.payload));
                    }
                    if env.kind == "handshake_h2c" {
                        let h2c: HandshakeH2C = serde_json::from_str(&env.payload)
                            .map_err(|e| format!("invalid handshake_h2c: {e}"))?;
                        break handshake.finish(&client_id, &h2c)?;
                    }
                }
            }
            Ok(Some(Ok(_))) => continue,
            Ok(_) => return Err("relay closed during handshake".into()),
        }
    };
    info!(client_id = %client_id, "E2E handshake verified with host");

    let (tx_plain, mut rx_plain) = mpsc::channel::<TunnelMessage>(256);
    let session_tx_plain = tx_plain.clone();
    *state.tx_plain.write().await = Some(tx_plain);

    let cipher = Arc::new(Mutex::new(cipher));
    let cipher_tx = cipher.clone();
    let cid_tx = client_id.clone();

    let mut writer = tokio::spawn(async move {
        let mut ping_interval = tokio::time::interval(std::time::Duration::from_secs(25));
        loop {
            tokio::select! {
                _ = ping_interval.tick() => {
                    let ping = Envelope { kind: "ping".into(), client_id: cid_tx.clone(), payload: String::new() };
                    if ws_tx.send(WsMessage::Text(serde_json::to_string(&ping).unwrap().into())).await.is_err() {
                        break;
                    }
                }
                maybe_msg = rx_plain.recv() => {
                    let Some(msg) = maybe_msg else { break; };
                    let Ok(plain) = serde_json::to_vec(&msg) else { continue; };
                    let encrypted = {
                        let mut guard = cipher_tx.lock().await;
                        guard.encrypt(&plain)
                    };
                    if let Ok(payload) = encrypted {
                        let env = Envelope {
                            kind: "cipher".into(),
                            client_id: cid_tx.clone(),
                            payload,
                        };
                        if ws_tx.send(WsMessage::Text(serde_json::to_string(&env).unwrap().into())).await.is_err() {
                            break;
                        }
                    }
                }
            }
        }
    });

    let mut writer_finished = false;
    let mut session_err: Option<String> = None;
    loop {
        let frame_opt = tokio::select! {
            _ = &mut writer => {
                writer_finished = true;
                warn!("E2E relay writer task exited; reconnecting");
                break;
            }
            res = tokio::time::timeout(READ_IDLE_TIMEOUT, ws_rx.next()) => {
                match res {
                    Ok(frame_opt) => frame_opt,
                    Err(_) => {
                        warn!("E2E relay read idle timeout; reconnecting");
                        session_err = Some("relay read idle timeout".into());
                        break;
                    }
                }
            }
        };
        let Some(Ok(frame)) = frame_opt else {
            break;
        };
        match frame {
            WsMessage::Text(txt) => {
                if let Ok(env) = serde_json::from_str::<Envelope>(&txt) {
                    if env.kind == "error" {
                        warn!(error = %env.payload, "host reported session error; reconnecting");
                        session_err = Some(format!("host session error: {}", env.payload));
                        break;
                    }
                    if env.kind != "cipher" {
                        continue;
                    }
                    let pt = {
                        let mut guard = cipher.lock().await;
                        guard.decrypt(&env.payload)
                    };
                    let Ok(bytes) = pt else {
                        error!("failed to decrypt host frame");
                        break;
                    };
                    let Ok(msg) = serde_json::from_slice::<TunnelMessage>(&bytes) else {
                        continue;
                    };
                    match msg.op.as_str() {
                        "http_res" => {
                            if let Some(tx) = state.pending_http.lock().await.remove(&msg.id) {
                                let _ = tx.send(msg);
                            }
                        }
                        "sse_chunk" => {
                            let tx = state.pending_sse.lock().await.get(&msg.id).cloned();
                            if let Some(tx) = tx {
                                match tx.try_send(Ok(msg.data)) {
                                    Ok(()) => {}
                                    Err(mpsc::error::TrySendError::Full(_)) => {
                                        warn!(id = %msg.id, "closing slow SSE stream to prevent head-of-line blocking");
                                        cleanup_and_notify_sse_close(
                                            &state.pending_sse,
                                            &session_tx_plain,
                                            msg.id,
                                        )
                                        .await;
                                    }
                                    Err(mpsc::error::TrySendError::Closed(_)) => {
                                        cleanup_and_notify_sse_close(
                                            &state.pending_sse,
                                            &session_tx_plain,
                                            msg.id,
                                        )
                                        .await;
                                    }
                                }
                            }
                        }
                        "sse_close" => {
                            if let Some(tx) = state.pending_sse.lock().await.remove(&msg.id) {
                                if !msg.error.is_empty() {
                                    let _ = tx.try_send(Err(msg.error));
                                }
                            }
                        }
                        _ => {}
                    }
                }
            }
            WsMessage::Close(_) => break,
            _ => {}
        }
    }

    if !writer_finished {
        writer.abort();
    }
    if let Some(err) = session_err {
        return Err(err);
    }
    Ok(())
}

async fn proxy_handler(State(state): State<ProxyState>, req: Request<Body>) -> Response {
    let Some(tx_plain) = state.tx_plain.read().await.clone() else {
        return (StatusCode::SERVICE_UNAVAILABLE, "E2E relay is reconnecting").into_response();
    };
    let method = req.method().as_str().to_string();
    let path = req
        .uri()
        .path_and_query()
        .map(|pq| pq.as_str().to_string())
        .unwrap_or_else(|| "/".to_string());
    let is_sse = req
        .headers()
        .get(axum::http::header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.contains("text/event-stream"))
        .unwrap_or(false);

    let mut headers = BTreeMap::new();
    for (k, v) in req.headers() {
        if k.as_str().eq_ignore_ascii_case("host") {
            continue;
        }
        if let Ok(val) = v.to_str() {
            headers.insert(k.as_str().to_string(), val.to_string());
        }
    }

    let id = format!("req_{}", state.next_id.fetch_add(1, Ordering::Relaxed));

    if is_sse {
        let (sse_tx, sse_rx) = mpsc::channel::<Result<String, String>>(128);
        state.pending_sse.lock().await.insert(id.clone(), sse_tx);
        let open = TunnelMessage {
            op: "sse_open".into(),
            id: id.clone(),
            method,
            path,
            status: None,
            headers,
            set_cookies: Vec::new(),
            body_b64: String::new(),
            data: String::new(),
            error: String::new(),
        };
        if tx_plain.send(open).await.is_err() {
            state.pending_sse.lock().await.remove(&id);
            return (StatusCode::BAD_GATEWAY, "E2E tunnel disconnected").into_response();
        }
        let guard = SseStreamGuard::new(sse_rx, id, state.pending_sse.clone(), tx_plain);
        let stream = async_stream_body(guard);
        let mut resp = Response::new(stream);
        resp.headers_mut().insert(
            axum::http::header::CONTENT_TYPE,
            HeaderValue::from_static("text/event-stream"),
        );
        resp.headers_mut().insert(
            axum::http::header::CACHE_CONTROL,
            HeaderValue::from_static("no-cache"),
        );
        return resp;
    }

    let body_bytes = match axum::body::to_bytes(req.into_body(), MAX_RELAY_BODY_BYTES).await {
        Ok(b) => b,
        Err(_) => return (StatusCode::PAYLOAD_TOO_LARGE, "request too large").into_response(),
    };

    let (tx, rx) = oneshot::channel();
    state.pending_http.lock().await.insert(id.clone(), tx);

    let msg = TunnelMessage {
        op: "http_req".into(),
        id: id.clone(),
        method,
        path,
        status: None,
        headers,
        set_cookies: Vec::new(),
        body_b64: B64.encode(&body_bytes),
        data: String::new(),
        error: String::new(),
    };
    if tx_plain.send(msg).await.is_err() {
        state.pending_http.lock().await.remove(&id);
        return (StatusCode::BAD_GATEWAY, "E2E tunnel disconnected").into_response();
    }

    match tokio::time::timeout(std::time::Duration::from_secs(120), rx).await {
        Ok(Ok(res)) => {
            let status = StatusCode::from_u16(res.status.unwrap_or(200)).unwrap_or(StatusCode::OK);
            let body = B64.decode(&res.body_b64).unwrap_or_default();
            let mut out_headers = HeaderMap::new();
            for (k, v) in res.headers {
                if k.eq_ignore_ascii_case("transfer-encoding")
                    || k.eq_ignore_ascii_case("content-length")
                    || k.eq_ignore_ascii_case("set-cookie")
                {
                    continue;
                }
                if let (Ok(name), Ok(val)) = (HeaderName::from_bytes(k.as_bytes()), HeaderValue::from_str(&v)) {
                    out_headers.insert(name, val);
                }
            }
            for cookie in res.set_cookies {
                if let Ok(val) = HeaderValue::from_str(&cookie) {
                    out_headers.append(axum::http::header::SET_COOKIE, val);
                }
            }
            (status, out_headers, body).into_response()
        }
        _ => {
            state.pending_http.lock().await.remove(&id);
            (StatusCode::GATEWAY_TIMEOUT, "E2E host timed out").into_response()
        }
    }
}

fn make_sse_close_message(id: String) -> TunnelMessage {
    TunnelMessage {
        op: "sse_close".into(),
        id,
        method: String::new(),
        path: String::new(),
        status: None,
        headers: BTreeMap::new(),
        set_cookies: Vec::new(),
        body_b64: String::new(),
        data: String::new(),
        error: String::new(),
    }
}

async fn cleanup_and_notify_sse_close(
    pending_sse: &Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>>,
    tx_plain: &mpsc::Sender<TunnelMessage>,
    id: String,
) {
    if pending_sse.lock().await.remove(&id).is_some() {
        let _ = tx_plain.try_send(make_sse_close_message(id));
    }
}

struct SseStreamGuard {
    rx: mpsc::Receiver<Result<String, String>>,
    id: String,
    pending_sse: Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>>,
    tx_plain: mpsc::Sender<TunnelMessage>,
}

impl SseStreamGuard {
    fn new(
        rx: mpsc::Receiver<Result<String, String>>,
        id: String,
        pending_sse: Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>>,
        tx_plain: mpsc::Sender<TunnelMessage>,
    ) -> Self {
        Self {
            rx,
            id,
            pending_sse,
            tx_plain,
        }
    }
}

impl Drop for SseStreamGuard {
    fn drop(&mut self) {
        self.rx.close();
        let id = std::mem::take(&mut self.id);
        if id.is_empty() {
            return;
        }
        let pending_sse = self.pending_sse.clone();
        let tx_plain = self.tx_plain.clone();
        if let Ok(handle) = tokio::runtime::Handle::try_current() {
            handle.spawn(async move {
                cleanup_and_notify_sse_close(&pending_sse, &tx_plain, id).await;
            });
        } else if let Ok(mut map) = pending_sse.try_lock() {
            if map.remove(&id).is_some() {
                let _ = tx_plain.try_send(make_sse_close_message(id));
            }
        }
    }
}

fn async_stream_body(guard: SseStreamGuard) -> Body {
    let stream = futures_util::stream::unfold(guard, |mut guard| async move {
        guard.rx.recv().await.map(|item| {
            let chunk: Result<Vec<u8>, std::io::Error> = match item {
                Ok(s) => Ok(s.into_bytes()),
                Err(e) => Err(std::io::Error::other(e)),
            };
            (chunk, guard)
        })
    });
    Body::from_stream(stream)
}

fn percent_encode_query_component(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for &b in input.as_bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(b as char);
        } else {
            use std::fmt::Write;
            let _ = write!(&mut out, "%{b:02X}");
        }
    }
    out
}

fn build_client_ws_url(base: &str, tunnel: &str) -> String {
    let trimmed = base.trim_end_matches('/');
    let ws_base = if let Some(rest) = trimmed.strip_prefix("https://") {
        format!("wss://{rest}")
    } else if let Some(rest) = trimmed.strip_prefix("http://") {
        format!("ws://{rest}")
    } else {
        trimmed.to_string()
    };
    let encoded_tunnel = percent_encode_query_component(tunnel);
    format!("{ws_base}/ws/client?tunnel={encoded_tunnel}")
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::body::HttpBody;

    #[test]
    fn build_client_ws_url_percent_encodes_tunnel_parameter() {
        assert_eq!(
            build_client_ws_url("https://relay.example.com/", "my-tunnel_01"),
            "wss://relay.example.com/ws/client?tunnel=my-tunnel_01"
        );
        assert_eq!(
            build_client_ws_url("http://127.0.0.1:8443", "tun&inject=1?x=2#frag %25"),
            "ws://127.0.0.1:8443/ws/client?tunnel=tun%26inject%3D1%3Fx%3D2%23frag%20%2525"
        );
    }

    #[tokio::test]
    async fn dropping_sse_body_removes_pending_entry_and_emits_sse_close() {
        let pending_sse: Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>> =
            Arc::new(Mutex::new(HashMap::new()));
        let (tx_plain, mut rx_plain) = mpsc::channel::<TunnelMessage>(16);
        let (sse_tx, sse_rx) = mpsc::channel::<Result<String, String>>(16);
        pending_sse.lock().await.insert("req_7".into(), sse_tx.clone());

        let body = async_stream_body(SseStreamGuard::new(
            sse_rx,
            "req_7".into(),
            pending_sse.clone(),
            tx_plain,
        ));

        sse_tx.send(Ok("data: hello\n\n".into())).await.unwrap();
        let mut pinned = Box::pin(body);
        let frame = std::future::poll_fn(|cx| pinned.as_mut().poll_frame(cx))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(frame.into_data().unwrap().as_ref(), b"data: hello\n\n");

        // Simulate browser tab closing by dropping the Axum response body.
        drop(pinned);

        let close_msg = tokio::time::timeout(std::time::Duration::from_secs(2), rx_plain.recv())
            .await
            .expect("expected sse_close TunnelMessage on drop")
            .expect("tx_plain closed unexpectedly");
        assert_eq!(close_msg.op, "sse_close");
        assert_eq!(close_msg.id, "req_7");
        assert!(!pending_sse.lock().await.contains_key("req_7"));
    }

    #[tokio::test]
    async fn host_initiated_sse_close_does_not_emit_duplicate_sse_close_on_drop() {
        let pending_sse: Arc<Mutex<HashMap<String, mpsc::Sender<Result<String, String>>>>> =
            Arc::new(Mutex::new(HashMap::new()));
        let (tx_plain, mut rx_plain) = mpsc::channel::<TunnelMessage>(16);
        let (sse_tx, sse_rx) = mpsc::channel::<Result<String, String>>(16);
        pending_sse.lock().await.insert("req_8".into(), sse_tx);

        let body = async_stream_body(SseStreamGuard::new(
            sse_rx,
            "req_8".into(),
            pending_sse.clone(),
            tx_plain,
        ));

        // Simulate host sending sse_close first (removing req_8 from pending_sse).
        let _ = pending_sse.lock().await.remove("req_8");
        drop(body);
        tokio::task::yield_now().await;

        assert!(rx_plain.try_recv().is_err(), "unexpected duplicate sse_close sent");
    }

    #[tokio::test]
    async fn sse_chunk_failure_in_encrypted_session_sends_encrypted_sse_close_to_host() {
        use crate::crypto::{derive_psk, HandshakeC2H};
        use hmac::{Hmac, Mac};
        use rand::rngs::OsRng;
        use rand::RngCore;
        use sha2::{Digest, Sha256};
        use x25519_dalek::{PublicKey, StaticSecret};

        let relay_state = crate::server::RelayState::new(None, None);
        let relay_app = crate::server::build_router(relay_state);
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        tokio::spawn(async move {
            let _ = axum::serve(listener, relay_app).await;
        });

        let tunnel_id = "tun_sse_e2e";
        let passphrase = "e2e-passphrase-secret";
        let (mut host_ws, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/host?tunnel={tunnel_id}"))
                .await
                .unwrap();

        let proxy_state = ProxyState {
            tx_plain: Arc::new(RwLock::new(None)),
            pending_http: Arc::new(Mutex::new(HashMap::new())),
            pending_sse: Arc::new(Mutex::new(HashMap::new())),
            next_id: Arc::new(AtomicU64::new(1)),
        };
        let session_state = proxy_state.clone();
        let relay_url = format!("http://{addr}");
        let session_task = tokio::spawn(async move {
            let _ = run_tunnel_session(&relay_url, tunnel_id, passphrase, &session_state).await;
        });

        // Complete E2E handshake on the simulated Host side.
        let WsMessage::Text(c2h_txt) = host_ws.next().await.unwrap().unwrap() else {
            panic!("expected handshake_c2h");
        };
        let c2h_env: Envelope = serde_json::from_str(&c2h_txt).unwrap();
        assert_eq!(c2h_env.kind, "handshake_c2h");
        let c2h: HandshakeC2H = serde_json::from_str(&c2h_env.payload).unwrap();

        let psk = derive_psk(tunnel_id, passphrase);
        let c_pub: [u8; 32] = B64.decode(&c2h.c_pub).unwrap().try_into().unwrap();
        let c_nonce: [u8; 16] = B64.decode(&c2h.c_nonce).unwrap().try_into().unwrap();
        let h_secret = StaticSecret::random_from_rng(OsRng);
        let h_pub = PublicKey::from(&h_secret).to_bytes();
        let mut h_nonce = [0u8; 16];
        OsRng.fill_bytes(&mut h_nonce);

        let mut th = Sha256::new();
        th.update(b"teamva-e2e-v1");
        th.update(tunnel_id.as_bytes());
        th.update(c_pub);
        th.update(c_nonce);
        th.update(h_pub);
        th.update(h_nonce);
        let transcript: [u8; 32] = th.finalize().into();

        let mut mac = <Hmac<Sha256> as Mac>::new_from_slice(&psk).unwrap();
        mac.update(b"h2c");
        mac.update(&transcript);
        let h_proof: [u8; 32] = mac.finalize().into_bytes().into();

        let shared = h_secret.diffie_hellman(&PublicKey::from(c_pub)).to_bytes();
        let mut ikm = [0u8; 64];
        ikm[..32].copy_from_slice(&shared);
        ikm[32..].copy_from_slice(&psk);
        let hk = hkdf::Hkdf::<Sha256>::new(Some(&transcript), &ikm);
        let mut okm = [0u8; 64];
        hk.expand(b"teamva-e2e-v1-keys", &mut okm).unwrap();
        let mut k_c2h = [0u8; 32];
        let mut k_h2c = [0u8; 32];
        k_c2h.copy_from_slice(&okm[..32]);
        k_h2c.copy_from_slice(&okm[32..]);
        let mut host_cipher = SessionCipher::new(
            tunnel_id.to_string(),
            c2h_env.client_id.clone(),
            k_c2h,
            k_h2c,
            false,
        );

        let h2c_env = Envelope {
            kind: "handshake_h2c".into(),
            client_id: c2h_env.client_id.clone(),
            payload: serde_json::to_string(&HandshakeH2C {
                h_pub: B64.encode(h_pub),
                h_nonce: B64.encode(h_nonce),
                h_proof: B64.encode(h_proof),
            })
            .unwrap(),
        };
        host_ws
            .send(WsMessage::Text(serde_json::to_string(&h2c_env).unwrap().into()))
            .await
            .unwrap();

        // Wait until client session installs tx_plain.
        for _ in 0..50 {
            if proxy_state.tx_plain.read().await.is_some() {
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }

        // Insert a closed receiver entry in pending_sse, then send an encrypted sse_chunk from Host.
        let (dead_tx, dead_rx) = mpsc::channel::<Result<String, String>>(1);
        drop(dead_rx);
        proxy_state
            .pending_sse
            .lock()
            .await
            .insert("req_dead".into(), dead_tx);

        let chunk_plain = serde_json::to_vec(&TunnelMessage {
            op: "sse_chunk".into(),
            id: "req_dead".into(),
            method: String::new(),
            path: String::new(),
            status: None,
            headers: BTreeMap::new(),
            set_cookies: Vec::new(),
            body_b64: String::new(),
            data: "data: ping\n\n".into(),
            error: String::new(),
        })
        .unwrap();
        let ct = host_cipher.encrypt(&chunk_plain).unwrap();
        let chunk_env = Envelope {
            kind: "cipher".into(),
            client_id: c2h_env.client_id.clone(),
            payload: ct,
        };
        host_ws
            .send(WsMessage::Text(serde_json::to_string(&chunk_env).unwrap().into()))
            .await
            .unwrap();

        // Host must receive an encrypted sse_close for req_dead!
        let reply = tokio::time::timeout(std::time::Duration::from_secs(2), host_ws.next())
            .await
            .expect("host did not receive encrypted sse_close")
            .unwrap()
            .unwrap();
        let WsMessage::Text(reply_txt) = reply else {
            panic!("expected cipher text");
        };
        let reply_env: Envelope = serde_json::from_str(&reply_txt).unwrap();
        assert_eq!(reply_env.kind, "cipher");
        let decrypted = host_cipher.decrypt(&reply_env.payload).unwrap();
        let close_msg: TunnelMessage = serde_json::from_slice(&decrypted).unwrap();
        assert_eq!(close_msg.op, "sse_close");
        assert_eq!(close_msg.id, "req_dead");
        assert!(!proxy_state.pending_sse.lock().await.contains_key("req_dead"));

        session_task.abort();
    }
}
