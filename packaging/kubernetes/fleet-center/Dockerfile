ARG PYTHON_IMAGE=python:3.12-slim
FROM ${PYTHON_IMAGE} AS builder
WORKDIR /source
COPY tools/build_fleet_center.py tools/
COPY decklab_fleet decklab_fleet/
COPY decklab_core/version.py decklab_core/tool_dispatch.py decklab_core/
COPY vendor/preact/preact.umd.js vendor/preact/LICENSE vendor/preact/source.json vendor/preact/
COPY LICENSE NOTICE ./
RUN python3 -B tools/build_fleet_center.py /artifact/decklab-center.pyz

FROM ${PYTHON_IMAGE}
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
WORKDIR /opt/decklab-center
COPY --from=builder /artifact/decklab-center.pyz ./
RUN install -d -m 0700 -o 10001 -g 10001 /var/lib/decklab-center
USER 10001:10001
EXPOSE 8900/tcp
STOPSIGNAL SIGINT
ENTRYPOINT ["python3", "/opt/decklab-center/decklab-center.pyz"]
