# Tests of the socket transport in __init__.py: real Unix sockets, Live's timer replaced
# by calling _pump() by hand. Each class names the audit finding it pins.
import json
import os
import socket
import stat
import sys
import time
import unittest
from unittest import mock

import support  # first: puts the Live stand-ins on sys.path
import Live
import Live13CLI as T
from support import handlers, new_dir


def read_text(path):
    with open(path) as f:
        return f.read()


class SocketCase(unittest.TestCase):
    """A Live13CLI instance on its own socket folder."""

    def setUp(self):
        self.dir = new_dir()
        self.addCleanup(self._rm, self.dir)
        self.patches = [mock.patch.object(T, "SOCK_DIR", self.dir),
                        mock.patch.object(T, "SOCK_PATH", os.path.join(self.dir, "live.sock"))]
        for p in self.patches:
            p.start()
            self.addCleanup(p.stop)
        self.clients = []
        self.surface = None

    @staticmethod
    def _rm(path):
        import shutil
        shutil.rmtree(path, True)

    def start(self):
        self.surface = T.Live13CLI(Live.Song.Song())
        self.addCleanup(self.stop)
        return self.surface

    def stop(self):
        for c in self.clients:
            try:
                c.close()
            except OSError:
                pass
        if self.surface is not None and self.surface._server is not None:
            self.surface.disconnect()

    def connect(self):
        c = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        c.connect(T.SOCK_PATH)
        c.setblocking(False)
        self.clients.append(c)
        return c

    def pump(self, n=1):
        for _ in range(n):
            self.surface._pump()

    def read_lines(self, c, pumps=50, want=1):
        buf = b""
        for _ in range(pumps):
            self.pump()
            try:
                chunk = c.recv(1 << 20)
                if not chunk:
                    break
                buf += chunk
            except BlockingIOError:
                pass
            if buf.count(b"\n") >= want:
                break
        return [json.loads(x) for x in buf.split(b"\n") if x]


class ConnectionLimitsTest(SocketCase):
    """Finding 5: connection cap, idle drop, non-blocking farewell."""

    def test_the_17th_connection_is_answered_busy_and_closed(self):
        self.start()
        clients = [self.connect() for _ in range(T.MAX_CONNS + 4)]
        self.pump(3)
        self.assertEqual(len(self.surface._conns), T.MAX_CONNS)
        replies = [self.read_lines(c, pumps=2) for c in clients[T.MAX_CONNS:]]
        self.assertTrue(all(r and r[0]["error"] == "busy" for r in replies), replies)
        # the first 16 still work
        clients[0].send(b'{"cmd":"ping"}\n')
        self.assertTrue(self.read_lines(clients[0])[0]["ok"])

    def test_a_closed_connection_frees_a_slot(self):
        self.start()
        clients = [self.connect() for _ in range(T.MAX_CONNS)]
        self.pump(2)
        clients[0].close()
        self.pump(3)
        late = self.connect()
        late.send(b'{"cmd":"ping"}\n')
        self.assertTrue(self.read_lines(late)[0]["ok"])

    def test_idle_connection_is_dropped_but_a_watch_is_kept(self):
        self.start()
        idle, watcher = self.connect(), self.connect()
        self.pump(2)
        self.assertEqual(len(self.surface._conns), 2)
        self.surface._conns[1].streaming = True  # what a watch sets
        with mock.patch.object(T, "IDLE_S", 0.05):
            time.sleep(0.1)
            self.pump(2)
        self.assertEqual(len(self.surface._conns), 1)
        self.assertTrue(self.surface._conns[0].streaming)

    def test_teardown_does_not_wait_for_idle_clients(self):
        self.start()
        for _ in range(40):
            self.connect()
        t0 = time.monotonic()
        self.surface.disconnect()
        took = time.monotonic() - t0
        self.assertLess(took, 1.0, "disconnect took %.1f s" % took)

    def test_teardown_still_answers_a_received_request_with_restarting(self):
        self.start()
        c = self.connect()
        c.send(b'{"cmd":"ping"}\n')
        time.sleep(0.05)
        self.surface.disconnect()
        data = b""
        try:
            data = c.recv(65536)
        except BlockingIOError:
            pass
        self.assertEqual(json.loads(data)["error"], "restarting")


class BufferCapsTest(SocketCase):
    """Finding 6: bounded buffers."""

    def test_pile_of_complete_lines_stops_being_read(self):
        self.start()
        c = self.connect()
        self.pump(2)
        line = b'{"cmd":"ping"}\n'
        block = line * (1 << 18)  # about 4 MB of requests per push
        peak = 0
        deadline = time.time() + 3
        with mock.patch.object(T, "BUF_CAP", 2 * 1024 * 1024):
            while time.time() < deadline:
                try:
                    c.send(block)
                except BlockingIOError:
                    pass
                self.pump()
                for conn in self.surface._conns:
                    peak = max(peak, len(conn.inbuf) + len(conn.outbuf))
        # the cap plus at most what one pump may still read
        self.assertLessEqual(peak, 2 * 1024 * 1024 + T.READ_PER_PUMP + 65536, peak)

    def test_read_per_pump_is_bounded(self):
        class Endless(object):  # a client that always has 64 KB more to say, no newline
            def recv(self, n):
                return b"y" * 65536

        self.start()
        conn = T._Conn(Endless())
        self.surface._read(conn)
        self.assertFalse(conn.closing)
        self.assertLessEqual(len(conn.inbuf), T.READ_PER_PUMP + 65536)
        self.assertGreater(len(conn.inbuf), 0)

    def test_an_outbuf_that_stays_over_the_cap_closes_the_connection(self):
        self.start()
        c = self.connect()
        self.pump(2)
        conn = self.surface._conns[0]
        conn.outbuf = b"x" * (T.BUF_CAP + 24 * 1024 * 1024)  # the client never reads
        self.surface._flush(conn)
        self.assertNotIn(conn, self.surface._conns)

    def test_a_large_reply_and_a_large_request_still_work(self):
        self.start()
        handlers.COMMANDS["big"] = lambda surface, args: "x" * 3000000
        handlers.COMMANDS["size"] = lambda surface, args: len(args["pad"])
        self.addCleanup(handlers.COMMANDS.pop, "big", None)
        self.addCleanup(handlers.COMMANDS.pop, "size", None)
        c = self.connect()
        c.send(b'{"cmd":"big"}\n')
        reply = self.read_lines(c, pumps=400)[0]
        self.assertEqual(len(reply["result"]), 3000000)
        req = json.dumps({"cmd": "size", "args": {"pad": "p" * 3000000}}).encode() + b"\n"
        sent = 0
        reply = None
        for _ in range(2000):
            if sent < len(req):
                try:
                    sent += c.send(req[sent:sent + (1 << 20)])
                except BlockingIOError:
                    pass
            self.pump()
            try:
                data = c.recv(65536)
                if data:
                    reply = json.loads(data)
                    break
            except BlockingIOError:
                pass
        self.assertEqual(reply["result"], 3000000)


class SocketSetupTest(SocketCase):
    """Finding 8: folder, umask, existing path, peer uid, log files."""

    def test_the_folder_is_created_and_made_private(self):
        sub = os.path.join(self.dir, "a", "b")
        with mock.patch.object(T, "SOCK_DIR", sub), mock.patch.object(T, "SOCK_PATH", os.path.join(sub, "s")):
            self.start()
            self.assertEqual(stat.S_IMODE(os.stat(sub).st_mode), 0o700)
            self.assertEqual(stat.S_IMODE(os.stat(os.path.join(sub, "s")).st_mode), 0o600)
            self.surface.disconnect()

    def test_an_existing_loose_folder_is_tightened(self):
        os.chmod(self.dir, 0o755)
        self.start()
        self.assertEqual(stat.S_IMODE(os.stat(self.dir).st_mode), 0o700)

    def test_a_symlinked_folder_is_refused(self):
        real = new_dir()
        self.addCleanup(self._rm, real)
        link = os.path.join(self.dir, "link")
        os.symlink(real, link)
        with mock.patch.object(T, "SOCK_DIR", link), mock.patch.object(T, "SOCK_PATH", os.path.join(link, "s")):
            self.start()
            self.assertIsNone(self.surface._server)
            self.assertTrue(any("could not start" in m and "symlink" in m for m in self.surface.logged), self.surface.logged)
            self.assertEqual(os.listdir(real), [])

    def test_a_folder_owned_by_someone_else_is_refused(self):
        with mock.patch.object(T.os, "getuid", return_value=os.getuid() + 1):
            self.start()
        self.assertIsNone(self.surface._server)
        self.assertTrue(any("not owned" in m for m in self.surface.logged), self.surface.logged)

    def test_the_socket_is_bound_under_umask_077_and_umask_is_restored(self):
        old = os.umask(0o022)
        self.addCleanup(os.umask, old)
        seen = []
        real_bind = socket.socket.bind

        class Spy(socket.socket):
            def bind(self, addr):
                cur = os.umask(0o000)
                os.umask(cur)
                seen.append(cur)
                return real_bind(self, addr)

        with mock.patch.object(T.socket, "socket", Spy):
            self.start()
        self.assertEqual(seen, [0o077])
        cur = os.umask(0o022)
        self.assertEqual(cur, 0o022)

    def test_only_a_socket_is_unlinked(self):
        with open(T.SOCK_PATH, "w") as f:
            f.write("precious")
        self.start()
        self.assertIsNone(self.surface._server)
        self.assertTrue(any("not a socket" in m for m in self.surface.logged), self.surface.logged)
        self.assertEqual(read_text(T.SOCK_PATH), "precious")

    def test_a_stale_socket_is_replaced(self):
        stale = socket.socket(socket.AF_UNIX)
        stale.bind(T.SOCK_PATH)
        stale.close()
        self.start()
        c = self.connect()
        c.send(b'{"cmd":"ping"}\n')
        self.assertTrue(self.read_lines(c)[0]["ok"])

    def test_peer_uid_with_a_real_socket_pair(self):
        if sys.platform != "darwin":
            self.skipTest("xucred layout is macOS")
        a, b = socket.socketpair()
        self.addCleanup(a.close)
        self.addCleanup(b.close)
        self.assertEqual(T._peer_uid(a), os.getuid())
        raw = a.getsockopt(0, 0x001, 76)  # struct xucred, sys/ucred.h
        self.assertEqual(len(raw), 76)
        self.assertEqual(int.from_bytes(raw[0:4], sys.byteorder), 0)  # cr_version = XUCRED_VERSION
        self.assertEqual(int.from_bytes(raw[4:8], sys.byteorder), os.getuid())  # cr_uid

    def test_peer_uid_of_an_accepted_connection(self):
        self.start()
        c = self.connect()
        self.pump(2)
        self.assertEqual(T._peer_uid(self.surface._conns[0].sock), os.getuid())
        self.assertEqual(T._peer_uid(c), os.getuid())

    def test_a_connection_from_another_uid_is_closed(self):
        self.start()
        with mock.patch.object(T, "_peer_uid", return_value=os.getuid() + 1):
            c = self.connect()
            self.pump(2)
        self.assertEqual(self.surface._conns, [])
        c.setblocking(True)
        c.settimeout(2)
        self.assertEqual(c.recv(10), b"")

    def test_a_connection_whose_credentials_cannot_be_read_is_closed(self):
        self.start()
        with mock.patch.object(T, "_peer_uid", side_effect=OSError("no creds")):
            c = self.connect()
            self.pump(2)
        self.assertEqual(self.surface._conns, [])

    def test_logs_are_private_and_never_follow_a_symlink(self):
        self.start()
        self.surface._note("test", "hello")
        path = os.path.join(self.dir, "events.log")
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o600)
        self.assertIn("hello", read_text(path))
        os.chmod(path, 0o644)  # a log left by an older version
        self.surface._note("test", "again")
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o600)
        for name, write in (("events.log", lambda: self.surface._note("test", "pwned")),
                            ("errors.log", lambda: self.surface._note_error("test", ValueError("pwned")))):
            target = os.path.join(self.dir, "target-" + name)
            with open(target, "w") as f:
                f.write("untouched")
            link = os.path.join(self.dir, name)
            if os.path.lexists(link):
                os.unlink(link)
            os.symlink(target, link)
            write()
            self.assertEqual(read_text(target), "untouched", name)


class ReloadTest(SocketCase):
    """Finding 9: reload only when Live started with LIVE13CLI_DEV=1."""

    def ask(self, cmd):
        c = self.connect()
        c.send(json.dumps({"cmd": cmd}).encode() + b"\n")
        return self.read_lines(c)[0]

    def test_reload_is_refused_by_default(self):
        self.start()
        r = self.ask("reload")
        self.assertFalse(r["ok"], r)
        self.assertEqual(r["error"], "reload-disabled")
        self.assertIn("LIVE13CLI_DEV=1", r["message"])
        self.assertIs(self.ask("ping")["result"]["reload"], False)

    def test_reload_works_with_the_variable_set_at_start(self):
        with mock.patch.dict(os.environ, {"LIVE13CLI_DEV": "1"}):
            self.start()
        r = self.ask("reload")
        self.assertTrue(r["ok"], r)
        self.assertIs(self.ask("ping")["result"]["reload"], True)

    def test_any_other_value_leaves_reload_off(self):
        with mock.patch.dict(os.environ, {"LIVE13CLI_DEV": "true"}):
            self.start()
        self.assertEqual(self.ask("reload")["error"], "reload-disabled")


if __name__ == "__main__":
    unittest.main()
