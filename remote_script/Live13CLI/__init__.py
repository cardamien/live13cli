# Live13CLI Remote Script: a Unix socket that lets live13cli drive Live.
#
# Everything runs on Live's main thread: a Live.Base.Timer fires every
# PUMP_MS (idea from whybothercoding/ableton-mcp-server); each pump accepts
# waiting connections, reads what has arrived, runs complete requests within a
# time budget and writes replies, all with non-blocking sockets. update_display
# (about every 100 ms) is the fallback when the timer is unavailable.
# No threads: Live gives Python threads only short windows, which made a
# threaded server take about 600 ms per request (measured 2026-11-24).
#
# Command handling lives in handlers.py (handlers.run), so `live13cli reload`
# swaps all of it without restarting Live. Only this transport needs a restart.
from __future__ import absolute_import

import hashlib
import importlib
import json
import os
import socket
import stat
import struct
import sys
import time

import Live
from _Framework.ControlSurface import ControlSurface

from . import handlers

SOCK_PATH = os.environ.get("LIVE13CLI_SOCK") or os.path.expanduser(
    "~/Library/Application Support/live13cli/live.sock")
SOCK_DIR = os.path.dirname(SOCK_PATH)
PUMP_MS = 10
TICK_BUDGET_S = 0.02  # stop starting new requests after this much work in one pump
SCRIPT_FILES = ("__init__.py", "handlers.py")
MAX_LINE = 4 * 1024 * 1024
SEND_BUFFER = 4 * 1024 * 1024
MAX_CONNS = 16               # the 17th connection is accepted, answered "busy" and closed at once
IDLE_S = 300                 # a connection silent this long is dropped, unless it holds a watch
BUF_CAP = 16 * 1024 * 1024   # reading from a connection stops while inbuf + outbuf exceed this; outbuf over it closes it
READ_PER_PUMP = 1024 * 1024  # bytes read from one connection in one pump
LOG_FLAGS = os.O_APPEND | os.O_CREAT | os.O_WRONLY | getattr(os, "O_NOFOLLOW", 0)
# Live starts this script twice at launch (before and after the startup set
# loads). A request still unread when an instance is torn down gets this reply:
# nothing ran, so the CLI may retry on the next instance.
RESTARTING = {"ok": False, "error": "restarting", "message": "Live is restarting the Live13CLI script; nothing was run"}


def create_instance(c_instance):
    return Live13CLI(c_instance)


def _peer_uid(sock):
    """Effective uid of the process on the other end of a connected Unix socket, or None
    when this platform cannot say. macOS has no SO_PEERCRED: LOCAL_PEERCRED (SOL_LOCAL=0,
    option 0x001) returns struct xucred { u_int cr_version; uid_t cr_uid; ... }
    (sys/ucred.h; XUCRED_VERSION is 0; 76 bytes with its 16 advisory groups)."""
    if sys.platform == "darwin":
        buf = sock.getsockopt(0, 0x001, 76)
        version, uid = struct.unpack_from("=II", buf, 0)
        if version != 0:
            raise OSError("unknown xucred version %d" % version)
        return uid
    if hasattr(socket, "SO_PEERCRED"):
        _pid, uid, _gid = struct.unpack("=iII", sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
        return uid
    return None


def files_hash():
    """Fingerprint of the script files on disk (compared with what is loaded)."""
    h = hashlib.sha256()
    here = os.path.dirname(os.path.abspath(__file__))
    for name in SCRIPT_FILES:
        try:
            with open(os.path.join(here, name), "rb") as f:
                h.update(f.read())
        except Exception:
            h.update(b"missing:" + name.encode())
    return h.hexdigest()[:12]


class _Conn(object):
    # inbuf and outbuf are bytearrays, grown and consumed in place: immutable bytes made
    # every recv, split and partial send copy the whole buffer (quadratic on big payloads).
    __slots__ = ("sock", "_in", "_out", "closing", "closers", "streaming", "last")

    def __init__(self, sock):
        self.sock = sock
        self.inbuf = b""
        self.outbuf = b""
        self.closing = False
        self.closers = []      # called when the connection goes (e.g. remove listeners)
        self.streaming = False  # a watch keeps the connection open for event lines
        self.last = time.monotonic()  # last time bytes arrived

    @property
    def inbuf(self):
        return self._in

    @inbuf.setter
    def inbuf(self, value):
        self._in = value if isinstance(value, bytearray) else bytearray(value)

    @property
    def outbuf(self):
        return self._out

    @outbuf.setter
    def outbuf(self, value):
        self._out = value if isinstance(value, bytearray) else bytearray(value)


class Live13CLI(ControlSurface):
    def __init__(self, c_instance):
        ControlSurface.__init__(self, c_instance)
        self._server = None
        self._sock_ino = None
        self._dir_ok = False
        self._conns = []
        self._poll_cursor = 0  # round-robin start, so one busy client cannot starve the rest
        self._timer = None
        self.lcli_loaded_hash = files_hash()
        self.lcli_reload = os.environ.get("LIVE13CLI_DEV") == "1"  # `reload` runs code from a user-writable folder
        self.lcli_pump = "update_display"
        try:
            self._start_server()
            self._start_timer()
            self._note("start", "instance %x pump=%s hash=%s" % (id(self), self.lcli_pump, self.lcli_loaded_hash))
            self.log_message("Live13CLI listening on %s" % SOCK_PATH)
        except Exception as e:  # report once, never raise into Live
            self._note_error("start", e)
            self.log_message("Live13CLI could not start: %s" % (e,))

    def _start_server(self):
        try:
            st = os.lstat(SOCK_DIR)
        except FileNotFoundError:
            os.makedirs(SOCK_DIR, 0o700)
            st = os.lstat(SOCK_DIR)
        if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
            raise RuntimeError("refusing to start: %s is a symlink or not a folder" % SOCK_DIR)
        if st.st_uid != os.getuid():
            raise RuntimeError("refusing to start: %s is not owned by this user (uid %d)" % (SOCK_DIR, os.getuid()))
        os.chmod(SOCK_DIR, 0o700)
        self._dir_ok = True
        try:
            old = os.lstat(SOCK_PATH)
        except FileNotFoundError:
            old = None
        if old is not None:
            if not stat.S_ISSOCK(old.st_mode):
                raise RuntimeError("refusing to start: %s exists and is not a socket" % SOCK_PATH)
            os.unlink(SOCK_PATH)
        srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        prev = os.umask(0o077)
        try:
            srv.bind(SOCK_PATH)
        finally:
            os.umask(prev)
        os.chmod(SOCK_PATH, 0o600)
        self._sock_ino = os.lstat(SOCK_PATH).st_ino
        srv.listen(128)  # connections wait here between ticks; macOS refuses the overflow
        srv.setblocking(False)
        self._server = srv

    def _start_timer(self):
        try:
            self._timer = Live.Base.Timer(callback=self._pump, interval=PUMP_MS, repeat=True, start=True)
            self.lcli_pump = "timer %d ms" % PUMP_MS
        except Exception as e:
            self._timer = None
            self._note_error("timer", e)

    # ---- side files (never Live's log) ----

    def _append_log(self, name, text):
        if not self._dir_ok:  # the folder failed its checks: write nothing into it
            raise RuntimeError("socket folder not trusted")
        # O_NOFOLLOW: a symlink planted in place of the log is refused, not followed
        fd = os.open(os.path.join(SOCK_DIR, name), LOG_FLAGS, 0o600)
        try:
            os.fchmod(fd, 0o600)  # a log made by an older version was 0644
            os.write(fd, text.encode("utf-8", "replace"))
        finally:
            os.close(fd)

    def _note(self, where, text):
        try:
            self._append_log("events.log", "%.3f %s %s\n" % (time.time(), where, text))
        except Exception:
            pass

    def _note_error(self, where, exc):
        try:
            import traceback
            self._append_log("errors.log", "%s %s %r\n%s\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), where, exc, traceback.format_exc()))
        except Exception:
            pass

    # ---- main-thread polling ----

    def update_display(self):
        ControlSurface.update_display(self)
        if self._timer is None:
            self._pump()

    def _pump(self):
        # Never let an exception escape: Live.Base.Timer stops itself on one.
        if self._server is None:
            return
        try:
            self._poll()
        except Exception as e:
            self._note_error("poll", e)
        tick = getattr(handlers, "tick", None)
        if tick is not None:
            try:
                tick(self)
            except Exception as e:
                self._note_error("tick", e)

    def _poll(self):
        self._accept_waiting()
        now = time.monotonic()  # monotonic: a wall-clock jump must not unbound the budget
        conns = list(self._conns)
        if conns:
            k = self._poll_cursor % len(conns)
            conns = conns[k:] + conns[:k]
            self._poll_cursor = k + 1
        for c in conns:
            if not c.streaming and now - c.last > IDLE_S:
                self._note("idle", "dropped a connection silent for %d s" % IDLE_S)
                c.outbuf = b""
                self._drop(c)
                continue
            self._read(c)
            buf = c.inbuf
            pos = 0  # lines before pos are answered; removed once, after the loop
            while time.monotonic() - now < TICK_BUDGET_S:
                nl = buf.find(b"\n", pos)
                if nl < 0:
                    break
                line = bytes(buf[pos:nl])
                pos = nl + 1
                if len(line) > MAX_LINE:
                    self._queue_reply(c, {"ok": False, "error": "too-long", "message": "request over %d bytes" % MAX_LINE})
                    pos = len(buf)
                    c.closing = True
                    break
                if line.strip():
                    self._queue_reply(c, self._handle(line, c))
            del buf[:pos]
            self._flush(c)

    def _accept_waiting(self):
        while True:  # accept everything waiting
            try:
                sock, _ = self._server.accept()
            except (BlockingIOError, InterruptedError):
                break
            except OSError:
                break
            sock.setblocking(False)
            try:
                uid = _peer_uid(sock)
            except OSError as e:
                self._note("peer", "refused a connection: cannot read its credentials (%s)" % (e,))
                sock.close()
                continue
            if uid is not None and uid != os.getuid():
                self._note("peer", "refused a connection from uid %d" % uid)
                sock.close()
                continue
            if len(self._conns) >= MAX_CONNS:
                try:  # best effort, never blocks
                    sock.send(b'{"ok": false, "error": "busy", "message": "too many connections to the Live13CLI script"}\n')
                except OSError:
                    pass
                sock.close()
                continue
            try:  # macOS Unix sockets default to ~8 KB; big replies would trickle out one tick at a time
                sock.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, SEND_BUFFER)
            except OSError:
                pass
            self._conns.append(_Conn(sock))

    def _read(self, c):
        got = 0
        while not c.closing and got < READ_PER_PUMP and len(c.inbuf) + len(c.outbuf) <= BUF_CAP:
            try:
                chunk = c.sock.recv(65536)
            except (BlockingIOError, InterruptedError):
                return
            except OSError:
                c.closing = True
                return
            if not chunk:
                c.closing = True  # client finished sending; answer, flush, close
                return
            c.inbuf.extend(chunk)
            got += len(chunk)
            c.last = time.monotonic()
            # Only the unterminated tail can still grow: look for a newline in its last
            # MAX_LINE + 1 bytes, and only once the buffer is over the limit.
            if len(c.inbuf) > MAX_LINE and c.inbuf.rfind(b"\n", len(c.inbuf) - MAX_LINE - 1) == -1:
                # Keep the complete lines before it; cut the tail to MAX_LINE + 1 bytes and
                # end it, so _poll answers it "too-long" after them, in order.
                cut = c.inbuf.rfind(b"\n") + 1
                c.inbuf = c.inbuf[:cut + MAX_LINE + 1] + b"\n"
                c.closing = True
                return

    def _queue_reply(self, c, reply):
        try:
            data = json.dumps(reply)
        except Exception as e:
            self._note_error("encode", e)
            data = json.dumps({"ok": False, "error": "encode-failed", "message": repr(e)[:300]})
        c.outbuf.extend((data + "\n").encode("utf-8"))

    # ---- streaming API for handlers ----

    def lcli_send(self, c, obj):
        """Queue one JSON line on a connection and try to send it now. False when the
        connection is gone or closing (the line was not, or may not be, delivered)."""
        if not self.lcli_alive(c):
            return False
        self._queue_reply(c, obj)
        self._flush(c)
        return self.lcli_alive(c)

    def lcli_on_close(self, c, fn):
        c.closers.append(fn)

    def lcli_alive(self, c):
        return c in self._conns and not c.closing

    def _flush(self, c):
        while c.outbuf:
            try:
                n = c.sock.send(c.outbuf)
            except (BlockingIOError, InterruptedError):
                break  # the rest goes out on a later tick
            except OSError:
                c.outbuf = b""
                c.closing = True
                break
            if n == 0:  # nothing accepted: the peer is gone; never spin on the main thread
                c.outbuf = b""
                c.closing = True
                break
            del c.outbuf[:n]  # bytearray drops its head in place, without copying the rest
        if len(c.outbuf) > BUF_CAP:  # the client does not read: drop it rather than grow
            self._note("outbuf", "dropped a connection that left %d bytes unread" % len(c.outbuf))
            c.outbuf = b""
            c.closing = True
        if c.closing and not c.outbuf and b"\n" not in c.inbuf:
            self._drop(c)

    def _drop(self, c):
        for fn in c.closers:
            try:
                fn()
            except Exception as e:
                self._note_error("closer", e)
        c.closers = []
        try:
            c.sock.close()
        except Exception:
            pass
        if c in self._conns:
            self._conns.remove(c)

    def _handle(self, line, conn=None):
        try:
            request = json.loads(line.decode("utf-8"))
        except Exception as e:
            return {"ok": False, "error": "bad-json", "message": str(e)}
        if not isinstance(request, dict):
            return {"ok": False, "error": "bad-json", "message": "a request must be a JSON object"}
        self.lcli_conn = conn
        try:
            return self._run(request)
        except Exception as e:
            self._note_error("run", e)
            return {"ok": False, "error": "exception", "message": repr(e)[:300]}
        finally:
            self.lcli_conn = None  # do not pin the connection after its request

    def _run(self, request):
        global handlers
        if request.get("cmd") == "reload":
            if not self.lcli_reload:
                return {"ok": False, "error": "reload-disabled",
                        "message": "reload re-runs handlers.py from the Remote Scripts folder, so it is off; start Live with LIVE13CLI_DEV=1 in its environment to enable it (development only)"}
            try:
                handlers = importlib.reload(handlers)
                return {"ok": True, "result": {"reloaded": handlers.__name__, "handlers_version": handlers.VERSION}}
            except Exception as e:
                return {"ok": False, "error": "reload-failed", "message": repr(e)}
        return handlers.run(self, request)

    # ---- teardown ----

    def disconnect(self):
        if self._timer is not None:
            try:
                self._timer.stop()
            except Exception:
                pass
            self._timer = None
        # Answer anything already received with RESTARTING, then close.
        if self._server is not None:  # connections still waiting to be accepted
            self._accept_waiting()
        for c in list(self._conns):
            try:  # non-blocking and best effort: teardown never waits on a client
                self._read(c)
                while b"\n" in c.inbuf:
                    line, c.inbuf = c.inbuf.split(b"\n", 1)
                    if line.strip():
                        self._queue_reply(c, RESTARTING)
                if c.outbuf:
                    c.sock.send(c.outbuf)
            except Exception:
                pass
            self._drop(c)
        try:
            if self._server is not None:
                self._server.close()
        except Exception:
            pass
        self._server = None
        try:
            # Only remove the socket file this instance created.
            st = os.lstat(SOCK_PATH) if self._sock_ino is not None else None
            if st is not None and stat.S_ISSOCK(st.st_mode) and st.st_ino == self._sock_ino:
                os.unlink(SOCK_PATH)
        except Exception:
            pass
        self._note("disconnect", "instance %x" % id(self))
        ControlSurface.disconnect(self)
