"""Client for calling tools through the Glassbox gateway."""

import os

import httpx


class GatewayDenied(Exception):
    """The gateway refused the call. It has already logged a gateway.block record."""

    def __init__(self, log_index: int | None, detail: str, failed_check: str | None = None):
        super().__init__(detail)
        self.log_index = log_index
        self.failed_check = failed_check


class GatewayError(Exception):
    """The call was allowed but the tool failed (bad arguments, upstream error)."""

    def __init__(self, status: int, detail: str):
        super().__init__(f"{status}: {detail}")
        self.status = status


class GatewayClient:
    def __init__(self, token: str, base_url: str | None = None):
        self._token = token
        self._base = (base_url or os.environ.get("GATEWAY_URL", "http://localhost:8082")).rstrip("/")
        self._http = httpx.Client(timeout=35)

    def call(self, server: str, tool: str, args: dict) -> dict:
        resp = self._http.post(
            f"{self._base}/mcp/{server}",
            headers={"Authorization": f"Biscuit {self._token}"},
            json={"tool": tool, "args": args},
        )
        body = resp.json() if resp.content else {}
        if resp.status_code in (401, 403):
            raise GatewayDenied(body.get("log_index"), body.get("error", "denied"), body.get("failed_check"))
        if resp.status_code // 100 != 2:
            raise GatewayError(resp.status_code, body.get("error", resp.text))
        return body
