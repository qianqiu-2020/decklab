# Supply an approved Debian base by digest and publish the resulting image by digest.
ARG BASE_IMAGE
FROM ${BASE_IMAGE}
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates python3 python3-aiohttp \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /opt/decklab-relay
COPY relay.py display_flow.py ./
USER 65532:65532
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
ENTRYPOINT ["/usr/bin/python3", "/opt/decklab-relay/relay.py"]
