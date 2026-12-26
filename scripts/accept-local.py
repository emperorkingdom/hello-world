"""Local-only V2bX CLI regression harness. Uses MIHOMO or SING_BOX and openssl. All nodes, traffic and users are synthetic."""

import hashlib
import http.server
import json
import os
import signal
import socket
import socketserver
import ssl
import subprocess as sp
import sys
import tempfile
import threading
import time
import urllib.parse
import uuid
from contextlib import ExitStack
from pathlib import Path

host = "127.0.0.1"
core = os.getenv("TEST_CORE", "sing")
assert core in ("sing", "xray")
target = host
vmess_security = os.getenv("TEST_VMESS_SECURITY", "auto")
assert vmess_security in ("auto", "aes-128-gcm")
vision = os.getenv("TEST_VISION") == "1"
protos = ["hysteria2", "vmess", "vless"]


def reserve(kind=socket.SOCK_STREAM):
    with socket.socket(socket.AF_INET, kind) as s:
        s.bind((host, 0))
        return s.getsockname()[1]


def start(server):
    threading.Thread(target=server.serve_forever, daemon=True).start()
    stack.callback(server.server_close)
    stack.callback(server.shutdown)
    return server.server_address[1]


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        self.request.settimeout(25)
        try:
            while data := self.request.recv(1024):
                self.request.sendall(data)
        except OSError:
            pass


class FixtureEcho(Echo):
    """Terminate the Xray test outbound locally. Never dial a destination."""

    def handle(self):
        c = self.request
        c.settimeout(5)
        if c.recv(3, socket.MSG_WAITALL) != bytes([5, 1, 0]):
            return
        c.sendall(bytes([5, 0]))
        if c.recv(10, socket.MSG_WAITALL) != bytes([5, 1, 0, 1]) + socket.inet_aton(
            target
        ) + echo.to_bytes(2, "big"):
            return
        c.sendall(
            bytes([5, 0, 0, 1]) + socket.inet_aton(host) + echo.to_bytes(2, "big")
        )
        super().handle()


class Panel(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        p = urllib.parse.urlsplit(self.path)
        ep = p.path.split("/")[-1]
        i = int(urllib.parse.parse_qs(p.query)["node_id"][0]) - 1
        assert 0 <= i < 3
        status = 200
        out = {}
        etag = None
        if ep == "config":
            out = dict(
                server_port=ports[i],
                host=host,
                server_name="localhost",
                tls=1,
                flow="xtls-rprx-vision" if vision and i == 2 else "",
                base_config=dict(pull_interval=5, push_interval=5),
                network="grpc" if i == 1 else "tcp",
                up_mbps=100,
                down_mbps=100,
            )
            if i == 1:
                out["networkSettings"] = {"serviceName": "localtest"}
        elif ep == "user":
            gone = removed.is_set()
            etag = '"gone"' if gone else '"all"'
            if self.headers.get("If-None-Match") == etag:
                status = 304
            else:
                out = dict(users=users[1:] if gone else users)
        elif ep == "alivelist":
            out = {"alive": {}}
        elif ep == "push":
            key = self.headers.get("Idempotency-Key")
            batch = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            with lock:
                # Commit before returning a synthetic error, exactly the
                # lost-ack case where a retry must not bill a second time.
                if (
                    not key
                    or not batch
                    or any(
                        uid not in {"1", "2"} or min(pair) < 0
                        for uid, pair in batch.items()
                    )
                ):
                    accounting_errors.append("invalid receipt")
                if (i, key) in receipts:
                    if receipts[i, key] != batch:
                        accounting_errors.append("same key, different charges")
                else:
                    receipts[i, key] = batch
                pushes[i].append((key, batch))
                if len(pushes[i]) == 1:
                    status = 503
            out = {"data": status == 200}
        elif ep == "alive":
            self.rfile.read(int(self.headers["Content-Length"]))
            out = {"data": True}
        else:
            status = 404
        body = json.dumps(out).encode() if status != 304 else b""
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        if etag:
            self.send_header("ETag", etag)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_POST = do_GET


def check(c, timeout=2):
    c.settimeout(timeout)
    msg = os.urandom(100)
    c.sendall(msg)
    if c.recv(len(msg), socket.MSG_WAITALL) != msg:
        raise OSError("closed")


def connect(i, timeout=2):
    c = socket.create_connection((host, socks[i]), 2)
    try:
        c.settimeout(timeout)
        c.sendall(bytes([5, 1, 0]))
        assert c.recv(2, socket.MSG_WAITALL) == bytes([5, 0])
        c.sendall(
            bytes([5, 1, 0, 1]) + socket.inet_aton(target) + echo.to_bytes(2, "big")
        )
        r = c.recv(4, socket.MSG_WAITALL)
        if len(r) < 4 or r[1]:
            raise OSError("denied")
        c.recv({1: 6, 4: 18}[r[3]], socket.MSG_WAITALL)
        check(c, timeout)
        return c
    except BaseException:
        c.close()
        raise


def wait_for(f, timeout=20):
    end = time.monotonic() + timeout
    while not f():
        if time.monotonic() > end:
            raise RuntimeError("timeout")
        time.sleep(0.07)


def stop(p):
    if p.poll() is None:
        p.terminate()
        try:
            p.wait(10)
        except sp.TimeoutExpired:
            p.kill()
            p.wait()


def spawn(args, log):
    p = sp.Popen(
        args,
        stdout=stack.enter_context(open(log, "wb")),
        stderr=sp.STDOUT,
        env=dict(
            os.environ,
            HOME=os.getcwd(),
            GOMEMLIMIT=os.getenv("GOMEMLIMIT", "384MiB"),
            GOMAXPROCS=os.getenv("GOMAXPROCS", "2"),
        ),
    )
    stack.callback(stop, p)
    return p


def client_command():
    sing = os.getenv("SING_BOX")
    if not sing:
        return [mihomo, "-d", tmp, "-f", tmp + "/client.yaml"]
    ins = []
    outs = []
    rules = []
    for x, y in zip(proxies, listeners):
        ins.append(
            dict(type="socks", tag=y["name"], listen=host, listen_port=y["port"])
        )
        o = dict(
            type=x["type"],
            tag=x["name"],
            server=host,
            server_port=x["port"],
            tls=dict(
                enabled=True,
                server_name="localhost",
                certificate_path=tmp + "/cert.pem",
            ),
        )
        if x["type"] == "hysteria2":
            o["password"] = x["password"]
        else:
            o["uuid"] = x["uuid"]
            if "flow" in x:
                o["flow"] = x["flow"]
            if x["type"] == "vmess":
                o.update(
                    security=vmess_security,
                    transport=dict(type="grpc", service_name="localtest"),
                )
        outs.append(o)
        rules.append(dict(inbound=[y["name"]], action="route", outbound=x["name"]))
    Path("client.json").write_text(
        json.dumps(
            dict(
                log=dict(level="warn"),
                inbounds=ins,
                outbounds=outs,
                route=dict(rules=rules),
            )
        )
    )
    return [sing, "run", "-c", tmp + "/client.json"]


if __name__ != "__main__":
    raise RuntimeError("Run this script directly")
if not __debug__:
    raise RuntimeError("Run with assertions enabled")
exe = str(Path(sys.argv[1]).resolve())
mihomo = os.getenv(
    "MIHOMO", "/Applications/Clash Verge.app/Contents/MacOS/verge-mihomo"
)
with tempfile.TemporaryDirectory() as tmp, ExitStack() as stack:
    os.chdir(tmp)
    tcp = []
    while len(tcp) < 8:
        port = reserve()
        if port not in tcp:
            tcp.append(port)
    ports = [reserve(socket.SOCK_DGRAM)] + tcp[:2]
    socks = tcp[2:]
    users = [
        dict(id=i + 1, uuid=str(uuid.uuid4()), speed_limit=0, device_limit=3)
        for i in range(2750)
    ]
    receipts = {}
    accounting_errors = []
    pushes = [[], [], []]
    lock = threading.Lock()
    removed = threading.Event()
    echo = start(socketserver.ThreadingTCPServer((target, 0), Echo))
    api = start(http.server.ThreadingHTTPServer((host, 0), Panel))
    sp.run(
        [
            "openssl",
            "req",
            "-x509",
            "-newkey",
            "rsa:2048",
            "-nodes",
            "-keyout",
            "key.pem",
            "-out",
            "cert.pem",
            "-subj",
            "/CN=localhost",
            "-addext",
            "subjectAltName=DNS:localhost,IP:127.0.0.1",
            "-days",
            "1",
        ],
        check=True,
        stderr=sp.DEVNULL,
    )
    fp = hashlib.sha256(
        ssl.PEM_cert_to_DER_cert(Path("cert.pem").read_text())
    ).hexdigest()
    nodes = []
    proxies = []
    listeners = []
    for i, t in enumerate(protos):
        nodes.append(
            dict(
                Core=core if i else t,
                ApiHost=f"http://{host}:{api}",
                ApiKey="synthetic",
                NodeID=i + 1,
                NodeType=t,
                Timeout=2,
                ListenIP=host,
                SendIP="0.0.0.0",
                CertConfig=dict(
                    CertMode="file",
                    CertDomain="localhost",
                    CertFile=tmp + "/cert.pem",
                    KeyFile=tmp + "/key.pem",
                ),
                TrafficStateDir=tmp + "/state",
            )
        )
        for j in range(2):
            name = t + str(j)
            x = dict(name=name, type=t, server=host, port=ports[i], fingerprint=fp)
            if i == 0:
                x.update(password=users[j]["uuid"], sni="localhost")
            else:
                x.update(uuid=users[j]["uuid"], tls=True, servername="localhost")
                if i == 2 and vision:
                    x.update(flow="xtls-rprx-vision")
                if i == 1:
                    x.update(
                        cipher=vmess_security,
                        alterId=0,
                        network="grpc",
                        **{"grpc-opts": {"grpc-service-name": "localtest"}},
                    )
            proxies.append(x)
            listeners.append(
                dict(
                    name="in" + name,
                    type="socks",
                    listen=host,
                    port=socks[i * 2 + j],
                    proxy=name,
                )
            )
    core_config = dict(Type=core, Log=dict(Level="error"))
    if core == "xray":
        # The default freedom outbound rejects private targets. Exercise
        # authentication and accounting using a local echo-only test double.
        fixture = start(socketserver.ThreadingTCPServer((host, 0), FixtureEcho))
        Path("out.json").write_text(
            json.dumps(
                [
                    dict(
                        tag="fixture",
                        protocol="socks",
                        settings=dict(address=host, port=fixture),
                    )
                ]
            )
        )
        Path("route.json").write_text(
            json.dumps(
                dict(
                    rules=[
                        dict(
                            type="field",
                            ip=[target + "/32"],
                            port=str(echo),
                            outboundTag="fixture",
                        )
                    ]
                )
            )
        )
        core_config.update(
            OutboundConfigPath=tmp + "/out.json", RouteConfigPath=tmp + "/route.json"
        )
    Path("server.json").write_text(
        json.dumps(
            dict(
                Log=dict(Level="info"),
                Cores=[
                    core_config,
                    dict(Type="hysteria2", Log=dict(Level="error")),
                ],
                Nodes=nodes,
            )
        )
    )
    Path("client.yaml").write_text(
        json.dumps(
            dict(
                proxies=proxies,
                listeners=listeners,
                rules=["MATCH,REJECT"],
                **{"log-level": "warning", "geo-auto-update": False},
            )
        )
    )
    print(
        "client",
        "sing-box" if os.getenv("SING_BOX") else "mihomo",
        "VMess security",
        vmess_security,
        "vmess/vless core",
        core,
        "vision",
        vision,
    )
    try:
        p = spawn([exe, "server", "-c", tmp + "/server.json", "-w=false"], "server.log")
        wait_for(
            lambda: (
                p.poll() is not None
                or "Nodes started" in Path("server.log").read_text()
            )
        )
        assert p.poll() is None
        print(
            "startup 3 protocols, loaded",
            Path("server.log").read_text().count("Added 2750 new users"),
            flush=True,
        )
        assert Path("server.log").read_text().count("Added 2750 new users") == 3
        m = spawn(client_command(), "client.log")
        time.sleep(1)
        assert m.poll() is None, "client exited"
        cs = []
        for i in range(6):
            c = connect(i)
            stack.callback(c.close)
            cs.append(c)
        print("all six connected", flush=True)
        t0 = time.monotonic()
        removed.set()
        closed = {}
        while time.monotonic() - t0 < 12:
            for i, c in enumerate(cs):
                if i in closed:
                    continue
                try:
                    check(c)
                except socket.timeout:
                    raise AssertionError(
                        "active connection timed out, closure unconfirmed"
                    )
                except OSError:
                    assert i % 2 == 0, ("valid user interrupted", i)
                    closed[i] = round(time.monotonic() - t0, 2)
            time.sleep(0.15)
        for i, t in enumerate(protos):
            assert 2 * i in closed, (t, "old connection alive")
            try:
                c = connect(i * 2, timeout=12)
            except socket.timeout:
                raise AssertionError("revoked client timed out, denial unconfirmed")
            except OSError:
                pass
            else:
                c.close()
                raise AssertionError("revoked user reconnected")
            connect(i * 2 + 1).close()
            with lock:
                seq = pushes[i][:]
            assert len(seq) >= 2 and seq[0][0] and seq[0] == seq[1], (
                t,
                "retry failed",
                len(seq),
            )
            assert any("1" in data for key, data in seq) and any(
                "2" in data for key, data in seq
            )
            print(
                t,
                "expired closed in",
                closed[2 * i],
                "s, new denied, valid existing/new OK, 503 retry same key+rows OK",
                flush=True,
            )
        p.send_signal(signal.SIGHUP)
        wait_for(lambda: "Nodes restarted" in Path("server.log").read_text())
        time.sleep(0.4)
        for i in (1, 2, 0):
            started = time.monotonic()
            for attempt in range(6):
                try:
                    connect(i * 2 + 1).close()
                    break
                except OSError as err:
                    print("reload pooled", protos[i], attempt + 1, err)
                    time.sleep(0.5)
            else:
                raise RuntimeError(protos[i] + " pooled client did not recover")
            print("reload", protos[i], round(time.monotonic() - started, 2), "s")
        stop(m)
        m = spawn(client_command(), "fresh.log")
        time.sleep(1)
        assert m.poll() is None, "client exited"
        for i in range(3):
            connect(i * 2 + 1).close()
            try:
                c = connect(i * 2, timeout=12)
            except socket.timeout:
                raise AssertionError("fresh authentication timed out")
            except OSError as error:
                print("fresh revoked", protos[i], str(error))
            else:
                c.close()
                raise AssertionError("revoked user returned after reload")
        print("fresh client after reload, valid allowed and revoked denied PASS")
        stop(p)
        assert p.returncode == 0, p.returncode
        assert not list(Path("state").glob("pending-*.json"))
        assert not accounting_errors, accounting_errors

        def total(batch):
            return sum(sum(pair) for pair in batch.values())

        for i, seq in enumerate(pushes):
            accepted = [batch for (node, _), batch in receipts.items() if node == i]
            assert len(seq) == len(accepted) + 1
            sent = sum(total(batch) for _, batch in seq)
            assert sent - sum(map(total, accepted)) == total(seq[0][1]) > 0
        print("mock panel: one duplicate excluded per node, all new receipts retained")
        print("reload, shutdown, pending cleanup PASS")
    except BaseException:
        for log in ["server.log", "client.log", "fresh.log"]:
            if Path(log).exists():
                print(Path(log).read_text()[-1300:])
        raise
