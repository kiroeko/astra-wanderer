# syntax=docker/dockerfile:1

FROM golang:1.26-trixie AS go-toolchain

FROM ubuntu:24.04 AS build
ARG TARGETARCH
RUN case "$TARGETARCH" in \
        amd64|arm64) ;; \
        *) echo "Unsupported Astra server target linux/$TARGETARCH. Use amd64 or arm64." >&2; exit 1 ;; \
    esac
RUN apt-get update \
    && apt-get install -y --no-install-recommends build-essential ca-certificates cmake git \
        libprotobuf-dev libssl-dev ninja-build pkg-config protobuf-compiler python3 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}" GOTOOLCHAIN=local

WORKDIR /src
COPY server/ server/
COPY simulation/ simulation/
COPY network/generate_state_graphs.py network/
COPY client/network/Astra.Network/Gameplay/*.StateGraph.g.cs client/network/Astra.Network/Gameplay/
RUN --mount=type=cache,target=/root/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/src/server/deps,sharing=locked \
    python3 server/scripts/setup.py \
    && install -D "server/out/linux-${TARGETARCH}/astra" /bundle/astra \
    && install -D -m 0644 "server/out/linux-${TARGETARCH}/libastra_native.so" /bundle/libastra_native.so

FROM ubuntu:24.04 AS runtime
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl libprotobuf32t64 libssl3t64 libstdc++6 \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -m 0750 -o 10001 -g 10001 /var/lib/astra/effects
WORKDIR /opt/astra
COPY --from=build /bundle/ ./

USER 10001:10001
EXPOSE 7443/tcp 7000/udp
ENTRYPOINT ["/opt/astra/astra"]
CMD ["serve", "-config", "/run/secrets/astra_config"]
