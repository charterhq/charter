"""Counts the words of a text: JSON {"text": "..."} on stdin, JSON on stdout."""
import json
import sys

import textlib

args = json.load(sys.stdin)
words = textlib.words(args["text"])
print(json.dumps({"words": len(words), "longest": textlib.longest(words)}))
