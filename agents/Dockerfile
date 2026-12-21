# The agents' image. By default it runs the payout agent, kept running: `python -m glassbox_agents.payout_loop`. The compose file runs the same image as the intake
# service (entrypoint python -m glassbox_agents.intake_service). The [aws] extra is boto3, which signing the intake receipts with an AWS KMS key needs.
# Build context is the repository root.
FROM python:3.12-slim
WORKDIR /app
COPY provenance ./provenance
COPY agents ./agents
RUN pip install --no-cache-dir "./provenance[aws]" ./agents
RUN useradd --system --no-create-home agent
USER agent
ENTRYPOINT ["python", "-m", "glassbox_agents.payout_loop"]
