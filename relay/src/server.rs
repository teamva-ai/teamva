use crate::crypto::Envelope;
use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Response};
use axum::routing::get;
use axum::Router;
use futures_util::{SinkExt, StreamExt};
use rand::RngCore;
use serde::Deserialize;
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::net::SocketAddr;
use std::path::{Component, Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::Duration;
use tokio::sync::{mpsc, RwLock};
use tracing::{info, warn};

const CHANNEL_CAPACITY: usize = 1024;
const MAX_WS_FRAME_BYTES: usize = 24 * 1024 * 1024;
const DEFAULT_SEND_TIMEOUT: Duration = Duration::from_secs(5);
const DEFAULT_CLIENT_SEND_TIMEOUT: Duration = Duration::from_millis(100);
const DEFAULT_HOST_IDLE_TIMEOUT: Duration = Duration::from_secs(90);

#[derive(Clone)]
pub struct RelayState {
    host_token: Option<String>,
    web_dir: Option<PathBuf>,
    tunnels: Arc<RwLock<HashMap<String, TunnelEntry>>>,
    next_conn_id: Arc<AtomicU64>,
    send_timeout: Duration,
    host_idle_timeout: Duration,
}

struct TunnelEntry {
    conn_id: u64,
    host_tx: mpsc::Sender<String>,
    clients: HashMap<String, mpsc::Sender<String>>,
}

#[derive(Deserialize)]
struct TunnelQuery {
    tunnel: String,
}

impl RelayState {
    pub fn new(host_token: Option<String>, web_dir: Option<PathBuf>) -> Self {
        Self {
            host_token: host_token.filter(|s| !s.trim().is_empty()),
            web_dir,
            tunnels: Arc::new(RwLock::new(HashMap::new())),
            next_conn_id: Arc::new(AtomicU64::new(1)),
            send_timeout: DEFAULT_SEND_TIMEOUT,
            host_idle_timeout: DEFAULT_HOST_IDLE_TIMEOUT,
        }
    }
}

pub fn build_router(state: RelayState) -> Router {
    Router::new()
        .route("/healthz", get(healthz))
        .route("/ws/host", get(ws_host))
        .route("/ws/client", get(ws_client))
        .fallback(get(serve_frontend))
        .with_state(state)
}

pub async fn run_server(
    listen: SocketAddr,
    host_token: Option<String>,
    web_dir: Option<PathBuf>,
) -> Result<(), String> {
    let state = RelayState::new(host_token, web_dir);
    let app = build_router(state);
    let listener = tokio::net::TcpListener::bind(listen)
        .await
        .map_err(|e| format!("bind {listen}: {e}"))?;
    info!(addr = %listen, "teamva-relay blind E2E server listening");
    axum::serve(listener, app)
        .with_graceful_shutdown(shutdown_signal())
        .await
        .map_err(|e| format!("serve error: {e}"))
}

async fn shutdown_signal() {
    let _ = tokio::signal::ctrl_c().await;
}

async fn healthz() -> &'static str {
    "ok"
}

async fn serve_frontend(
    uri: axum::http::Uri,
    State(state): State<RelayState>,
) -> Response {
    let Some(root) = &state.web_dir else {
        return Html(include_str!("portal.html")).into_response();
    };
    let req_path = uri.path().trim_start_matches('/');
    if req_path.is_empty() {
        let target = match uri.query() {
            Some(q) if !q.is_empty() => format!("/relay?{q}"),
            _ => "/relay".to_string(),
        };
        return axum::response::Redirect::temporary(&target).into_response();
    }
    if let Some(safe) = safe_join(root, req_path) {
        if let (Ok(canon_root), Ok(canon_target)) = (
            tokio::fs::canonicalize(root).await,
            tokio::fs::canonicalize(&safe).await,
        ) {
            if canon_target.starts_with(&canon_root) {
                if let Ok(meta) = tokio::fs::metadata(&canon_target).await {
                    if meta.is_file() {
                        if let Ok(bytes) = tokio::fs::read(&canon_target).await {
                            let mime = guess_mime(&canon_target);
                            let cache_control = if req_path.starts_with("assets/") {
                                "public, max-age=31536000, immutable"
                            } else {
                                "no-cache"
                            };
                            return (
                                [
                                    (axum::http::header::CONTENT_TYPE, mime),
                                    (axum::http::header::CACHE_CONTROL, cache_control),
                                ],
                                bytes,
                            )
                                .into_response();
                        }
                    }
                }
            }
        }
    }
    if is_non_spa_missing_path(req_path) {
        return (StatusCode::NOT_FOUND, "not found").into_response();
    }
    // SPA fallback to index.html for client-side routes like /relay and /workbench.
    let index = root.join("index.html");
    match tokio::fs::read(&index).await {
        Ok(bytes) => (
            [
                (axum::http::header::CONTENT_TYPE, "text/html; charset=utf-8"),
                (axum::http::header::CACHE_CONTROL, "no-cache"),
            ],
            bytes,
        )
            .into_response(),
        Err(_) => Html(include_str!("portal.html")).into_response(),
    }
}

fn is_non_spa_missing_path(req_path: &str) -> bool {
    if req_path == "assets"
        || req_path.starts_with("assets/")
        || req_path == "downloads"
        || req_path.starts_with("downloads/")
        || req_path == "v1"
        || req_path.starts_with("v1/")
    {
        return true;
    }
    Path::new(req_path).extension().is_some()
}

fn safe_join(root: &Path, rel: &str) -> Option<PathBuf> {
    let mut out = root.to_path_buf();
    for comp in Path::new(rel).components() {
        match comp {
            Component::Normal(seg) => out.push(seg),
            Component::CurDir => {}
            _ => return None,
        }
    }
    Some(out)
}

fn guess_mime(path: &Path) -> &'static str {
    match path.extension().and_then(|e| e.to_str()).unwrap_or("") {
        "html" => "text/html; charset=utf-8",
        "js" | "mjs" => "application/javascript; charset=utf-8",
        "css" => "text/css; charset=utf-8",
        "json" => "application/json; charset=utf-8",
        "svg" => "image/svg+xml",
        "png" => "image/png",
        "ico" => "image/x-icon",
        "wasm" => "application/wasm",
        "woff2" => "font/woff2",
        _ => "application/octet-stream",
    }
}

fn valid_tunnel_id(id: &str) -> bool {
    let len = id.len();
    (4..=64).contains(&len)
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

fn constant_time_token_eq(provided: &str, expected: &str) -> bool {
    let provided_digest = Sha256::digest(provided.as_bytes());
    let expected_digest = Sha256::digest(expected.as_bytes());
    let mut diff = 0u8;
    for (a, b) in provided_digest.iter().zip(expected_digest.iter()) {
        diff |= a ^ b;
    }
    let len_diff = provided.len() ^ expected.len();
    (diff == 0) & (len_diff == 0)
}

async fn ws_host(
    ws: WebSocketUpgrade,
    Query(q): Query<TunnelQuery>,
    headers: HeaderMap,
    State(state): State<RelayState>,
) -> Response {
    if !valid_tunnel_id(&q.tunnel) {
        return (StatusCode::BAD_REQUEST, "invalid tunnel id").into_response();
    }
    if let Some(expected) = &state.host_token {
        let provided = headers
            .get(axum::http::header::AUTHORIZATION)
            .and_then(|v| v.to_str().ok())
            .and_then(|s| s.strip_prefix("Bearer "));
        let authorized = match provided {
            Some(token) => constant_time_token_eq(token, expected),
            None => {
                let _ = constant_time_token_eq("", expected);
                false
            }
        };
        if !authorized {
            return (StatusCode::UNAUTHORIZED, "unauthorized host token").into_response();
        }
    }
    ws.max_message_size(MAX_WS_FRAME_BYTES)
        .max_frame_size(MAX_WS_FRAME_BYTES)
        .on_upgrade(move |socket| handle_host(socket, q.tunnel, state))
}

async fn ws_client(
    ws: WebSocketUpgrade,
    Query(q): Query<TunnelQuery>,
    State(state): State<RelayState>,
) -> Response {
    if !valid_tunnel_id(&q.tunnel) {
        return (StatusCode::BAD_REQUEST, "invalid tunnel id").into_response();
    }
    {
        let tunnels = state.tunnels.read().await;
        if !tunnels.contains_key(&q.tunnel) {
            return (StatusCode::SERVICE_UNAVAILABLE, "host offline").into_response();
        }
    }
    ws.max_message_size(MAX_WS_FRAME_BYTES)
        .max_frame_size(MAX_WS_FRAME_BYTES)
        .on_upgrade(move |socket| handle_client(socket, q.tunnel, state))
}

async fn handle_host(socket: WebSocket, tunnel_id: String, state: RelayState) {
    let (mut ws_tx, mut ws_rx) = socket.split();
    let (host_tx, mut host_rx) = mpsc::channel::<String>(CHANNEL_CAPACITY);
    let my_conn_id = state.next_conn_id.fetch_add(1, Ordering::Relaxed);

    let replaced = {
        let mut tunnels = state.tunnels.write().await;
        tunnels.insert(
            tunnel_id.clone(),
            TunnelEntry {
                conn_id: my_conn_id,
                host_tx,
                clients: HashMap::new(),
            },
        )
    };
    if let Some(mut old_entry) = replaced {
        old_entry.clients.clear();
        drop(old_entry);
    }
    info!(tunnel = %tunnel_id, conn_id = my_conn_id, "host registered");

    let mut writer = tokio::spawn(async move {
        while let Some(msg) = host_rx.recv().await {
            if ws_tx.send(Message::Text(msg.into())).await.is_err() {
                break;
            }
        }
    });

    let mut writer_finished = false;
    loop {
        let maybe_frame = tokio::select! {
            _ = &mut writer => {
                writer_finished = true;
                warn!(
                    tunnel = %tunnel_id,
                    conn_id = my_conn_id,
                    "host writer task exited; cleaning up tunnel"
                );
                break;
            }
            res = tokio::time::timeout(state.host_idle_timeout, ws_rx.next()) => {
                match res {
                    Ok(frame) => frame,
                    Err(_) => {
                        warn!(
                            tunnel = %tunnel_id,
                            conn_id = my_conn_id,
                            "host connection timed out waiting for activity"
                        );
                        break;
                    }
                }
            }
        };
        let Some(Ok(frame)) = maybe_frame else {
            break;
        };
        match frame {
            Message::Text(text) => {
                if let Ok(env) = serde_json::from_str::<Envelope>(&text) {
                    if env.kind == "ping" {
                        let pong = serde_json::to_string(&Envelope {
                            kind: "pong".into(),
                            client_id: String::new(),
                            payload: String::new(),
                        })
                        .unwrap_or_default();
                        let active_host_tx = {
                            let tunnels = state.tunnels.read().await;
                            tunnels
                                .get(&tunnel_id)
                                .filter(|e| e.conn_id == my_conn_id)
                                .map(|e| e.host_tx.clone())
                        };
                        if let Some(tx) = active_host_tx {
                            let _ = tx.try_send(pong);
                        } else {
                            break;
                        }
                        continue;
                    }
                    if env.client_id.is_empty() {
                        continue;
                    }
                    let target = {
                        let tunnels = state.tunnels.read().await;
                        match tunnels.get(&tunnel_id) {
                            Some(e) if e.conn_id == my_conn_id => {
                                e.clients.get(&env.client_id).cloned()
                            }
                            Some(_) | None => break,
                        }
                    };
                    if let Some(client_tx) = target {
                        let out_text = text.to_string();
                        let client_timeout = state.send_timeout.min(DEFAULT_CLIENT_SEND_TIMEOUT);
                        let send_failed =
                            match tokio::time::timeout(client_timeout, client_tx.send(out_text))
                                .await
                            {
                                Ok(Ok(())) => false,
                                Ok(Err(_)) | Err(_) => true,
                            };
                        drop(client_tx);
                        if send_failed {
                            warn!(
                                tunnel = %tunnel_id,
                                client = %env.client_id,
                                "evicting stalled or closed client from tunnel"
                            );
                            let mut tunnels = state.tunnels.write().await;
                            if let Some(entry) = tunnels
                                .get_mut(&tunnel_id)
                                .filter(|e| e.conn_id == my_conn_id)
                            {
                                entry.clients.remove(&env.client_id);
                            }
                        }
                    }
                }
            }
            Message::Close(_) => break,
            _ => {}
        }
    }

    if !writer_finished {
        writer.abort();
    }
    let removed = {
        let mut tunnels = state.tunnels.write().await;
        if tunnels
            .get(&tunnel_id)
            .is_some_and(|e| e.conn_id == my_conn_id)
        {
            tunnels.remove(&tunnel_id)
        } else {
            None
        }
    };
    if let Some(mut entry) = removed {
        entry.clients.clear();
        drop(entry);
    }
    info!(tunnel = %tunnel_id, conn_id = my_conn_id, "host disconnected");
}

async fn handle_client(socket: WebSocket, tunnel_id: String, state: RelayState) {
    let (mut ws_tx, mut ws_rx) = socket.split();
    let (client_tx, mut client_rx) = mpsc::channel::<String>(CHANNEL_CAPACITY);
    let client_weak_tx = client_tx.downgrade();

    let mut rand_bytes = [0u8; 8];
    rand::rngs::OsRng.fill_bytes(&mut rand_bytes);
    let client_id = format!("cli_{}", hex_encode(&rand_bytes));

    // Move client_tx directly into entry.clients so no strong Sender remains on
    // handle_client's stack; dropping entry.clients immediately closes client_rx.
    let (host_tx, host_conn_id) = {
        let mut tunnels = state.tunnels.write().await;
        match tunnels.get_mut(&tunnel_id) {
            Some(entry) => {
                let conn_id = entry.conn_id;
                entry.clients.insert(client_id.clone(), client_tx);
                (entry.host_tx.clone(), conn_id)
            }
            None => {
                let _ = ws_tx.send(Message::Close(None)).await;
                let _ = ws_tx.close().await;
                return;
            }
        }
    };

    // Tell client its assigned client_id so both endpoints bind it into AES-GCM AAD.
    let hello = serde_json::to_string(&Envelope {
        kind: "hello".into(),
        client_id: client_id.clone(),
        payload: String::new(),
    })
    .unwrap();
    if ws_tx.send(Message::Text(hello.into())).await.is_err() {
        cleanup_client(&state, &tunnel_id, host_conn_id, &client_id).await;
        return;
    }

    let mut writer = tokio::spawn(async move {
        while let Some(msg) = client_rx.recv().await {
            if ws_tx.send(Message::Text(msg.into())).await.is_err() {
                return;
            }
        }
        let _ = ws_tx.send(Message::Close(None)).await;
        let _ = ws_tx.close().await;
    });

    let mut writer_finished = false;
    loop {
        tokio::select! {
            _ = &mut writer => {
                writer_finished = true;
                break;
            }
            maybe_frame = ws_rx.next() => {
                let Some(Ok(frame)) = maybe_frame else {
                    break;
                };
                match frame {
                    Message::Text(text) => {
                        if let Ok(mut env) = serde_json::from_str::<Envelope>(&text) {
                            match env.kind.as_str() {
                                "ping" => {
                                    let pong = serde_json::to_string(&Envelope {
                                        kind: "pong".into(),
                                        client_id: String::new(),
                                        payload: String::new(),
                                    })
                                    .unwrap_or_default();
                                    if let Some(tx) = client_weak_tx.upgrade() {
                                        let _ = tx.try_send(pong);
                                    } else {
                                        break;
                                    }
                                }
                                "handshake_c2h" | "cipher" | "data" => {
                                    // Relay overwrites client_id authoritatively so clients cannot spoof each other.
                                    env.client_id = client_id.clone();
                                    if let Ok(serialized) = serde_json::to_string(&env) {
                                        match tokio::time::timeout(
                                            state.send_timeout,
                                            host_tx.send(serialized),
                                        )
                                        .await
                                        {
                                            Ok(Ok(())) => {}
                                            Ok(Err(_)) => {
                                                warn!(tunnel = %tunnel_id, client = %client_id, "host channel closed");
                                                break;
                                            }
                                            Err(_) => {
                                                warn!(tunnel = %tunnel_id, client = %client_id, "host channel send timed out");
                                                break;
                                            }
                                        }
                                    }
                                }
                                _ => {
                                    // Ignore disallowed/forged client envelope kinds.
                                }
                            }
                        }
                    }
                    Message::Close(_) => break,
                    _ => {}
                }
            }
        }
    }

    cleanup_client(&state, &tunnel_id, host_conn_id, &client_id).await;
    if !writer_finished {
        if tokio::time::timeout(Duration::from_millis(200), &mut writer)
            .await
            .is_err()
        {
            writer.abort();
        }
    }
    let close_msg = serde_json::to_string(&Envelope {
        kind: "close".into(),
        client_id: client_id.clone(),
        payload: String::new(),
    })
    .unwrap_or_default();
    let _ = host_tx.try_send(close_msg);
}

async fn cleanup_client(state: &RelayState, tunnel_id: &str, host_conn_id: u64, client_id: &str) {
    let mut tunnels = state.tunnels.write().await;
    if let Some(entry) = tunnels
        .get_mut(tunnel_id)
        .filter(|e| e.conn_id == host_conn_id)
    {
        entry.clients.remove(client_id);
    }
}

fn hex_encode(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        use std::fmt::Write;
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio_tungstenite::tungstenite::client::IntoClientRequest;
    use tokio_tungstenite::tungstenite::Message as WsMsg;

    async fn spawn_test_relay(host_token: Option<String>, send_timeout: Duration) -> (SocketAddr, RelayState) {
        let mut state = RelayState::new(host_token, None);
        state.send_timeout = send_timeout;
        let app = build_router(state.clone());
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (addr, state)
    }

    #[test]
    fn constant_time_token_comparison_checks_exact_match() {
        assert!(constant_time_token_eq("secret-token-123", "secret-token-123"));
        assert!(!constant_time_token_eq("secret-token-123", "secret-token-124"));
        assert!(!constant_time_token_eq("secret-token", "secret-token-123"));
        assert!(!constant_time_token_eq("", "secret-token-123"));
    }

    #[tokio::test]
    async fn host_reconnection_does_not_evict_new_host_and_closes_old_clients() {
        let (addr, state) = spawn_test_relay(Some("tok_test".into()), Duration::from_secs(2)).await;

        let mut req1 = format!("ws://{addr}/ws/host?tunnel=tun_race")
            .into_client_request()
            .unwrap();
        req1.headers_mut()
            .insert("Authorization", "Bearer tok_test".parse().unwrap());
        let (mut host1, _) = tokio_tungstenite::connect_async(req1).await.unwrap();

        // Wait until host1 is registered.
        for _ in 0..50 {
            if state.tunnels.read().await.contains_key("tun_race") {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }

        // Connect client1 under host1.
        let (mut client1, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/client?tunnel=tun_race"))
                .await
                .unwrap();
        let hello1 = client1.next().await.unwrap().unwrap();
        let WsMsg::Text(txt1) = hello1 else {
            panic!("expected hello text");
        };
        let env1: Envelope = serde_json::from_str(&txt1).unwrap();
        assert_eq!(env1.kind, "hello");

        // Reconnect host2 for the same tunnel BEFORE host1 disconnects.
        let mut req2 = format!("ws://{addr}/ws/host?tunnel=tun_race")
            .into_client_request()
            .unwrap();
        req2.headers_mut()
            .insert("Authorization", "Bearer tok_test".parse().unwrap());
        let (mut host2, _) = tokio_tungstenite::connect_async(req2).await.unwrap();

        // Old client1 must immediately receive Close / EOF instead of staying a zombie.
        let closed_frame = tokio::time::timeout(Duration::from_secs(2), client1.next())
            .await
            .expect("old client1 hung after host replacement");
        assert!(
            matches!(closed_frame, Some(Ok(WsMsg::Close(_))) | None | Some(Err(_))),
            "expected close frame for old client1, got {closed_frame:?}"
        );

        // Now close old host1 and ensure its cleanup does NOT delete host2's tunnel entry!
        let _ = host1.close(None).await;
        drop(host1);
        tokio::time::sleep(Duration::from_millis(50)).await;

        assert!(
            state.tunnels.read().await.contains_key("tun_race"),
            "old host1 cleanup erroneously removed new host2 tunnel"
        );

        // Verify a new client2 connects cleanly to host2 and delivers frames.
        let (mut client2, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/client?tunnel=tun_race"))
                .await
                .unwrap();
        let _ = client2.next().await.unwrap().unwrap(); // hello
        let msg = serde_json::to_string(&Envelope {
            kind: "handshake_c2h".into(),
            client_id: String::new(),
            payload: "hello_host2".into(),
        })
        .unwrap();
        client2.send(WsMsg::Text(msg.into())).await.unwrap();

        let received = tokio::time::timeout(Duration::from_secs(2), host2.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let WsMsg::Text(host2_txt) = received else {
            panic!("expected text on host2");
        };
        let host2_env: Envelope = serde_json::from_str(&host2_txt).unwrap();
        assert_eq!(host2_env.kind, "handshake_c2h");
        assert_eq!(host2_env.payload, "hello_host2");
    }

    #[tokio::test]
    async fn host_disconnect_terminates_idle_client_websocket() {
        let (addr, state) = spawn_test_relay(None, Duration::from_secs(2)).await;

        let (mut host, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/host?tunnel=tun_drop"))
                .await
                .unwrap();
        for _ in 0..50 {
            if state.tunnels.read().await.contains_key("tun_drop") {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }

        let (mut client, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/client?tunnel=tun_drop"))
                .await
                .unwrap();
        let _ = client.next().await.unwrap().unwrap(); // hello

        // Disconnect host while client is completely idle awaiting ws_rx.next().
        let _ = host.close(None).await;
        drop(host);

        let next = tokio::time::timeout(Duration::from_secs(2), client.next())
            .await
            .expect("idle client hung as zombie after host disconnect");
        assert!(
            matches!(next, Some(Ok(WsMsg::Close(_))) | None | Some(Err(_))),
            "expected WebSocket close on host disconnect, got {next:?}"
        );
    }

    #[tokio::test]
    async fn client_ping_replies_locally_and_disallowed_kinds_are_filtered() {
        let (addr, state) = spawn_test_relay(None, Duration::from_secs(2)).await;

        let (mut host, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/host?tunnel=tun_kind"))
                .await
                .unwrap();
        for _ in 0..50 {
            if state.tunnels.read().await.contains_key("tun_kind") {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }

        let (mut client, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/client?tunnel=tun_kind"))
                .await
                .unwrap();
        let WsMsg::Text(hello_txt) = client.next().await.unwrap().unwrap() else {
            panic!("expected hello");
        };
        let hello_env: Envelope = serde_json::from_str(&hello_txt).unwrap();

        // 1. Client ping must be answered locally with pong and NOT forwarded to host.
        let ping = serde_json::to_string(&Envelope {
            kind: "ping".into(),
            client_id: hello_env.client_id.clone(),
            payload: String::new(),
        })
        .unwrap();
        client.send(WsMsg::Text(ping.into())).await.unwrap();

        let pong_frame = tokio::time::timeout(Duration::from_secs(2), client.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let WsMsg::Text(pong_txt) = pong_frame else {
            panic!("expected pong text");
        };
        let pong_env: Envelope = serde_json::from_str(&pong_txt).unwrap();
        assert_eq!(pong_env.kind, "pong");

        // 2. Forged control kinds must NOT reach host.
        for bad_kind in ["close", "hello", "handshake_h2c", "error", "pong", "evil"] {
            let forged = serde_json::to_string(&Envelope {
                kind: bad_kind.into(),
                client_id: "cli_spoofed".into(),
                payload: "bad".into(),
            })
            .unwrap();
            client.send(WsMsg::Text(forged.into())).await.unwrap();
        }

        // 3. Allowed data/cipher kinds ARE forwarded with authoritative client_id.
        let valid = serde_json::to_string(&Envelope {
            kind: "data".into(),
            client_id: "cli_spoofed".into(),
            payload: "encrypted_payload".into(),
        })
        .unwrap();
        client.send(WsMsg::Text(valid.into())).await.unwrap();

        let host_frame = tokio::time::timeout(Duration::from_secs(2), host.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let WsMsg::Text(host_txt) = host_frame else {
            panic!("expected text frame at host");
        };
        let host_env: Envelope = serde_json::from_str(&host_txt).unwrap();
        assert_eq!(host_env.kind, "data");
        assert_eq!(host_env.client_id, hello_env.client_id);
        assert_eq!(host_env.payload, "encrypted_payload");
    }

    #[tokio::test]
    async fn unauthorized_host_token_is_rejected() {
        let (addr, _) = spawn_test_relay(Some("correct-secret".into()), Duration::from_secs(2)).await;
        let mut req = format!("ws://{addr}/ws/host?tunnel=tun_auth")
            .into_client_request()
            .unwrap();
        req.headers_mut()
            .insert("Authorization", "Bearer wrong-secret".parse().unwrap());
        let err = tokio_tungstenite::connect_async(req).await.unwrap_err();
        let msg = err.to_string();
        assert!(msg.contains("401"), "expected 401 unauthorized, got: {msg}");
    }

    #[tokio::test]
    async fn stalled_client_is_evicted_after_bounded_send_timeout() {
        let (addr, state) = spawn_test_relay(None, Duration::from_millis(60)).await;

        let (mut host, _) =
            tokio_tungstenite::connect_async(format!("ws://{addr}/ws/host?tunnel=tun_stall"))
                .await
                .unwrap();
        for _ in 0..50 {
            if state.tunnels.read().await.contains_key("tun_stall") {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }

        // Insert a simulated stalled client whose bounded buffer is completely full.
        let (stalled_tx, _stalled_rx) = mpsc::channel::<String>(1);
        stalled_tx.try_send("already_full".into()).unwrap();
        {
            let mut tunnels = state.tunnels.write().await;
            tunnels
                .get_mut("tun_stall")
                .unwrap()
                .clients
                .insert("cli_stalled".into(), stalled_tx);
        }

        let frame = serde_json::to_string(&Envelope {
            kind: "cipher".into(),
            client_id: "cli_stalled".into(),
            payload: "burst_response".into(),
        })
        .unwrap();
        host.send(WsMsg::Text(frame.into())).await.unwrap();

        // Wait briefly past the 60ms send_timeout and verify cli_stalled was evicted.
        for _ in 0..30 {
            let still_present = state
                .tunnels
                .read()
                .await
                .get("tun_stall")
                .unwrap()
                .clients
                .contains_key("cli_stalled");
            if !still_present {
                break;
            }
            tokio::time::sleep(Duration::from_millis(15)).await;
        }

        let still_present = state
            .tunnels
            .read()
            .await
            .get("tun_stall")
            .unwrap()
            .clients
            .contains_key("cli_stalled");
        assert!(!still_present, "stalled client was not evicted after send timeout");
    }

    #[tokio::test]
    async fn serve_frontend_preserves_query_on_root_redirect_and_404s_missing_assets() {
        let dir = std::env::temp_dir().join(format!(
            "teamva-relay-frontend-test-{}",
            std::process::id()
        ));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(dir.join("assets")).unwrap();
        std::fs::write(dir.join("index.html"), b"<html>spa</html>").unwrap();
        std::fs::write(dir.join("assets/app.js"), b"console.log('ok');").unwrap();

        let state = RelayState::new(None, Some(dir.clone()));

        let root_with_query = serve_frontend(
            "/?tunnel=foo&mode=e2e".parse().unwrap(),
            State(state.clone()),
        )
        .await;
        assert_eq!(root_with_query.status(), StatusCode::TEMPORARY_REDIRECT);
        assert_eq!(
            root_with_query.headers().get(axum::http::header::LOCATION).unwrap(),
            "/relay?tunnel=foo&mode=e2e"
        );

        let root_plain = serve_frontend("/".parse().unwrap(), State(state.clone())).await;
        assert_eq!(root_plain.status(), StatusCode::TEMPORARY_REDIRECT);
        assert_eq!(
            root_plain.headers().get(axum::http::header::LOCATION).unwrap(),
            "/relay"
        );

        for missing in [
            "/assets/missing.js",
            "/downloads/desktop/VERSION",
            "/v1/health",
            "/favicon.ico",
            "/nested/file.png",
        ] {
            let resp = serve_frontend(missing.parse().unwrap(), State(state.clone())).await;
            assert_eq!(
                resp.status(),
                StatusCode::NOT_FOUND,
                "expected 404 for missing path {missing}"
            );
        }

        let existing_asset =
            serve_frontend("/assets/app.js".parse().unwrap(), State(state.clone())).await;
        assert_eq!(existing_asset.status(), StatusCode::OK);

        let spa_route = serve_frontend("/workbench".parse().unwrap(), State(state)).await;
        assert_eq!(spa_route.status(), StatusCode::OK);

        let _ = std::fs::remove_dir_all(&dir);
    }
}
