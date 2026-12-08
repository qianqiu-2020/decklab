ARG PYTHON_IMAGE=python:3.12-slim
FROM node:22-alpine AS browser
WORKDIR /source
COPY frontend/package.json frontend/package-lock.json frontend/
RUN npm --prefix frontend ci --include=dev --ignore-scripts --no-audit --no-fund
COPY frontend/ frontend/
COPY index.html ./
RUN node frontend/build.mjs

FROM ${PYTHON_IMAGE} AS builder
WORKDIR /source
COPY tools/build_fleet_center.py tools/frontend_assets.py tools/
COPY decklab_fleet decklab_fleet/
COPY --from=browser /source/decklab_fleet/ui/app.js decklab_fleet/ui/
COPY decklab_core/version.py decklab_core/tool_dispatch.py decklab_core/
COPY vendor/preact/preact.umd.js vendor/preact/LICENSE vendor/preact/source.json vendor/preact/
COPY LICENSE NOTICE ./
RUN python3 -B tools/build_fleet_center.py /artifact/decklab-center.pyz

FROM ${PYTHON_IMAGE}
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
