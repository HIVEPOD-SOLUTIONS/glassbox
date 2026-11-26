"""End-to-end smoke test against a running stack (make dev && make seed, then python scripts/smoke.py).

Walks one aid case through the real services and checks the log: apply, confirm, rule decision,
payout through the gateway, an injection attempt that must be blocked, donor tracking, and
inclusion-proof verification. Standard library only.
"""
import base64, hashlib, json, os, sys, urllib.error, urllib.request

API = os.environ.get("API_URL", "http://localhost:8080")
LOG = os.environ.get("LOG_URL", "http://localhost:8081")
GW = os.environ.get("GATEWAY_URL", "http://localhost:8082")
STAFF = os.environ.get("STAFF_TOKEN", "dev-staff-token")
seed = json.load(open(os.environ.get("SEED_FILE", "secrets/seed.json")))


def call(method, url, body=None, headers=None):
    req = urllib.request.Request(url, method=method, data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")


def staff(role_id):
    return {"Authorization": f"Bearer {STAFF}", "X-Staff-Id": role_id}


def expect(cond, msg):
    print(("ok   " if cond else "FAIL ") + msg)
    if not cond:
        sys.exit(1)


code, app = call("POST", f"{API}/v1/applications", {"program": "emergency-rent", "channel": "web", "phone": "+254700000001", "name": "Smoke Test",
                 "facts": {"monthly_income_usd": 120, "arrears_months": 2, "arrears_usd": 150, "household_size": 4}})
case, tok = app["id"], {"X-Access-Token": app["access_token"]}
call("POST", f"{API}/v1/applications/{case}/confirm", {}, tok)
code, dec = call("POST", f"{API}/v1/evaluate/{case}", None, tok)
expect(code == 200 and dec["outcome"] == "approved" and dec["amount"] == 150, f"rule approved {dec.get('amount')}")
call("POST", f"{API}/v1/applications/{case}/verify-identity", None, staff("stf_reviewer"))

# Pull the signed approval the way the payout agent receives it (internal endpoint, for the test only).
internal = {"Authorization": f"Bearer {os.environ.get('INTERNAL_TOKEN', 'dev-internal-token')}"}
th = seed["payout"]["token_hash"]
_, ctx = call("POST", f"{API}/internal/payout-context", {"case_id": case, "token_hash": th}, internal)
ap = ctx["approval"]
agent = {"Authorization": "Biscuit " + seed["payout"]["token"]}

attack = dict(ap, recipient_commitment="sha256:" + "d" * 64)
code, out = call("POST", f"{GW}/mcp/treasury", {"tool": "treasury.pay", "args": {**attack, "approval": ap}}, agent)
expect(code == 403 and out["failed_check"] == "args_match_approval", f"injection blocked ({out.get('failed_check')}), log index {out.get('log_index')}")

code, out = call("POST", f"{GW}/mcp/treasury", {"tool": "treasury.pay", "args": {**ap, "approval": ap}}, agent)
expect(code == 200 and out["status"] == "sent", f"payout sent {out.get('tx_ref')}")
code, out2 = call("POST", f"{GW}/mcp/treasury", {"tool": "treasury.pay", "args": {**ap, "approval": ap}}, agent)
expect(code == 403, "second payout for the same case refused")

_, tr = call("GET", f"{API}/track/{seed['donation']['tracking_token']}")
types = [e["record"]["type"] for e in tr["entries"]]
expect("donation.received" in types and "payout.sent" in types, f"tracking chain {types}")

# Re-verify one record's inclusion proof client-side.
e = next(e for e in tr["entries"] if e["record"]["type"] == "payout.sent")
_, p = call("GET", f"{LOG}/v1/proof/inclusion?index={e['index']}")
h = lambda s: bytes.fromhex(s.split(":")[1])
node, idx, size = h(p["leaf_hash"]), p["index"], p["size"]
fn, sn = idx, size - 1
for sib in map(h, p["proof"]):
    if fn & 1 or fn == sn:
        node = hashlib.sha256(b"\x01" + sib + node).digest()
        while not fn & 1 and fn:
            fn >>= 1; sn >>= 1
    else:
        node = hashlib.sha256(b"\x01" + node + sib).digest()
    fn >>= 1; sn >>= 1
expect(sn == 0 and node == h(p["root"]), f"inclusion proof for record {idx} verifies against root of size {size}")
print("all checks passed")
