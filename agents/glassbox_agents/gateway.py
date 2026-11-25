"""Client for calling tools through the Glassbox gateway."""

import os

import httpx


class GatewayDenied(Exception):
    """The gateway refused the call. It has already logged a gateway.block record."""

    def __init__(self, log_index: int | None, detail: str):
        super().__init__(detail)
        self.log_index = log_index


class GatewayClient:
    def __init__(self, token: str, base_url: str | None = None):
        self._token = token
        self._base = base_url or os.environ.get("GATEWAY_URL", "http://localhost:8082")

    def call(self, server: str, tool: str, args: dict) -> dict:
        resp = httpx.post(
            f"{self._base}/mcp/{server}",
            headers={"Authorization": f"Biscuit {self._token}"},
            json={"tool": tool, "args": args},
            timeout=35,
        )
        if resp.status_code == 403:
            body = resp.json() if resp.content else {}
            raise GatewayDenied(body.get("log_index"), body.get("error", "denied"))
        resp.raise_for_status()
        return resp.json()
