FROM rust:1.85-bookworm AS builder
WORKDIR /src
COPY Cargo.toml ./
COPY src ./src
RUN cargo build --release

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /src/target/release/teamva-relay /usr/local/bin/teamva-relay
ENV TEAMVA_RELAY_LISTEN=0.0.0.0:8443
EXPOSE 8443
ENTRYPOINT ["teamva-relay"]
CMD ["serve"]
