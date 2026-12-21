import hashlib, json, sys

args = json.load(sys.stdin)
data = open(args["export"]["path"], "rb").read()
print(json.dumps({"bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}))
