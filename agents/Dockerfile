# The payout agent, kept running: `python -m glassbox_agents.payout_loop`. Build context is the repository root.
FROM python:3.12-slim
WORKDIR /app
COPY provenance ./provenance
COPY agents ./agents
RUN pip install --no-cache-dir ./provenance ./agents
RUN useradd --system --no-create-home agent
USER agent
ENTRYPOINT ["python", "-m", "glassbox_agents.payout_loop"]
