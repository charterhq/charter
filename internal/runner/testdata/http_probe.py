# A script of a call with endpoints: it reads through the socket of the call and prints what it got.
import http.client, json, os
import charter_http

out = {"sock": os.environ.get("CHARTER_HTTP_SOCK", "")}
status, headers, body = charter_http.get("sys", "/api/ok?q=1", headers={"Accept": "text/plain"})
out["ok"] = [status, body.decode()]
status, headers, body = charter_http.get("sys", "/private")
out["denied"] = [status, headers.get("X-Charter-Denied"), json.loads(body)["error"]]
try:
    charter_http.get("sys", "/api/cut")
    out["cut"] = "read whole"
except http.client.IncompleteRead:
    out["cut"] = "broken"
with charter_http.opener().open("http://sys/api/ok") as r:
    out["urllib"] = r.read().decode()
print(json.dumps(out))
