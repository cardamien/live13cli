# Tests of handlers.py against the Live stand-ins. Each class names the audit finding it pins.
import unittest

import support  # first: puts the Live stand-ins on sys.path
import Live
from support import FakeSurface, call, handlers


def world():
    """A song with tracks Drums, Bass, Keys; returns, scenes, a device and a clip."""
    song = Live.Song.Song()
    drums, bass, keys = song.add_track("Drums"), song.add_track("Bass"), song.add_track("Keys")
    song.add_return("Reverb A")
    song.add_return("Delay B")
    song.add_scene("Intro")
    song.add_scene("Verse")
    for tr in (drums, bass, keys):
        slot = Live.ClipSlot.ClipSlot("slot")._adopt(tr, "clip_slots")
        slot.clip = Live.Clip.Clip("Loop " + tr.name)._adopt(slot, "clip_slots")
        tr.clip_slots.append(slot)
        dev = Live.Device.Device("EQ " + tr.name)._adopt(tr, "devices")
        tr.devices.append(dev)
    return song


def run(song, request, surface=None):
    return handlers.run(surface or FakeSurface(song), request)


class GuardTargetTest(unittest.TestCase):
    """Finding 1: the expect guard names the object the call destroys."""

    def setUp(self):
        self.song = world()

    def names(self):
        return [t.name for t in self.song.tracks]

    def test_empty_expect_on_live_set_does_not_delete(self):
        r = run(self.song, call("live_set", "delete_track", 0, expect={"live_set": ""}))
        self.assertFalse(r["ok"], r)
        self.assertEqual(r["error"], "expect-failed")
        self.assertEqual(self.names(), ["Drums", "Bass", "Keys"])

    def test_expect_of_another_track_does_not_delete(self):
        # the audit's second proof: the name matches track 0, the call deletes Bass (1)
        r = run(self.song, call("live_set", "delete_track", 1, expect={"live_set tracks 0": "Drums"}))
        self.assertFalse(r["ok"], r)
        self.assertEqual(r["error"], "expect-failed")
        self.assertEqual(self.names(), ["Drums", "Bass", "Keys"])

    def test_expect_of_the_target_deletes(self):
        r = run(self.song, call("live_set", "delete_track", 1, expect={"live_set tracks 1": "Bass"}))
        self.assertTrue(r["ok"], r)
        self.assertEqual(self.names(), ["Drums", "Keys"])

    def test_expect_by_id_of_the_target_deletes(self):
        bass = self.song.tracks[1]
        surface = FakeSurface(self.song)
        r = run(self.song, {"cmd": "get", "args": {"path": "live_set tracks 1"}}, surface)  # hands out its id
        oid = r["result"]["id"]
        r = run(self.song, call("live_set", "delete_track", 1, expect={"id %d" % oid: "Bass"}), surface)
        self.assertTrue(r["ok"], r)
        self.assertTrue(bass._dead)

    def test_right_target_with_a_wrong_name_is_refused(self):
        r = run(self.song, call("live_set", "delete_track", 1, expect={"live_set tracks 1": "Drums"}))
        self.assertEqual(r["error"], "expect-failed")
        self.assertEqual(len(self.song.tracks), 3)

    def test_extra_wrong_entry_is_refused(self):
        r = run(self.song, call("live_set", "delete_track", 1,
                                expect={"live_set tracks 1": "Bass", "live_set tracks 0": "Nope"}))
        self.assertEqual(r["error"], "expect-failed")
        self.assertEqual(len(self.song.tracks), 3)

    def test_no_expect_no_force(self):
        r = run(self.song, call("live_set", "delete_track", 1))
        self.assertEqual(r["error"], "needs-expect")
        self.assertEqual(len(self.song.tracks), 3)

    def test_force_deletes(self):
        r = run(self.song, call("live_set", "delete_track", 1, force=True))
        self.assertTrue(r["ok"], r)
        self.assertEqual(self.names(), ["Drums", "Keys"])

    def test_bad_indexes_delete_nothing(self):
        for bad in (-1, 3, 99, True, "1", 1.0):
            r = run(self.song, call("live_set", "delete_track", bad, expect={"live_set tracks 0": "Drums"}))
            self.assertEqual(r["error"], "bad-arg", (bad, r))
        self.assertEqual(len(self.song.tracks), 3)

    def test_each_function_with_a_derivable_target(self):
        song = self.song
        track = song.tracks[0]
        slot = track.clip_slots[0]
        chain = Live.Chain.Chain("Chain 1")._adopt(song, "tracks")
        chain.devices.append(Live.Device.Device("Inner")._adopt(chain, "devices"))
        # each case: path of the object called, function, args, wrong expect, right expect
        run(song, {"cmd": "get", "args": {"path": "live_set tracks 0 clip_slots 0 clip"}})
        cases = [
            ("live_set", "delete_return_track", [1], {"live_set return_tracks 0": "Reverb A"}, {"live_set return_tracks 1": "Delay B"}),
            ("live_set", "delete_scene", [1], {"live_set scenes 0": "Intro"}, {"live_set scenes 1": "Verse"}),
            ("live_set tracks 0", "delete_device", [0], {"live_set tracks 1 devices 0": "EQ Bass"}, {"live_set tracks 0 devices 0": "EQ Drums"}),
            ("live_set tracks 1", "delete_clip", [{"path": "live_set tracks 1 clip_slots 0 clip"}],
             {"live_set tracks 0 clip_slots 0 clip": "Loop Drums"}, {"live_set tracks 1 clip_slots 0 clip": "Loop Bass"}),
            ("live_set tracks 0 clip_slots 0", "delete_clip", [], {"live_set tracks 1 clip_slots 0 clip": "Loop Bass"},
             {"live_set tracks 0 clip_slots 0 clip": "Loop Drums"}),
        ]
        for path, fn, args, wrong, right in cases:
            with self.subTest(fn=fn, path=path):
                r = run(song, call(path, fn, *args, expect=wrong))
                self.assertFalse(r["ok"], r)
                self.assertEqual(r["error"], "expect-failed")
                r = run(song, call(path, fn, *args))
                self.assertEqual(r["error"], "needs-expect")
                r = run(song, call(path, fn, *args, expect=right))
                self.assertTrue(r["ok"], r)
        self.assertEqual([s.name for s in song.return_tracks], ["Reverb A"])
        self.assertEqual([s.name for s in song.scenes], ["Intro"])
        self.assertEqual(track.devices, [])
        self.assertIsNone(song.tracks[1].clip_slots[0].clip)
        self.assertIsNone(slot.clip)

    def test_chain_delete_device(self):
        chain = Live.Chain.Chain("Chain 1")._adopt(self.song.tracks[0], "devices")
        for n in ("A", "B"):
            chain.devices.append(Live.Device.Device(n)._adopt(chain, "devices"))
        self.song.tracks[0].devices.append(chain)
        base = "live_set tracks 0 devices 1"
        r = run(self.song, call(base, "delete_device", 0, expect={base: "Chain 1"}))
        self.assertEqual(r["error"], "expect-failed")  # the chain, not the device it holds
        self.assertEqual(len(chain.devices), 2)

    def test_function_without_a_derivable_target_needs_force(self):
        clip = "live_set tracks 0 clip_slots 0 clip"
        r = run(self.song, call(clip, "remove_notes_extended", 0, 0, expect={clip: "Loop Drums"}))
        self.assertEqual(r["error"], "needs-expect")
        self.assertIn("--force", r["message"])
        r = run(self.song, call(clip, "remove_notes_extended", 0, 0, force=True))
        self.assertTrue(r["ok"], r)

    def test_empty_slot_has_no_target(self):
        self.song.tracks[0].clip_slots[0].clip = None
        slot = "live_set tracks 0 clip_slots 0"
        r = run(self.song, call(slot, "delete_clip", expect={"live_set tracks 0": "Drums"}))
        self.assertEqual(r["error"], "bad-arg")

    def test_batch_goes_through_the_same_guard(self):
        step = call("live_set", "delete_track", 1, expect={"live_set tracks 0": "Drums"})
        r = run(self.song, {"cmd": "batch", "args": {"steps": [step]}})
        self.assertEqual(r["result"]["steps"][0]["error"], "expect-failed")
        self.assertEqual(len(self.song.tracks), 3)


class CallTargetTest(unittest.TestCase):
    """Finding 2: call refuses str, int, list and the like (str.format reads dunders)."""

    def setUp(self):
        self.song = world()
        self.song.tracks[0].name = "{0.__class__.__mro__} {0.__init__.__globals__[__name__]}"

    def test_str_format_is_refused(self):
        r = run(self.song, call("live_set tracks 0 name", "format", {"path": "live_set"}))
        self.assertFalse(r["ok"], r)
        self.assertEqual(r["error"], "bad-fn")
        self.assertNotIn("__", str(r))

    def test_plain_values_are_refused(self):
        self.song.tracks[0].count = 3
        self.song.tracks[0].ratio = 0.5
        self.song.tracks[0].flag = True
        self.song.tracks[0].pair = (1, 2)
        self.song.tracks[0].table = {"a": 1}
        for prop, fn in (("count", "bit_length"), ("ratio", "is_integer"), ("flag", "bit_length"),
                         ("pair", "count"), ("table", "keys"), ("devices", "copy"), ("name", "upper")):
            r = run(self.song, call("live_set tracks 0 " + prop, fn))
            self.assertEqual(r["error"], "bad-fn", (prop, r))

    def test_module_and_type_are_refused(self):
        self.song.holder = Live.Base
        self.song.kind = Live.Song.Song
        for prop, fn in (("holder", "Timer"), ("kind", "mro")):
            r = run(self.song, call("live_set " + prop, fn))
            self.assertEqual(r["error"], "bad-fn", (prop, r))

    def test_live_objects_vectors_and_values_still_work(self):
        r = run(self.song, call("live_set tracks 1", "delete_device", 0, force=True))
        self.assertTrue(r["ok"], r)
        self.song.vec = Live.Clip.MidiNoteVector([Live.Clip.MidiNote(60)])
        self.song.note = Live.Clip.MidiNote(61)
        r = run(self.song, call("live_set vec", "mark"))
        self.assertEqual(r["result"], 1)
        r = run(self.song, call("live_set note", "bump"))
        self.assertEqual(r["result"], 1)


class CallableIdTest(unittest.TestCase):
    """Finding 3: functions never get an id and are never taken back as arguments."""

    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)

    def test_get_of_a_method_has_no_id(self):
        r = run(self.song, {"cmd": "get", "args": {"path": "live_set delete_track"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertNotIn("id", r["result"])
        self.assertEqual(r["result"]["type"], "method")
        reg = handlers._registry(self.surface)
        self.assertFalse([o for o in reg["by_id"].values() if callable(o) and not hasattr(o, "_live_ptr")])

    def test_a_method_cannot_be_passed_back_by_path(self):
        r = run(self.song, call("live_set", "add_is_playing_listener", {"path": "live_set undo"}), self.surface)
        self.assertEqual(r["error"], "bad-arg", r)
        self.assertEqual(self.song.listeners, [])

    def test_a_method_cannot_be_passed_back_by_id(self):
        oid = handlers._registry(self.surface).setdefault("by_id", {})
        oid[4242] = self.song.undo  # as an older version of the script could have registered it
        r = run(self.song, call("live_set", "add_is_playing_listener", {"id": 4242}), self.surface)
        self.assertEqual(r["error"], "bad-arg", r)
        self.assertEqual(self.song.listeners, [])

    def test_a_method_nested_in_a_list_is_refused(self):
        r = run(self.song, call("live_set", "add_is_playing_listener", [{"path": "live_set undo"}]), self.surface)
        self.assertEqual(r["error"], "bad-arg", r)

    def test_values_and_objects_still_get_ids(self):
        self.song.note = Live.Clip.MidiNote(60)
        r = run(self.song, {"cmd": "get", "args": {"path": "live_set note"}}, self.surface)
        self.assertIn("id", r["result"])
        self.assertEqual(r["result"]["pitch"], 60)
        r = run(self.song, {"cmd": "get", "args": {"path": "live_set tracks 0"}}, self.surface)
        self.assertIn("id", r["result"])


class UnsafeFunctionsTest(unittest.TestCase):
    """Finding 4: functions documented as crashing or blocking Live need unsafe: true."""

    CASES = (
        ("live_set tracks 0 devices 0", "store_chosen_bank", [0, 0], "known to crash Live"),
        ("live_set", "show_on_the_fly_message", ["hi"], "blocks Live until a dialog is answered"),
        ("live_set tracks 0 clip_slots 0 clip", "set_notes", [[]], "blocks Live until a dialog is answered"),
        ("live_set tracks 0 clip_slots 0 clip", "remove_notes", [0, 0, 1, 1], "blocks Live until a dialog is answered"),
        ("live_set tracks 0 clip_slots 0 clip", "replace_selected_notes", [[]], "blocks Live until a dialog is answered"),
    )

    def setUp(self):
        self.song = world()

    def ran(self):
        objs = [self.song, self.song.tracks[0].devices[0], self.song.tracks[0].clip_slots[0].clip]
        return [c for o in objs for c in o.calls]

    def test_refused_on_call_and_in_batch(self):
        for path, fn, args, why in self.CASES:
            with self.subTest(fn=fn):
                r = run(self.song, call(path, fn, *args, force=True))
                self.assertEqual(r["error"], "unsafe", r)
                self.assertIn(why, r["message"])
                r = run(self.song, {"cmd": "batch", "args": {"steps": [call(path, fn, *args, force=True)]}})
                self.assertEqual(r["result"]["steps"][0]["error"], "unsafe", r)
        self.assertEqual(self.ran(), [])

    def test_request_level_unsafe_passes_call_and_batch(self):
        for path, fn, args, why in self.CASES:
            with self.subTest(fn=fn):
                req = call(path, fn, *args, force=True)
                req["unsafe"] = True
                self.assertTrue(run(self.song, req)["ok"])
                req = {"cmd": "batch", "unsafe": True, "args": {"steps": [call(path, fn, *args, force=True)]}}
                self.assertTrue(run(self.song, req)["result"]["steps"][0]["ok"])
        self.assertEqual(len(self.ran()), 2 * len(self.CASES))

    def test_unsafe_does_not_leak_into_the_next_request(self):
        req = call("live_set", "show_on_the_fly_message", "hi")
        req["unsafe"] = True
        self.assertTrue(run(self.song, req)["ok"])
        r = run(self.song, call("live_set", "show_on_the_fly_message", "hi"))
        self.assertEqual(r["error"], "unsafe")

    def test_unsafe_must_be_true(self):
        for bad in ("true", 1, "yes"):
            req = call("live_set", "show_on_the_fly_message", "hi")
            req["unsafe"] = bad
            self.assertEqual(run(self.song, req)["error"], "unsafe")


class CapsTest(unittest.TestCase):
    """Finding 7: batch size and id registry caps."""

    def setUp(self):
        self.song = world()
        self.cap = handlers.REGISTRY_CAP

    def tearDown(self):
        handlers.REGISTRY_CAP = self.cap

    def test_batch_over_1000_steps_is_refused(self):
        r = run(self.song, {"cmd": "batch", "args": {"steps": [{"cmd": "ping"}] * 1001}})
        self.assertEqual(r["error"], "bad-arg")
        self.assertIn("1000", r["message"])

    def test_batch_of_1000_steps_runs(self):
        r = run(self.song, {"cmd": "batch", "args": {"steps": [{"cmd": "ping"}] * 1000}})
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["done"], 1000)

    def test_registry_evicts_the_oldest_ids(self):
        handlers.REGISTRY_CAP = 5
        surface = FakeSurface(self.song)
        ids = []
        for n in range(8):
            ids.append(handlers._id_for(surface, Live.Clip.MidiNote(n)))
        reg = handlers._registry(surface)
        self.assertLessEqual(len(reg["by_id"]), 5)
        self.assertLessEqual(len(reg["by_key"]), 5)
        self.assertNotIn(ids[0], reg["by_id"])
        self.assertIn(ids[-1], reg["by_id"])
        with self.assertRaises(handlers.CommandError) as cm:
            handlers._obj_for_id(surface, ids[0])
        self.assertEqual(cm.exception.code, "bad-id")

    def test_vector_parents_follow_their_ids(self):
        handlers.REGISTRY_CAP = 5
        surface = FakeSurface(self.song)
        for _ in range(4):  # 4 vectors of 3 notes: far more ids than the cap
            vec = Live.Clip.MidiNoteVector([Live.Clip.MidiNote(p) for p in range(3)])
            handlers._plain(surface, vec)
        reg = handlers._registry(surface)
        self.assertLessEqual(len(reg["by_id"]), 5)
        self.assertTrue(set(reg.get("vector_of", {})) <= set(reg["by_id"]))


class PingTest(unittest.TestCase):
    def test_version_and_reload_flag(self):
        self.assertEqual(handlers.VERSION, "0.6.0")
        surface = FakeSurface(world())
        r = run(surface.song(), {"cmd": "ping"}, surface)
        self.assertIs(r["result"]["reload"], False)
        surface.lcli_reload = True
        r = run(surface.song(), {"cmd": "ping"}, surface)
        self.assertIs(r["result"]["reload"], True)


if __name__ == "__main__":
    unittest.main()
