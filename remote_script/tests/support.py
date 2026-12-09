# Test setup: puts the Live stand-ins (tests/stubs) and the Remote Script on sys.path.
# LIVE13CLI_SRC names another folder that holds a Live13CLI package (to run the tests
# against an older copy of the script); the default is remote_script/ next to this folder.
import atexit
import os
import shutil
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
SRC = os.environ.get("LIVE13CLI_SRC") or os.path.dirname(HERE)

# Unix socket paths are limited to about 104 bytes: keep them short, in /tmp.
SCRATCH = tempfile.mkdtemp(prefix="l13.", dir="/tmp")
atexit.register(shutil.rmtree, SCRATCH, True)
os.environ["LIVE13CLI_SOCK"] = os.path.join(SCRATCH, "live.sock")
os.environ.pop("LIVE13CLI_DEV", None)

sys.path.insert(0, os.path.join(HERE, "stubs"))
sys.path.insert(0, SRC)

import Live  # noqa: E402
import Live13CLI  # noqa: E402
from Live13CLI import handlers  # noqa: E402


def new_dir():
    return tempfile.mkdtemp(prefix="l13.", dir="/tmp")


class FakeSurface(object):
    """What handlers.run needs from the transport."""

    def __init__(self, song):
        self._song = song
        self.lcli_reload = False

    def song(self):
        return self._song


def call(path, fn, *args, **extra):
    a = {"path": path, "fn": fn}
    if args:
        a["args"] = list(args)
    a.update(extra)
    return {"cmd": "call", "args": a}
