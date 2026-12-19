"""Helpers of wordcount.py: a neighbour module the script imports."""
import re


def words(text):
    return re.findall(r"[\w'-]+", text)


def longest(words):
    return max(words, key=len) if words else ""
