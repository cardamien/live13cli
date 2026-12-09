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


class StreamingAndEdgeCasesTest(SocketCase):
    """End-to-end watch streaming, update_display fallback, MAX_LINE and bad-json."""

    def test_watch_streams_events_and_cleans_up_on_close(self):
        self.start()
        c = self.connect()
        c.send(b'{"cmd":"watch","args":{"subs":[{"path":"live_set","prop":"tempo"}]}}\n')
        initial = self.read_lines(c)[0]
        self.assertTrue(initial["ok"], initial)
        self.assertEqual(initial["result"]["watching"][0]["value"], 120.0)
        self.assertTrue(self.surface.lcli_alive(self.surface._conns[0]))

        self.surface.song().tempo = 135.0
        ev = self.read_lines(c)[0]
        self.assertEqual(ev["event"], "change")
        self.assertEqual(ev["value"], 135.0)

        c.close()
        self.pump(3)
        self.assertEqual(self.surface._conns, [])
        self.assertEqual(self.surface.song()._tempo_listeners, [])

    def test_update_display_pumps_when_timer_is_unavailable(self):
        self.start()
        self.surface._timer = None
        c = self.connect()
        c.send(b'{"cmd":"ping"}\n')
        buf = b""
        for _ in range(10):
            self.surface.update_display()
            try:
                chunk = c.recv(65536)
                if chunk:
                    buf += chunk
                    if b"\n" in buf:
                        break
            except BlockingIOError:
                pass
        self.assertTrue(json.loads(buf)["ok"])

    def test_bad_json_replies_error_and_keeps_connection_usable(self):
        self.start()
        c = self.connect()
        c.send(b'{bad json\n{"cmd":"ping"}\n')
        replies = self.read_lines(c, want=2)
        self.assertEqual(replies[0]["error"], "bad-json")
        self.assertTrue(replies[1]["ok"])

    def test_line_without_newline_over_max_line_replies_too_long(self):
        self.start()
        c = self.connect()
        self.pump(2)
        with mock.patch.object(T, "MAX_LINE", 1024):
            c.send(b"a" * 2048)
            replies = self.read_lines(c)
        self.assertEqual(replies[0]["error"], "too-long")


class TransportReliabilityTest(SocketCase):
    """Phase 2A: B1, B4, S1, S2, S3."""

    def test_flush_stops_when_send_accepts_nothing(self):  # B1
        class Stuck(object):
            calls = 0

            def send(self, data):
                Stuck.calls += 1
                if Stuck.calls > 1000:
                    raise RuntimeError("_flush spun on send() == 0")
                return 0

            def close(self):
                pass

        self.start()
        conn = T._Conn(Stuck())
        conn.outbuf = b"hello\n"
        self.surface._conns.append(conn)
        self.surface._flush(conn)
        self.assertEqual(Stuck.calls, 1)
        self.assertNotIn(conn, self.surface._conns)

    def test_tick_budget_ignores_a_backward_wall_clock(self):  # B4
        import itertools
        self.start()
        ran = []
        handlers.COMMANDS["slow"] = lambda surface, args: (ran.append(1), time.sleep(0.005))[0] or 1
        self.addCleanup(handlers.COMMANDS.pop, "slow", None)
        c = self.connect()
        self.pump(1)
        c.send(b'{"cmd":"slow"}\n' * 5)
        time.sleep(0.02)
        backwards = itertools.count(1e9, -3600.0)  # every read is an hour earlier
        with mock.patch.object(T, "TICK_BUDGET_S", 0.001), \
                mock.patch.object(T.time, "time", side_effect=lambda: next(backwards)):
            self.pump(1)
        self.assertEqual(len(ran), 1, "the budget must stop new requests after the first")

    def test_a_terminated_line_over_max_line_is_refused(self):  # S1
        self.start()
        seen = []
        handlers.COMMANDS["echo"] = lambda surface, args: seen.append(args) or "ran"
        self.addCleanup(handlers.COMMANDS.pop, "echo", None)
        c = self.connect()
        self.pump(2)
        req = json.dumps({"cmd": "echo", "args": {"pad": "p" * 2048}}).encode() + b"\n"
        with mock.patch.object(T, "MAX_LINE", 1024):
            c.send(req)
            replies = self.read_lines(c)
        self.assertEqual(replies[0]["error"], "too-long")
        self.assertEqual(seen, [])

    def test_an_overlong_tail_after_complete_lines_is_refused_in_order(self):  # S1
        self.start()
        c = self.connect()
        self.pump(2)
        with mock.patch.object(T, "MAX_LINE", 1024):
            c.send(b'{"cmd":"ping"}\n' + b"a" * 2048)
            replies = self.read_lines(c, want=2)
        self.assertEqual(len(replies), 2, replies)
        self.assertTrue(replies[0]["ok"], replies)
        self.assertEqual(replies[1]["error"], "too-long")

    def test_a_busy_client_does_not_starve_the_others(self):  # S2
        self.start()
        handlers.COMMANDS["slow"] = lambda surface, args: time.sleep(0.005) or 1
        self.addCleanup(handlers.COMMANDS.pop, "slow", None)
        busy, other = self.connect(), self.connect()
        busy.send(b'{"cmd":"slow"}\n' * 50)
        other.send(b'{"cmd":"ping"}\n')
        time.sleep(0.02)
        got = b""
        with mock.patch.object(T, "TICK_BUDGET_S", 0.001):
            for _ in range(4):
                self.pump(1)
                try:
                    got += other.recv(65536)
                except BlockingIOError:
                    pass
        self.assertIn(b'"ok": true', got)

    def test_lcli_send_refuses_a_closing_connection(self):  # S3
        self.start()
        self.connect()
        self.pump(2)
        conn = self.surface._conns[0]
        self.assertTrue(self.surface.lcli_send(conn, {"event": "x"}))
        conn.closing = True
        before = conn.outbuf
        self.assertFalse(self.surface.lcli_send(conn, {"event": "y"}))
        self.assertEqual(conn.outbuf, before)

    def test_lcli_send_reports_a_connection_its_flush_dropped(self):  # S3
        self.start()
        self.connect()
        self.pump(2)
        conn = self.surface._conns[0]
        conn.sock.close()  # send() now fails: _flush drops the connection
        self.assertFalse(self.surface.lcli_send(conn, {"event": "x"}))
        self.assertNotIn(conn, self.surface._conns)

    def test_a_non_object_request_is_bad_json_without_a_traceback(self):  # S3
        self.start()
        c = self.connect()
        c.send(b'[]\n123\nnull\n"ping"\n')
        replies = self.read_lines(c, want=4)
        self.assertEqual([r["error"] for r in replies], ["bad-json"] * 4)
        self.assertFalse(os.path.exists(os.path.join(self.dir, "errors.log")))

    def test_the_connection_is_not_pinned_after_its_request(self):  # S3
        self.start()
        c = self.connect()
        c.send(b'{"cmd":"ping"}\n')
        self.assertTrue(self.read_lines(c)[0]["ok"])
        self.assertIsNone(getattr(self.surface, "lcli_conn", None))

    def test_teardown_leaves_a_symlink_in_place_of_the_socket(self):  # S3
        self.start()
        target = os.path.join(self.dir, "elsewhere.sock")
        os.rename(T.SOCK_PATH, target)
        os.symlink(target, T.SOCK_PATH)  # os.stat would follow it to the same inode
        self.surface.disconnect()
        self.assertTrue(os.path.islink(T.SOCK_PATH))


class _FastSock(object):
    """Never has input; accepts at most `per_send` bytes per send()."""

    def __init__(self, per_send=1 << 30):
        self.per_send = per_send
        self.sent = 0

    def recv(self, n):
        raise BlockingIOError()

    def send(self, data):
        n = min(len(data), self.per_send)
        self.sent += n
        return n

    def close(self):
        pass


class BufferCostTest(SocketCase):
    """Phase 3A (B2): buffer work stays linear in the bytes moved."""

    def test_pipelined_lines_are_split_in_linear_time(self):
        self.start()
        conn = T._Conn(_FastSock())
        n = 200000
        conn.inbuf = b'{"cmd":"ping"}\n' * n  # 3 MB of pipelined requests
        self.surface._conns.append(conn)
        handled = []
        with mock.patch.object(T, "TICK_BUDGET_S", 600), \
                mock.patch.object(self.surface, "_handle", lambda line, c: handled.append(1) or {"ok": True}):
            t0 = time.monotonic()
            self.surface._poll()
            took = time.monotonic() - t0
        self.assertEqual(len(handled), n)
        self.assertEqual(len(conn.inbuf), 0)
        self.assertLess(took, 2.0, "splitting %d lines took %.2f s" % (n, took))

    def test_a_large_outbuf_drains_in_linear_time(self):
        self.start()
        sock = _FastSock(per_send=512)  # a slow reader: 512 bytes per send()
        conn = T._Conn(sock)
        size = 12 * 1024 * 1024
        conn.outbuf = b"x" * size
        t0 = time.monotonic()
        self.surface._flush(conn)
        took = time.monotonic() - t0
        self.assertEqual(sock.sent, size)
        self.assertEqual(len(conn.outbuf), 0)
        self.assertLess(took, 2.0, "draining %d bytes took %.2f s" % (size, took))

    def test_buffers_accept_bytes_and_stay_bytearrays(self):
        conn = T._Conn(_FastSock())
        conn.outbuf = b"abc"
        conn.inbuf = b"x\n"
        self.assertIsInstance(conn.outbuf, bytearray)
        self.assertIsInstance(conn.inbuf, bytearray)
        self.assertEqual(conn.outbuf, b"abc")


if __name__ == "__main__":
    unittest.main()
