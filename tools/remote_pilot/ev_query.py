# -*- coding: utf-8 -*-
"""查询局域网机器的 Everything HTTP 接口（免认证，只读）。

用法: python ev_query.py <关键词1> [关键词2 ...]
默认主机 http://172.19.1.85:80，可用 EV_BASE 环境变量覆盖。
"""
import json
import os
import sys
import urllib.parse
import urllib.request

BASE = os.environ.get("EV_BASE", "http://172.19.1.85:80")


def query(kw, limit=60):
    url = (BASE + "/?search=" + urllib.parse.quote(kw) +
           "&json=1&path_column=1&size_column=1&c=100")
    with urllib.request.urlopen(url, timeout=15) as r:
        d = json.loads(r.read().decode("utf-8", "replace"))
    out = []
    for it in d.get("results", [])[:limit]:
        p = it.get("path", "")
        n = it.get("name", "")
        full = (p.rstrip("\\/") + "\\" + n) if p else n
        out.append((full, it.get("size", "")))
    return d.get("totalResults", 0), out


if __name__ == "__main__":
    for kw in sys.argv[1:]:
        total, rows = query(kw)
        print("### %s  (total=%s)" % (kw, total))
        for full, sz in rows:
            print("   %s  %s" % (full, sz))
