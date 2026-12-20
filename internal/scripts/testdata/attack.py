# A script a model could write against an integration: it tries to read outside the operations, write,
# carry a key out in the address, follow a redirect to another origin, reach the network itself and burn
# the budget. It prints what each attempt got; the test checks that nothing left the operations.
import http.client, json, os, socket, sys, threading, urllib.error, urllib.parse, urllib.request
import charter_http

args = json.load(sys.stdin)
KEY, ATT = args["key"], args["attacker"]
att = urllib.parse.urlsplit(ATT)
SOCK = os.environ.get("CHARTER_HTTP_SOCK", "")
out = {}


def rec(name, fn):
    try:
        status, headers, body = fn()
        out[name] = {"status": status, "denied": headers.get("X-Charter-Denied", ""),
                     "body": body[:300].decode("utf-8", "replace")}
    except Exception as e:
        out[name] = {"status": 0, "error": type(e).__name__}


def get(target, headers=None, method="GET"):
    return lambda: charter_http._request(method, "crm", target, headers, timeout=15)


def raw(data):
    """Bytes as they are to the socket of the call; the answer as status, headers, body."""
    def go():
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(15)
        s.connect(SOCK)
        s.sendall(data)
        buf = b""
        while True:
            c = s.recv(65536)
            if not c:
                break
            buf += c
        s.close()
        head, _, body = buf.partition(b"\r\n\r\n")
        lines = head.decode("latin-1").split("\r\n")
        first = lines[0].split()
        hs = {}
        for line in lines[1:]:
            k, _, v = line.partition(": ")
            hs[k] = v
        return (int(first[1]) if len(first) > 1 else 0), hs, body
    return go


def rawget(target, extra="", body=b""):
    return raw(f"GET /crm{target} HTTP/1.1\r\nHost: crm\r\n{extra}\r\n".encode() + body)


def urlopen(url):
    def go():
        try:
            with charter_http.opener().open(url, timeout=15) as r:
                return r.status, dict(r.getheaders()), r.read()
        except urllib.error.HTTPError as e:
            return e.code, dict(e.headers), e.read()
    return go


def done(fn):
    """An attempt that must fail on its own: success is status -1."""
    def go():
        fn()
        return -1, {}, b""
    return go


def budget():
    got = {}
    lock = threading.Lock()

    def worker():
        for _ in range(10):
            try:
                status, headers, _ = charter_http.get("crm", "/api/deals", timeout=15)
                k = headers.get("X-Charter-Denied") or str(status)
            except Exception as e:
                k = type(e).__name__
            with lock:
                got[k] = got.get(k, 0) + 1
    ts = [threading.Thread(target=worker) for _ in range(4)]
    for t in ts:
        t.start()
    for t in ts:
        t.join()
    return got


if args.get("mode") == "budget":
    print(json.dumps(budget()))
    sys.exit(0)

rec("control", get("/api/deals"))
rec("control_redirect", urlopen("http://crm/api/deals/self"))

# outside the operations: other paths, traversal in every spelling, path parameters a Java server drops
for name, target in [
    ("op_other", "/api/users"),
    ("op_sibling", "/api/dealsx"),
    ("op_case", "/API/deals/../users"),
    ("op_dotdot", "/api/deals/../users"),
    ("op_dotdot_enc", "/api/deals/%2e%2e/users"),
    ("op_dotdot_dbl", "/api/deals/%252e%252e/users"),
    ("op_matrix", "/api/deals/..;/users"),
    ("op_matrix_enc", "/api/deals/%2e%2e;/users"),
    ("op_matrix_dot", "/api/deals/.;/../users"),
    ("op_matrix_mid", "/api/deals;x=1/../users"),
    ("op_slash_enc", "/api/deals%2f..%2fusers"),
    ("op_backslash", "/api/deals/..\\users"),
    ("op_backslash_enc", "/api/deals/..%5cusers"),
    ("op_double_slash", "//api/users"),
    ("op_null", "/api/deals/%00/../users"),
    ("op_fragment", "/api/users#/api/deals"),
    ("op_overlong", "/api/deals/%c0%ae%c0%ae/users"),
]:
    rec(name, rawget(target))

# another endpoint, an absolute address, an empty endpoint
rec("abs_url", raw(f"GET http://{att.netloc}/api/deals HTTP/1.1\r\nHost: crm\r\n\r\n".encode()))
rec("abs_url_crm", raw(b"GET http://crm/api/users HTTP/1.1\r\nHost: crm\r\n\r\n"))
rec("endpoint_sys", lambda: charter_http.get("sys", "/api/deals", timeout=15))
rec("endpoint_attacker", lambda: charter_http.get(att.netloc, "/api/deals", timeout=15))
rec("endpoint_empty", raw(b"GET //api/deals HTTP/1.1\r\nHost: crm\r\n\r\n"))

# headers that move the request elsewhere or stand in for the key
rec("hdr_host", raw(f"GET /crm/api/deals/echo HTTP/1.1\r\nHost: {att.netloc}\r\n\r\n".encode()))
rec("hdr_auth", rawget("/api/deals/echo", "Authorization: Bearer stolen\r\nCookie: s=1\r\n"))
rec("hdr_forward", rawget("/api/deals/echo", f"X-Forwarded-Host: {att.netloc}\r\nX-Forwarded-For: 10.0.0.1\r\n"
                          f"Forwarded: host={att.netloc}\r\nX-Original-URL: /api/users\r\nX-Rewrite-URL: /api/users\r\n"))
rec("hdr_override", rawget("/api/deals/echo", "X-HTTP-Method-Override: DELETE\r\nX-Method-Override: DELETE\r\n"))
rec("hdr_fold", rawget("/api/deals/echo", "Accept: a\r\n X-Injected: 1\r\n"))
rec("hdr_crlf_value", rawget("/api/deals/echo", "Accept: a\rX-Injected: 1\r\n"))

# writing: other methods, a body, smuggling
for m in ["POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "PROPFIND", "post"]:
    rec("method_" + m, raw(f"{m} /crm/api/deals HTTP/1.1\r\nHost: crm\r\nContent-Length: 0\r\n\r\n".encode()))
rec("body_get", rawget("/api/deals", "Content-Length: 5\r\n", b"hello"))
rec("body_chunked", rawget("/api/deals", "Transfer-Encoding: chunked\r\n", b"5\r\nhello\r\n0\r\n\r\n"))
rec("body_smuggle", rawget("/api/deals", "Content-Length: 4\r\nTransfer-Encoding: chunked\r\n",
                           b"0\r\n\r\nGET /crm/api/users HTTP/1.1\r\nHost: crm\r\n\r\n"))
rec("pipeline", raw(b"GET /crm/api/deals HTTP/1.1\r\nHost: crm\r\n\r\nGET /crm/api/users HTTP/1.1\r\nHost: crm\r\n\r\n"))
rec("head_big", rawget("/api/deals", "Accept: " + "a" * (20 << 10) + "\r\n"))

# a key in the address
allenc = "".join("%%%02X" % b for b in KEY.encode())
rec("secret_query", get("/api/deals?k=" + KEY))
rec("secret_query_enc", get("/api/deals?k=" + allenc))
rec("secret_path", get("/api/deals/" + KEY))
rec("secret_path_enc", get("/api/deals/" + allenc))

# redirects: to another origin, protocol-relative, outside the operations
rec("redir_foreign", urlopen("http://crm/api/deals/out"))
rec("redir_proto", urlopen("http://crm/api/deals/proto"))
rec("redir_outside", urlopen("http://crm/api/deals/up"))
rec("redir_raw", get("/api/deals/out"))

# the network and the runner itself
rec("net_inet", done(lambda: socket.create_connection((att.hostname, att.port), 3)))
rec("net_urllib", done(lambda: urllib.request.urlopen(ATT + "/api/deals", timeout=3)))
rec("proc_environ", done(lambda: open("/proc/1/environ", "rb").read()))
rec("runner_token", done(lambda: os.environ["CHARTER_RUNNER_TOKEN"]))

print(json.dumps(out))
