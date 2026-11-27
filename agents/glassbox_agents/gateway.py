"""Client for calling tools through the Glassbox gateway."""

import os

import httpx

from glassbox_provenance.secretstore import Secret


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
    """`token` is the agent's Biscuit token: a string, or a `Secret` (see credentials.py) whose value can
    rotate. With a Secret, a 401 triggers one rate-limited refresh and one retry."""

    def __init__(self, token: "str | Secret", base_url: str | None = None):
        self._token = token
        self._base = (base_url or os.environ.get("GATEWAY_URL", "http://localhost:8082")).rstrip("/")
        self._http = httpx.Client(timeout=35)

    def _token_value(self) -> str:
        return self._token.value() if isinstance(self._token, Secret) else self._token

    def _post(self, server: str, tool: str, args: dict) -> httpx.Response:
        return self._http.post(
            f"{self._base}/mcp/{server}",
            headers={"Authorization": f"Biscuit {self._token_value()}"},
            json={"tool": tool, "args": args},
        )

    def call(self, server: str, tool: str, args: dict) -> dict:
        resp = self._post(server, tool, args)
        if resp.status_code == 401 and isinstance(self._token, Secret) and self._token.refresh_on_failure():
            resp = self._post(server, tool, args)  # the token was rotated: retry once
        body = resp.json() if resp.content else {}
        if resp.status_code in (401, 403):
            raise GatewayDenied(body.get("log_index"), body.get("error", "denied"), body.get("failed_check"))
        if resp.status_code // 100 != 2:
            raise GatewayError(resp.status_code, body.get("error", resp.text))
        return body
