# Stand-in for Live's internal `Live` module, only as far as the Live13CLI tests need.
# Live objects carry `_live_ptr` (what the script's _is_live_object tests) and live in
# modules with bare names ("Song", "Clip"), as the real classes report.
import itertools
import sys
import types

_ptrs = itertools.count(1000)


def _module(name, **members):
    mod = types.ModuleType("Live." + name)
    for k, v in members.items():
        setattr(mod, k, v)
    sys.modules["Live." + name] = mod
    return mod


class LomObject(object):
    __module__ = "Live"
    _owner = None
    _owner_list = None

    def __init__(self, name=""):
        self._live_ptr = next(_ptrs)
        self._dead = False
        self.name = name
        self.calls = []

    def _lom_path(self):
        if self._owner is None:
            return ("live_set",)
        items = getattr(self._owner, self._owner_list)
        idx = [i for i, o in enumerate(items) if o is self][0]
        return self._owner._lom_path() + (self._owner_list, idx)

    def _adopt(self, owner, list_name):
        self._owner, self._owner_list = owner, list_name
        return self


class Device(LomObject):
    __module__ = "Device"

    def store_chosen_bank(self, a, b):
        self.calls.append(("store_chosen_bank", a, b))


class _HasDevices(object):
    def delete_device(self, i):
        dev = self.devices.pop(i)
        dev._dead = True
        self.calls.append(("delete_device", i))


class Chain(_HasDevices, LomObject):
    __module__ = "Chain"

    def __init__(self, name=""):
        LomObject.__init__(self, name)
        self.devices = []


class Clip(LomObject):
    __module__ = "Clip"

    def set_notes(self, notes):
        self.calls.append(("set_notes",))

    def remove_notes(self, *a):
        self.calls.append(("remove_notes",))

    def replace_selected_notes(self, notes):
        self.calls.append(("replace_selected_notes",))

    def remove_notes_extended(self, *a):
        self.calls.append(("remove_notes_extended",))


class MidiNote(object):
    """A value type Live hands back: no _live_ptr, but a Live class."""
    __module__ = "Clip"

    def __init__(self, pitch):
        self._pitch = pitch
        self.hits = 0

    @property
    def pitch(self):
        return self._pitch

    def bump(self):
        self.hits += 1
        return self.hits


class MidiNoteVector(list):
    __module__ = "Clip"

    def mark(self):
        return len(self)


class ClipSlot(LomObject):
    __module__ = "ClipSlot"

    def __init__(self, name=""):
        LomObject.__init__(self, name)
        self.clip = None

    def delete_clip(self):
        self.clip._dead = True
        self.clip = None
        self.calls.append(("delete_clip",))


class Scene(LomObject):
    __module__ = "Scene"


class Track(_HasDevices, LomObject):
    __module__ = "Track"

    def __init__(self, name=""):
        LomObject.__init__(self, name)
        self.devices = []
        self.clip_slots = []

    def delete_clip(self, clip):
        for slot in self.clip_slots:
            if slot.clip is clip:
                slot.delete_clip()
                self.calls.append(("delete_clip", clip.name))
                return
        raise RuntimeError("clip is not on this track")


_TrackClass, _SceneClass = Track, Scene


class Song(LomObject):
    __module__ = "Song"

    def __init__(self):
        LomObject.__init__(self, "")
        self.tracks, self.return_tracks, self.scenes = [], [], []
        self.listeners = []
        self.is_playing = False
        self.view = types.SimpleNamespace(selected_track=None)

    def add_track(self, name):
        t = _TrackClass(name)._adopt(self, "tracks")
        self.tracks.append(t)
        return t

    def add_return(self, name):
        t = _TrackClass(name)._adopt(self, "return_tracks")
        self.return_tracks.append(t)
        return t

    def add_scene(self, name):
        s = _SceneClass(name)._adopt(self, "scenes")
        self.scenes.append(s)
        return s

    def _drop(self, items, i, what):
        obj = items.pop(i)
        obj._dead = True
        self.calls.append((what, i))

    def delete_track(self, i):
        self._drop(self.tracks, i, "delete_track")

    def delete_return_track(self, i):
        self._drop(self.return_tracks, i, "delete_return_track")

    def delete_scene(self, i):
        self._drop(self.scenes, i, "delete_scene")

    def undo(self):
        self.calls.append(("undo",))

    def show_on_the_fly_message(self, text):
        self.calls.append(("show_on_the_fly_message", text))

    def add_is_playing_listener(self, fn):
        self.listeners.append(fn)

    def begin_undo_step(self):
        pass

    def end_undo_step(self):
        pass


class _Timer(object):
    def __init__(self, callback=None, interval=0, repeat=False, start=False):
        self.callback, self.interval, self.stopped = callback, interval, False

    def stop(self):
        self.stopped = True


class _App(object):
    def get_major_version(self):
        return 13

    def get_minor_version(self):
        return 0

    def get_bugfix_version(self):
        return 0


_app = _App()
Base = _module("Base", Timer=_Timer)
Application = _module("Application", get_application=lambda: _app)
Device = _module("Device", Device=Device)
Chain = _module("Chain", Chain=Chain)
Clip = _module("Clip", Clip=Clip, MidiNote=MidiNote, MidiNoteVector=MidiNoteVector)
ClipSlot = _module("ClipSlot", ClipSlot=ClipSlot)
Scene = _module("Scene", Scene=Scene)
Track = _module("Track", Track=Track)
Song = _module("Song", Song=Song)
