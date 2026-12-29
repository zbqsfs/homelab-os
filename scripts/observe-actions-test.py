"""Exercise built operator binaries with temporary files and one loopback fake."""
import json
import os
import secrets
import subprocess
import sys
import tempfile
import threading
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path


def exercise(directory):
    key = secrets.token_hex()
    writes = []
    status = {"name":"test-only","all":["lab-A","lab-B"],"type":"Selector","now":"lab-A"}

    class Selector(BaseHTTPRequestHandler):
        def log_message(self,*args):
            pass

        def check(self):
            assert self.headers["Authorization"] == "Bearer " + key
            assert self.path == "/proxies/test-only"

        def do_GET(self):
            self.check()
            out = json.dumps(status).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(out)))
            self.end_headers()
            self.wfile.write(out)

        def do_PUT(self):
            self.check()
            body=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            assert set(body)=={"name"} and body["name"] in status["all"]
            status["now"]=body["name"]
            writes.append(body["name"])
            self.send_response(204)
            self.end_headers()

    with tempfile.TemporaryDirectory() as tmp, HTTPServer(("127.0.0.1",0), Selector) as mock:
        config = Path(tmp)/"operations.json"
        policy = {"version":1,"enabled":True,
                  "expiresAt":(datetime.now(timezone.utc)+timedelta(minutes=15)).isoformat(),
                  "targets":{"exit-lab":{"kind":"mihomo","id":"test-only",
                         "address":"127.0.0.1","port":mock.server_port,
                         "credential":"HL_MANAGED_MIHOMO_TOKEN","choices":status["all"]}}}
        config.write_text(json.dumps(policy))
        config.chmod(0o600)
        def run(action,*opts,ok=True):
            result=subprocess.run([directory/"hlops",action,"-dir",tmp,"-target","exit-lab",*opts],
                capture_output=True,timeout=8,env={"HL_MANAGED_MIHOMO_TOKEN":key})
            assert key.encode() not in result.stdout+result.stderr
            assert (result.returncode==0)==ok, (action,result.stderr)
            return json.loads(result.stdout) if ok else None
        thread=threading.Thread(target=mock.serve_forever,daemon=True)
        thread.start()
        try:
            assert run("check")["targets"]==1
            assert run("read")=="lab-A"
            plan=run("plan","-value","lab-B")
            run("apply","-value","lab-B","-confirm","incorrect",ok=False)
            assert not writes
            args=["-value","lab-B","-confirm",plan["token"]]
            assert run("apply",*args)["result"]=="verified"
            run("apply",*args,ok=False)
            undo=run("undo-plan","-confirm",plan["token"])
            assert undo["after"]=="lab-A"
            assert run("apply","-value","lab-A","-confirm",undo["token"])["result"]=="verified"
            assert writes==["lab-B","lab-A"] and len(run("audit")["history"])==2
            assert key not in (Path(tmp)/"operations-state.json").read_text()
            print("PASS isolated selector, wrong token, verified change, replay refusal, rollback and audit")
        finally:
            mock.shutdown()
            thread.join()

        with (Path(tmp)/"summary.json").open("w+") as summary:
            json.dump({"hours":[{"time":1767225600000,"upload":24,"download":48}],
                       "sources":dict.fromkeys("wan devices ips nav status ac pve nas ha version configs proxies connections".split(),"ok"),"services":2,"devices":5},summary)
            summary.seek(0)
            messages=[
                {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",
                    "capabilities":{},"clientInfo":{"name":"offline","version":"1"}}},
                {"jsonrpc":"2.0","method":"notifications/initialized"},
                {"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"household_summary","arguments":{}}},
                {"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"system","arguments":{}}}]
            result=subprocess.run(["sh","-c",'exec "$1" 3<"$2"',"offline",directory/"hl-brief",summary.name],
                capture_output=True,input="".join(json.dumps(x)+"\n" for x in messages),text=True,timeout=6)
            answers=[json.loads(s) for s in result.stdout.splitlines()]
            assert result.returncode==0 and len(answers)==3 and "uploadBytes" in str(answers[1]) and ("error" in answers[2] or answers[2]["result"]["isError"]),answers
            print("PASS local MCP export totals and rejection of unlisted tool")


if __name__ == "__main__":
    os.umask(0o077)
    exercise(Path(sys.argv[1]).resolve())
