"""Reads the endpoint demo through the core and tries what the core refuses.

JSON {"page": "/path", "away": "/path"} on stdin: page is a path under the prefixes of demo, away a path
that redirects to another origin. Prints what each request got: the status, or the reason of a refusal.
"""
import json
import sys

import charter_http

args = json.load(sys.stdin)


def probe(method, endpoint, target):
    c = charter_http.Connection(endpoint, timeout=30)
    try:
        c.request(method, target)
        r = c.getresponse()
        r.read()
        return {"status": r.status, "denied": r.getheader("X-Charter-Denied")}
    finally:
        c.close()


print(json.dumps({
    "page": probe("GET", "demo", args["page"]),
    "post": probe("POST", "demo", args["page"]),
    "dots": probe("GET", "demo", "/%2e%2e/etc/passwd"),
    "other": probe("GET", "elsewhere", args["page"]),
    "away": probe("GET", "demo", args["away"]),
}))
