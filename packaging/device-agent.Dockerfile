FROM nousresearch/hermes-agent:v0.23.5@sha256:bc79a80fc9cb97521f4380c5d5b2ad88e2469e50fc1d5027339bbb42cc206854
COPY tools/device_agent_worker.py /opt/decklab/worker.py
USER 65534:65534
WORKDIR /tmp
ENV PYTHONPATH=/opt/hermes PYTHONDONTWRITEBYTECODE=1
ENTRYPOINT ["/opt/hermes/.venv/bin/python", "-u", "/opt/decklab/worker.py"]
