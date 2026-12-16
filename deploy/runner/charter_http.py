"""Reads HTTP endpoints of the installation through the core.

A package script has no network: its requests go to the socket of the call (CHARTER_HTTP_SOCK), the
core checks them, puts the key of the endpoint and sends them. Only GET and HEAD, without a body.

    import charter_http
    status, headers, body = charter_http.get("wiki", "/rest/api/content/123?expand=body.storage",
                                             headers={"Accept": "application/json"})

    opener = charter_http.opener()          # urllib: the host of the URL is the endpoint
    with opener.open("http://wiki/rest/api/content/123") as r:
        data = r.read()

A refusal of the core comes as status 403 (502 – the endpoint failed, 504 – it timed out) with the
header X-Charter-Denied naming the reason.
"""

import http.client
import os
import socket
import urllib.parse
import urllib.request

__all__ = ["get", "head", "opener", "Connection"]


def _sock_path():
    path = os.environ.get("CHARTER_HTTP_SOCK")
    if not path:
        raise RuntimeError("CHARTER_HTTP_SOCK is not set: the function declares no endpoints")
    return path


class Connection(http.client.HTTPConnection):
    """An HTTP connection to the socket of the call; the host names the endpoint."""

    def __init__(self, host, timeout=60, **kwargs):
        super().__init__(host, timeout=timeout)

    def connect(self):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        # urllib passes a sentinel for "the default timeout"
        if isinstance(self.timeout, (int, float)):
            s.settimeout(self.timeout)
        s.connect(_sock_path())
        self.sock = s

    def request(self, method, url, body=None, headers={}, **kwargs):
        # the socket takes /<endpoint><target>: the endpoint is the host of the connection
        if not url.startswith("/"):
            url = "/" + url
        super().request(method, "/" + self.host + url, body=body, headers=headers, **kwargs)


def _request(method, endpoint, target, headers=None, timeout=60):
    c = Connection(endpoint, timeout=timeout)
    try:
        c.request(method, target, headers=dict(headers or {}))
        r = c.getresponse()
        body = r.read()
        return r.status, dict(r.getheaders()), body
    finally:
        c.close()


def get(endpoint, target, headers=None, timeout=60):
    """GET target (path and query) of the endpoint: (status, headers, body)."""
    return _request("GET", endpoint, target, headers, timeout)


def head(endpoint, target, headers=None, timeout=60):
    """HEAD target of the endpoint: (status, headers, b"")."""
    return _request("HEAD", endpoint, target, headers, timeout)


class _Handler(urllib.request.HTTPHandler):
    # a subclass of HTTPHandler takes the place of the default one in build_opener
    def http_open(self, req):
        return self.do_open(Connection, req)


class _Redirect(urllib.request.HTTPRedirectHandler):
    # the core gives a Location of the endpoint as /<endpoint><path>: for urllib it is http://<endpoint><path>
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        u = urllib.parse.urlsplit(newurl)
        prefix = "/" + (u.hostname or "")
        if u.path == prefix or u.path.startswith(prefix + "/"):
            newurl = urllib.parse.urlunsplit(("http", u.hostname, u.path[len(prefix):] or "/", u.query, ""))
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def opener():
    """A urllib opener whose requests go to the socket: http://<endpoint>/<path>."""
    return urllib.request.build_opener(_Handler, _Redirect)
