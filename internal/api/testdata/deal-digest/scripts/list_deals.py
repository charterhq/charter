import json, sys
import charter_http

args = json.load(sys.stdin)
status, headers, body = charter_http.get("crm", "/api/v2/deals?limit=%d" % int(args.get("limit", 20)), headers={"Accept": "application/json"})
if status != 200:
    print(json.dumps({"error": "%d" % status}))
    sys.exit(1)
print(json.dumps([{"id": d["id"], "title": d["title"], "stage": d["stage"]} for d in json.loads(body)["items"]]))
