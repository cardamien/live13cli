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

    @property
    def canonical_parent(self):
        return self._owner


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

    def __init__(self, name=""):
        LomObject.__init__(self, name)
        self._notes = []

    def set_notes(self, notes):
        self.calls.append(("set_notes",))

    def remove_notes(self, *a):
        self.calls.append(("remove_notes",))

    def replace_selected_notes(self, notes):
        self.calls.append(("replace_selected_notes",))

    def remove_notes_extended(self, *a):
        self.calls.append(("remove_notes_extended",))

    def add_new_notes(self, specs):
        for s in specs:
            self._notes.append(MidiNote(s.pitch, getattr(s, "velocity", 100)))
        self.calls.append(("add_new_notes", len(specs)))

    def get_all_notes_extended(self):
        return MidiNoteVector(self._notes)

    def apply_note_modifications(self, vec):
        self.calls.append(("apply_note_modifications", [n.velocity for n in vec]))


class MidiNoteSpecification(object):
    __module__ = "Clip"

    def __init__(self, pitch=60, start_time=0.0, duration=1.0, velocity=100):
        self.pitch = pitch
        self.start_time = start_time
        self.duration = duration
        self.velocity = velocity


class MidiNote(object):
    """A value type Live hands back: no _live_ptr, but a Live class."""
    __module__ = "Clip"

    def __init__(self, pitch, velocity=100):
        self._pitch = pitch
        self._velocity = velocity
        self.hits = 0

    @property
    def pitch(self):
        return self._pitch

    @property
    def velocity(self):
        return self._velocity

    @velocity.setter
    def velocity(self, v):
        self._velocity = v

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


_TrackClass, _SceneClass, _DeviceClass = Track, Scene, Device


class Quantization(int):
    __module__ = "Song"
    _NAMES = {0: "q_no_q", 1: "q_8_bars", 4: "q_bar"}

    def __str__(self):
        return "Quantization.%s" % self._NAMES.get(int(self), str(int(self)))


class Song(LomObject):
    __module__ = "Song"

    def __init__(self):
        LomObject.__init__(self, "")
        self.tracks, self.return_tracks, self.scenes = [], [], []
        self.listeners = []
        self._tempo_listeners = []
        self._tempo = 120.0
        self._is_playing = False
        self._quant = Quantization(4)
        self.undo_steps = []
        self.view = types.SimpleNamespace(selected_track=None)

    @property
    def tempo(self):
        return self._tempo

    @tempo.setter
    def tempo(self, v):
        self._tempo = v
        for cb in list(self._tempo_listeners):
            cb()

    def add_tempo_listener(self, fn):
        self._tempo_listeners.append(fn)

    def remove_tempo_listener(self, fn):
        self._tempo_listeners.remove(fn)

    def tempo_has_listener(self, fn):
        return fn in self._tempo_listeners

    @property
    def is_playing(self):
        return self._is_playing

    @is_playing.setter
    def is_playing(self, v):
        self._is_playing = v
        for cb in list(self.listeners):
            cb()

    @property
    def clip_trigger_quantization(self):
        return self._quant

    @clip_trigger_quantization.setter
    def clip_trigger_quantization(self, v):
        self._quant = v

    @property
    def read_only_prop(self):
        return "fixed"

    @property
    def current_input_routing(self):
        raise AssertionError("deprecated routing property must not be read by info")

    @property
    def refused_metric(self):
        return 0.0

    def add_refused_metric_listener(self, fn):
        raise RuntimeError("not observable on this track")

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

    def move_device(self, dev, track, pos):
        track.devices.remove(dev)
        track.devices.insert(pos, dev)
        self.calls.append(("move_device", dev.name, pos))

    def undo(self):
        self.calls.append(("undo",))

    def show_on_the_fly_message(self, text):
        self.calls.append(("show_on_the_fly_message", text))

    def add_is_playing_listener(self, fn):
        self.listeners.append(fn)

    def remove_is_playing_listener(self, fn):
        self.listeners.remove(fn)

    def is_playing_has_listener(self, fn):
        return fn in self.listeners

    def begin_undo_step(self):
        self.undo_steps.append("begin")

    def end_undo_step(self):
        self.undo_steps.append("end")


class BrowserItem(object):
    __module__ = "Browser"

    def __init__(self, name, is_loadable=False, is_folder=False, is_device=False, children=None, uri="", replaces_existing=False):
        self._name = name
        self._is_loadable = is_loadable
        self._is_folder = is_folder
        self._is_device = is_device
        self._children = list(children or [])
        self._uri = uri
        self._replaces_existing = replaces_existing

    @property
    def name(self):
        return self._name

    @property
    def is_loadable(self):
        return self._is_loadable

    @property
    def is_folder(self):
        return self._is_folder

    @property
    def is_device(self):
        return self._is_device

    @property
    def uri(self):
        return self._uri

    @property
    def children(self):
        return self._children


class Browser(object):
    __module__ = "Browser"
    _ROOTS = ("audio_effects", "clips", "current_project", "drums", "instruments", "max_for_live",
              "midi_effects", "packs", "plugins", "samples", "sounds", "user_library")

    def __init__(self, song=None):
        self._song = song
        self.hotswap_target = None
        for r in self._ROOTS:
            setattr(self, r, BrowserItem(r, is_folder=True))
        self.user_folders = []
        self.loaded_items = []

    def load_item(self, item):
        self.loaded_items.append((item.name, self.hotswap_target))
        if self._song is None or self._song.view.selected_track is None:
            return
        track = self._song.view.selected_track
        new_dev = _DeviceClass(item.name)._adopt(track, "devices")
        if self.hotswap_target is not None and self.hotswap_target in track.devices:
            idx = track.devices.index(self.hotswap_target)
            track.devices[idx]._dead = True
            track.devices[idx] = new_dev
        else:
            if item._replaces_existing and track.devices:
                track.devices[0]._dead = True
                track.devices[0] = new_dev
            else:
                track.devices.append(new_dev)


_BrowserClass = Browser


class _Timer(object):
    def __init__(self, callback=None, interval=0, repeat=False, start=False):
        self.callback, self.interval, self.stopped = callback, interval, False

    def stop(self):
        self.stopped = True


class _App(object):
    def __init__(self):
        self.browser = _BrowserClass()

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
Clip = _module("Clip", Clip=Clip, MidiNote=MidiNote, MidiNoteSpecification=MidiNoteSpecification, MidiNoteVector=MidiNoteVector)
ClipSlot = _module("ClipSlot", ClipSlot=ClipSlot)
Scene = _module("Scene", Scene=Scene)
Track = _module("Track", Track=Track)
Song = _module("Song", Song=Song, Quantization=Quantization)
Browser = _module("Browser", Browser=_BrowserClass, BrowserItem=BrowserItem)
