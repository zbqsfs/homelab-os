"""Manual opt-in. This service has no routes on HA's main HTTP server."""
import os
import ssl
import stat
from time import time

from .policy import parse, require

FILES = ("policy.json", "ca.pem", "chain.pem", "key.pem")


def stamp(folder):
    parent = folder.lstat()
    require(stat.S_ISDIR(parent.st_mode) and not folder.is_symlink() and
            parent.st_uid == os.geteuid() and stat.S_IMODE(parent.st_mode) == 0o700)
    result = []
    for name in FILES:
        s = (folder / name).lstat()
        require(stat.S_ISREG(s.st_mode) and stat.S_IMODE(s.st_mode) == 0o600 and
                s.st_nlink == 1 and s.st_uid == parent.st_uid and 0 < s.st_size <= 65536)
        result.append((s.st_dev, s.st_ino, s.st_ctime_ns, s.st_size))
    return result


def handshake(server, dns_name, ca):
    """Verify our own chain, private trust root, hostname and key without a socket."""
    client = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    client.minimum_version = ssl.TLSVersion.TLSv1_2
    client.hostname_checks_common_name = False
    client.load_verify_locations(cafile=ca)
    require(len(client.get_ca_certs()) == 1)
    a, b = ssl.MemoryBIO(), ssl.MemoryBIO()
    left = client.wrap_bio(a, b, server_hostname=dns_name)
    right = server.wrap_bio(b, a, server_side=True)
    for _ in range(16):
        success = 0
        for stream in (left, right):
            try:
                stream.do_handshake()
                success += 1
            except ssl.SSLWantReadError:
                pass
        if success == 2:
            return
    raise ValueError("certificate verification failed")


def prepare(folder):
    if not folder.exists():
        return None
    path = folder / FILES[0]
    require(not folder.is_symlink() and not path.is_symlink())
    if not path.exists():
        return None
    require(path.is_file() and path.stat().st_size <= 65536)
    raw = path.read_bytes()
    config = parse(raw, time())
    if config is None:
        return None
    identity = stamp(folder)
    server = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    server.minimum_version = ssl.TLSVersion.TLSv1_2
    server.set_alpn_protocols(["http/1.1"])
    server.load_cert_chain(folder / "chain.pem", folder / "key.pem", password=lambda: b"")

    def check_name(_ssl, name, _ctx):
        if name != config["host"]:
            return ssl.ALERT_DESCRIPTION_UNRECOGNIZED_NAME
        return None

    server.sni_callback = check_name
    handshake(server, config["host"], folder / "ca.pem")
    require(stamp(folder) == identity and raw == path.read_bytes())
    return config, identity, server
