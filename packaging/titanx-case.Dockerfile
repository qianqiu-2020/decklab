ARG BASE_IMAGE=debian:stable-slim
FROM ${BASE_IMAGE}
COPY --chmod=0755 case-cli /usr/local/bin/case-cli
ENTRYPOINT ["/usr/local/bin/case-cli", "docker-worker"]
