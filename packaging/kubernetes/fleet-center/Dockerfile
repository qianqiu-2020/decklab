ARG GO_IMAGE=golang:1.26.12-alpine
FROM node:22-alpine AS browser
WORKDIR /source
COPY frontend/package.json frontend/package-lock.json frontend/
RUN npm --prefix frontend ci --include=dev --ignore-scripts --no-audit --no-fund
COPY frontend/ frontend/
COPY examples/serial-drivers/*.json examples/serial-drivers/
COPY native/mcp-gateway/internal/desktopentry/open.* native/mcp-gateway/internal/desktopentry/
COPY index.html ./
RUN node frontend/build.mjs

FROM ${GO_IMAGE} AS native-builder
WORKDIR /source
COPY native/fleet-center/go.mod native/fleet-center/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod GOTOOLCHAIN=go1.26.12 go mod download
COPY native/fleet-center/ ./
COPY tools/release_inputs/version.py /source/version.py
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    version="$(sed -n "s/^__version__ = '\([^']*\)'.*$/\1/p" /source/version.py)" \
    && test -n "$version" \
    && CGO_ENABLED=0 GOTOOLCHAIN=go1.26.12 go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w -X main.version=$version" \
       -o /artifact/decklab-center ./cmd/decklab-center

FROM scratch AS center-runtime
COPY --from=native-builder /artifact/decklab-center /usr/local/bin/decklab-center
COPY --from=browser /source/native/fleet-center/ui/app.js /opt/decklab-center/ui/app.js
COPY native/fleet-center/ui/*.html native/fleet-center/ui/style.css /opt/decklab-center/ui/
COPY vendor/preact/preact.umd.js /opt/decklab-center/ui/preact.umd.js
COPY vendor/preact/LICENSE /opt/decklab-center/ui/preact-license.txt
COPY LICENSE NOTICE /opt/decklab-center/
ENV DECKLAB_CENTER_ASSETS=/opt/decklab-center/ui
USER 10001:10001
EXPOSE 8900/tcp
ENTRYPOINT ["/usr/local/bin/decklab-center"]
