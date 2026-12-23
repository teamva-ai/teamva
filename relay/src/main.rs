mod client;
mod crypto;
mod server;

use clap::{Parser, Subcommand};
use std::net::SocketAddr;

#[derive(Parser)]
#[command(name = "teamva-relay", version, about = "Teamva E2E encrypted blind relay & native client proxy")]
struct Cli {
    #[command(subcommand)]
    command: Commands,
}

#[derive(Subcommand)]
enum Commands {
    /// Run the blind E2E relay server on a public IP/port
    Serve {
        /// Listen address (e.g. 0.0.0.0:8443)
        #[arg(long, env = "TEAMVA_RELAY_LISTEN", default_value = "0.0.0.0:8443")]
        listen: SocketAddr,
        /// Optional bearer token required for hosts registering a tunnel
        #[arg(long, env = "TEAMVA_RELAY_HOST_TOKEN")]
        token: Option<String>,
        /// Optional path to built Teamva web/dist directory for full browser workbench access
        #[arg(long, env = "TEAMVA_RELAY_WEB_DIR")]
        web_dir: Option<std::path::PathBuf>,
    },
    /// Run a local E2E client proxy on 127.0.0.1 (immune to hostile CA MITM)
    Client {
        /// Public relay URL (ws:// or wss:// or http:// or https://)
        #[arg(long, env = "TEAMVA_RELAY_URL")]
        relay: String,
        /// Tunnel ID configured on your host Teamva instance
        #[arg(long, env = "TEAMVA_RELAY_TUNNEL")]
        tunnel: String,
        /// E2E pairing passphrase configured on your host Teamva instance
        #[arg(long, env = "TEAMVA_RELAY_PASSPHRASE")]
        passphrase: String,
        /// Local loopback address to expose the decrypted Teamva workbench
        #[arg(long, env = "TEAMVA_RELAY_CLIENT_LISTEN", default_value = "127.0.0.1:41721")]
        listen: SocketAddr,
    },
}

#[tokio::main]
async fn main() {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| tracing_subscriber::EnvFilter::new("info")),
        )
        .init();

    let cli = Cli::parse();
    let result = match cli.command {
        Commands::Serve {
            listen,
            token,
            web_dir,
        } => server::run_server(listen, token, web_dir).await,
        Commands::Client {
            relay,
            tunnel,
            passphrase,
            listen,
        } => client::run_client_proxy(relay, tunnel, passphrase, listen).await,
    };

    if let Err(err) = result {
        eprintln!("teamva-relay error: {err}");
        std::process::exit(1);
    }
}
