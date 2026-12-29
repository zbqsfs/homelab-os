"""Synthetic two-stack forwarding drill. The parent creates a fresh network namespace."""
import json
import os
from pathlib import Path
import re
import select
import socket
import subprocess as sp
import sys
import time
from contextlib import ExitStack

SCRIPT = str(Path(__file__).resolve())
LAN = ("192.0.2.10", "2001:db8:1::10")
OTHER = ("192.0.2.11", "2001:db8:1::11")
PEER = ("198.51.100.2", "2001:db8:2::2")
PORT = 27973


def command(*args, data=None):
    return sp.run(args, check=True, capture_output=True, text=True, input=data, timeout=8).stdout


def server():
    sockets = []
    for i, addr in enumerate(PEER):
        s = socket.socket([socket.AF_INET, socket.AF_INET6][i], socket.SOCK_DGRAM)
        s.bind((addr, PORT))
        sockets.append(s)
    print("ready", flush=True)
    while True:
        for s in select.select(sockets, [], [])[0]:
            buf, dest = s.recvfrom(1600)
            s.sendto(buf, dest)


def client():
    mode = sys.argv[2]
    for i, addr in enumerate(PEER):
        with socket.socket([socket.AF_INET, socket.AF_INET6][i], socket.SOCK_DGRAM) as s:
            s.settimeout(.32)
            s.bind(((OTHER if mode == "other" else LAN)[i], 0))
            s.connect((addr, PORT))
            for n in range(120 if mode == "burst" else 1):
                s.send(n.to_bytes(2, "big") + bytes(1190))
            if mode == "burst":
                continue
            try:
                assert len(s.recv(1600)) == 1192
                assert mode != "deny", (mode, addr, "unexpected reply")
            except TimeoutError:
                assert mode == "deny", (mode, addr, "timeout")


def close(process):
    if process.poll() is None:
        process.terminate()
    process.wait(3)


def worker(stack, *cmd):
    proc = sp.Popen(cmd, stdout=sp.PIPE, text=True)
    stack.callback(close, proc)
    if not select.select([proc.stdout], [], [], 4)[0] or proc.stdout.readline().strip() != "ready":
        raise RuntimeError("isolated worker failed to start")
    return proc


def lab(stack, ctl):
    # Refuse to configure any namespace shared with the caller or any live link.
    parent = os.readlink("/proc/self/fd/" + sys.argv[3])
    if os.readlink("/proc/self/ns/net") == parent:
        raise RuntimeError("requires a new namespace")
    if os.geteuid() != 0 or socket.if_nameindex() != [(1,"lo")] or command("nft","list","tables").strip():
        raise RuntimeError("expected a blank, private network")
    for file in ("ipv4/ip_forward", "ipv6/conf/all/forwarding", "ipv6/conf/default/forwarding"):
        Path("/proc/sys/net", file).write_text("1\n")

    def make_side(name, gw, pair):
        owner = worker(stack, "unshare", "-n", sys.executable, "-u", "-c",
                       "import time;print('ready');time.sleep(100)")
        enter = ["nsenter", "-t", str(owner.pid), "-n"]
        command("ip", "link", "add", name, "type", "veth", "peer", "name", "end")
        command("ip", "link", "set", "end", "netns", str(owner.pid))
        command("ip", "link", "set", name, "up")
        if name == "hl-lan":
            command(*enter, "ip","link","set","end","address","02:00:00:00:00:a1")
        command(*enter, "ip", "link", "set", "end", "up")
        for i in range(2):
            family = ["-4","-6"][i]
            suffix = ["/24","/64"][i]
            flags = ["nodad"] if i else []
            command("ip",family,"addr","add",gw[i]+suffix,"dev",name,*flags)
            command(*enter,"ip",family,"addr","add",pair[i]+suffix,"dev","end",*flags)
            if name=="hl-lan":
                command(*enter,"ip",family,"addr","add",OTHER[i]+suffix,"dev","end",*flags)
            command(*enter,"ip",family,"route","add","default","via",gw[i],"dev","end")
        return enter

    left=make_side("hl-lan", ("192.0.2.1","2001:db8:1::1"), LAN)
    right=make_side("hl-wan", ("198.51.100.1","2001:db8:2::1"), PEER)
    worker(stack,*right,sys.executable,SCRIPT,"server")
    time.sleep(2.2)  # allow IPv6 link-local DAD to complete
    def check(mode):
        command(*left,sys.executable,SCRIPT,"client",mode)
    check("allow")
    print("PASS dual-stack baseline, no uplinks",flush=True)
    for action, options in [
        ("pause",{}),("quota",{"quotaGB":1,"usedBytes":1000000000}),
        ("schedule",{"weeklyMask":[16777215]*7}),("isolate",{"role":"iot"}),
        ("upload",{"mbps":1}),("download",{"mbps":1})
    ]:
        request=dict(mac="02:00:00:00:00:a1",ipv4=LAN[0],ipv6=LAN[1],
                     online=True,protected=["02:00:00:00:00:b1"],action=action,
                     seconds=3 if action=="pause" else 20,**options)
        plan=json.loads(command(ctl,"network-plan",data=json.dumps(request)))
        table=plan["table"]
        assert re.fullmatch("hl_lab_[a-f0-9]{16}",table) and not plan["production"]
        command("nft","-c","-f","-",data=plan["rules"])
        command("nft","-f","-",data=plan["rules"])
        if "mbps" in options:
            check("burst")
        else:
            check("deny")
        check("other")
        rules=json.loads(command("nft","-j","list","table","inet",table))["nftables"]
        counts=[item["counter"]["packets"] for row in rules if "rule" in row
                for item in row["rule"]["expr"] if "counter" in item]
        assert len([n for n in counts if n>0])>=2, counts
        if action=="pause":
            time.sleep(3.1)
            check("allow")
            print("PASS kernel timeout restored client before cleanup",flush=True)
        command("nft","delete","table","inet",table)
        assert command("nft","list","tables").strip()==""
        check("allow")
        print("PASS",action,"drop counters",counts,"other IP allowed; removed and restored",flush=True)


if __name__ == "__main__":
    try:
        if len(sys.argv)==2 and sys.argv[1]=="server":
            server()
        elif len(sys.argv)==3 and sys.argv[1]=="client":
            client()
        elif len(sys.argv)==4 and sys.argv[1]=="--isolated":
            with ExitStack() as scope:
                lab(scope,sys.argv[2])
        elif len(sys.argv)==2:
            parent=os.open("/proc/self/ns/net",os.O_RDONLY)
            sp.run(["unshare","-Urn",sys.executable,SCRIPT,"--isolated",str(Path(sys.argv[1]).resolve()),str(parent)],pass_fds=(parent,),check=True)
        else:
            raise SystemExit("usage: python3 scripts/observe-network-test.py PATH-TO-HLOPS")
    except sp.CalledProcessError as exc:
        if exc.stderr:
            print(exc.stderr,file=sys.stderr)
        raise
