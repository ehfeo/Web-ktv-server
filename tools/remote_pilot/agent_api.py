# -*- coding: utf-8 -*-
"""RemoteOps Server Agent v2.3 小客户端（KTV 远端算力试点用）。

密码只从环境变量 AGENT_PWD 读取，不写入任何文件。
  set AGENT_PWD=xxxx
  python agent_api.py health
  python agent_api.py exec "<cmd>" [timeout]
  python agent_api.py script <file.ps1> [timeout]
  python agent_api.py ls <remotePath>
  python agent_api.py get <remotePath> [localPath]
  python agent_api.py put <localPath> <remotePath> [utf8|base64]
  python agent_api.py proc [nameFilter]
  python agent_api.py fail
"""
import base64
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

BASE = os.environ.get("AGENT_BASE", "http://172.19.1.85:8765")
PWD = os.environ.get("AGENT_PWD", "")


def call(path, data=None, method=None, timeout=120, content_type=None, raw=False):
    headers = {"X-Agent-Token": PWD}
    if content_type:
        headers["Content-Type"] = content_type
    if data is None and method is None:
        method = "GET"
    elif method is None:
        method = "POST"
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except Exception as e:
        return -1, str(e).encode("utf-8", "replace")


def show(status, body, raw=False):
    if raw:
        sys.stdout.buffer.write(body)
        print("\n[http %d, %d bytes]" % (status, len(body)), file=sys.stderr)
        return
    try:
        print(json.dumps(json.loads(body.decode("utf-8")), ensure_ascii=False, indent=2))
    except Exception:
        print(body.decode("utf-8", "replace"))
    print("[http %d]" % status)


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        return 1
    op = sys.argv[1].lower()
    if op == "health":
        s, b = call("/health", timeout=15)
        show(s, b)
    elif op == "fail":
        s, b = call("/fail", timeout=15)
        show(s, b)
    elif op == "exec":
        cmd = sys.argv[2]
        timeout = int(sys.argv[3]) if len(sys.argv) > 3 else 120
        body = json.dumps({"cmd": cmd, "shell": "cmd", "timeout": timeout}).encode("utf-8")
        s, b = call("/exec", body, timeout=timeout + 20, content_type="application/json")
        show(s, b)
    elif op == "execps":
        cmd = sys.argv[2]
        timeout = int(sys.argv[3]) if len(sys.argv) > 3 else 120
        body = json.dumps({"cmd": cmd, "shell": "powershell", "timeout": timeout}).encode("utf-8")
        s, b = call("/exec", body, timeout=timeout + 20, content_type="application/json")
        show(s, b)
    elif op == "script":
        path = sys.argv[2]
        timeout = int(sys.argv[3]) if len(sys.argv) > 3 else 180
        shell = sys.argv[4] if len(sys.argv) > 4 else "powershell"
        data = open(path, "rb").read()
        s, b = call("/script?shell=%s&timeout=%d" % (shell, timeout), data,
                    timeout=timeout + 30, content_type="application/octet-stream")
        show(s, b)
    elif op == "ls":
        s, b = call("/ls?path=" + urllib.parse.quote(sys.argv[2], safe=""), timeout=60)
        show(s, b)
    elif op == "get":
        s, b = call("/file?path=" + urllib.parse.quote(sys.argv[2], safe=""), timeout=180)
        if len(sys.argv) > 3:
            open(sys.argv[3], "wb").write(b)
            print("[http %d] saved %d bytes -> %s" % (s, len(b), sys.argv[3]))
        else:
            show(s, b)
    elif op == "put":
        local, remote = sys.argv[2], sys.argv[3]
        enc = sys.argv[4] if len(sys.argv) > 4 else "utf8"
        data = open(local, "rb").read()
        content = (data.decode("utf-8") if enc == "utf8"
                   else base64.b64encode(data).decode("ascii"))
        body = json.dumps({"path": remote, "encoding": enc, "content": content}).encode("utf-8")
        s, b = call("/file", body, timeout=180, content_type="application/json")
        show(s, b)
    elif op == "proc":
        q = "&name=" + urllib.parse.quote(sys.argv[2]) if len(sys.argv) > 2 else ""
        s, b = call("/process?" + q.lstrip("&"), timeout=60)
        show(s, b)
    else:
        print(__doc__)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
