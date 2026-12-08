ARG PYTHON_IMAGE=python:3.12-slim
ARG GO_IMAGE=golang:1.26.0-alpine
FROM node:22-alpine AS browser
WORKDIR /source
COPY frontend/package.json frontend/package-lock.json frontend/
RUN npm --prefix frontend ci --include=dev --ignore-scripts --no-audit --no-fund
COPY frontend/ frontend/
COPY index.html ./
RUN node frontend/build.mjs

FROM ${GO_IMAGE} AS native-builder
WORKDIR /source
COPY native/fleet-center/go.mod native/fleet-center/go.sum ./
RUN go mod download
COPY native/fleet-center/ ./
COPY decklab_core/version.py /source/version.py
RUN version="$(sed -n "s/^__version__ = '\([^']*\)'.*$/\1/p" /source/version.py)" \
    && test -n "$version" \
    && CGO_ENABLED=0 GOTOOLCHAIN=go1.26.6 go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w -X main.version=$version" \
       -o /artifact/decklab-center ./cmd/decklab-center

FROM scratch AS go-runtime
COPY --from=native-builder /artifact/decklab-center /usr/local/bin/decklab-center
COPY --from=browser /source/decklab_fleet/ui/app.js /opt/decklab-center/ui/app.js
COPY decklab_fleet/ui/index.html decklab_fleet/ui/style.css /opt/decklab-center/ui/
COPY vendor/preact/preact.umd.js /opt/decklab-center/ui/preact.umd.js
COPY vendor/preact/LICENSE /opt/decklab-center/ui/preact-license.txt
COPY LICENSE NOTICE /opt/decklab-center/
ENV DECKLAB_CENTER_ASSETS=/opt/decklab-center/ui
USER 10001:10001
EXPOSE 8900/tcp
ENTRYPOINT ["/usr/local/bin/decklab-center"]

FROM ${PYTHON_IMAGE} AS builder
WORKDIR /source
COPY tools/build_fleet_center.py tools/frontend_assets.py tools/
COPY decklab_fleet decklab_fleet/
COPY --from=browser /source/decklab_fleet/ui/app.js decklab_fleet/ui/
COPY decklab_core/version.py decklab_core/tool_dispatch.py decklab_core/
COPY vendor/preact/preact.umd.js vendor/preact/LICENSE vendor/preact/source.json vendor/preact/
COPY LICENSE NOTICE ./
RUN python3 -B tools/build_fleet_center.py /artifact/decklab-center.pyz

FROM ${PYTHON_IMAGE} AS python-rollback
ARG ENABLE_STATION_ISSUER=0
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
WORKDIR /opt/decklab-center
COPY --from=builder /artifact/decklab-center.pyz ./
RUN if [ "$ENABLE_STATION_ISSUER" = 1 ]; then \
      apt-get update && apt-get install -y --no-install-recommends openssl \
      && rm -rf /var/lib/apt/lists/* \
      && python3 -m pip install --no-cache-dir 'cryptography==50.0.2'; \
    fi
RUN install -d -m 0700 -o 10001 -g 10001 /var/lib/decklab-center
USER 10001:10001
EXPOSE 8900/tcp
STOPSIGNAL SIGINT
ENTRYPOINT ["python3", "/opt/decklab-center/decklab-center.pyz"]

FROM go-runtime AS center-runtime
