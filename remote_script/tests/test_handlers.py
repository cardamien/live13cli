# Tests of handlers.py against the Live stand-ins. Each class names the audit finding it pins.
import time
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
        self.assertEqual(handlers.VERSION, "0.7.0")
        surface = FakeSurface(world())
        r = run(surface.song(), {"cmd": "ping"}, surface)
        self.assertIs(r["result"]["reload"], False)
        surface.lcli_reload = True
        r = run(surface.song(), {"cmd": "ping"}, surface)
        self.assertIs(r["result"]["reload"], True)


class GetSetChildrenInfoTest(unittest.TestCase):
    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)

    def test_get_object_and_property(self):
        r = run(self.song, {"cmd": "get", "args": {"path": "live_set tracks 0"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["name"], "Drums")
        self.assertEqual(r["result"]["path"], "live_set tracks 0")
        self.assertEqual(r["result"]["type"], "Track.Track")

        r = run(self.song, {"cmd": "get", "args": {"path": "live_set", "prop": "tempo"}}, self.surface)
        self.assertEqual(r["result"], 120.0)

        r = run(self.song, {"cmd": "get", "args": {"path": "live_set", "prop": "clip_trigger_quantization"}}, self.surface)
        self.assertEqual(r["result"], {"enum": "Quantization", "value": 4, "name": "q_bar"})

        self.assertEqual(run(self.song, {"cmd": "get", "args": {"path": "live_set", "prop": "undo"}}, self.surface)["error"], "bad-prop")
        self.assertEqual(run(self.song, {"cmd": "get", "args": {"path": "live_set", "prop": "nope"}}, self.surface)["error"], "bad-prop")
        self.assertEqual(run(self.song, {"cmd": "get", "args": {"path": "live_set", "prop": "_tempo"}}, self.surface)["error"], "bad-arg")
        self.assertEqual(run(self.song, {"cmd": "get", "args": {"path": "live_set _tempo"}}, self.surface)["error"], "bad-path")

    def test_set_coercion_readonly_and_expect(self):
        r = run(self.song, {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 128}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertIs(type(self.song.tempo), float)
        self.assertEqual(r["result"], {"prop": "tempo", "value": 128.0})

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set", "prop": "is_playing", "value": 1}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertIs(self.song.is_playing, True)

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set", "prop": "clip_trigger_quantization", "value": 1}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["value"]["name"], "q_8_bars")

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set", "prop": "read_only_prop", "value": "x"}}, self.surface)
        self.assertEqual(r["error"], "read-only")

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set tracks 0", "prop": "name", "value": "Kit",
                                                   "expect": {"live_set tracks 0": "Wrong"}}}, self.surface)
        self.assertEqual(r["error"], "expect-failed")
        self.assertEqual(self.song.tracks[0].name, "Drums")

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set tracks 0", "prop": "name", "value": "Kit",
                                                   "expect": {"live_set tracks 0": "Drums"}}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(self.song.tracks[0].name, "Kit")

        r = run(self.song, {"cmd": "set", "args": {"path": "live_set", "prop": "tempo"}}, self.surface)
        self.assertEqual(r["error"], "bad-arg")

    def test_children(self):
        r = run(self.song, {"cmd": "children", "args": {"path": "live_set", "prop": "tracks"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual([t["name"] for t in r["result"]], ["Drums", "Bass", "Keys"])

        r = run(self.song, {"cmd": "children", "args": {"path": "live_set", "prop": "tempo"}}, self.surface)
        self.assertEqual(r["error"], "bad-prop")

    def test_info_skips_deprecated_and_listener_api(self):
        r = run(self.song, {"cmd": "info", "args": {"path": "live_set"}}, self.surface)
        self.assertTrue(r["ok"], r)
        props = r["result"]["properties"]
        self.assertEqual(props["tempo"]["value"], 120.0)
        self.assertTrue(props["tempo"]["settable"])
        self.assertTrue(props["tempo"]["observable"])
        self.assertFalse(props["read_only_prop"]["settable"])
        self.assertIn("deprecated", props["current_input_routing"])
        self.assertNotIn("add_tempo_listener", r["result"]["functions"])
        self.assertIn("undo", r["result"]["functions"])

    def test_survey_and_signatures(self):
        s = run(self.song, {"cmd": "survey"}, self.surface)
        self.assertTrue(s["ok"], s)
        self.assertIn("Song", s["result"])
        self.assertIn("tempo", s["result"]["Song"]["Song"])

        sig = run(self.song, {"cmd": "signatures", "args": {"class": "Song.Song"}}, self.surface)
        self.assertTrue(sig["ok"], sig)
        self.assertEqual(list(sig["result"].keys()), ["Song.Song"])
        self.assertIn("undo", sig["result"]["Song.Song"])


class ValueTypesAndVectorsTest(unittest.TestCase):
    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)

    def test_new_value_type_and_vector_roundtrip(self):
        clip_path = "live_set tracks 0 clip_slots 0 clip"
        r = run(self.song, call(clip_path, "add_new_notes", [
            {"new": "Clip.MidiNoteSpecification", "args": {"pitch": 60, "start_time": 0.0, "duration": 0.5, "velocity": 90}},
            {"new": "Clip.MidiNoteSpecification", "args": [64, 0.5, 0.5, 100]},
        ]), self.surface)
        self.assertTrue(r["ok"], r)

        notes = run(self.song, call(clip_path, "get_all_notes_extended"), self.surface)
        self.assertTrue(notes["ok"], notes)
        self.assertEqual([n["pitch"] for n in notes["result"]], [60, 64])
        n0, n1 = notes["result"][0]["id"], notes["result"][1]["id"]

        r = run(self.song, {"cmd": "set", "args": {"path": "id %d" % n0, "prop": "velocity", "value": 42}}, self.surface)
        self.assertTrue(r["ok"], r)

        r = run(self.song, call(clip_path, "apply_note_modifications",
                                {"vector": "Clip.MidiNoteVector", "items": [{"id": n0}, {"id": n1}]}), self.surface)
        self.assertTrue(r["ok"], r)
        self.assertIn(("apply_note_modifications", [42, 100]), self.song.tracks[0].clip_slots[0].clip.calls)

    def test_new_rejects_private_and_unknown_classes(self):
        clip_path = "live_set tracks 0 clip_slots 0 clip"
        for spec in ({"new": "Clip._Hidden"}, {"new": "Clip.NoSuchClass"}):
            r = run(self.song, call(clip_path, "add_new_notes", [spec]), self.surface)
            self.assertEqual(r["error"], "bad-arg")


class BatchAndIdempotencyTest(unittest.TestCase):
    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)

    def test_batch_groups_undo_and_stops_on_error_by_default(self):
        steps = [
            {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 125}},
            {"cmd": "get", "args": {"path": "live_set", "prop": "no_such_prop"}},
            {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 130}},
        ]
        r = run(self.song, {"cmd": "batch", "args": {"steps": steps}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["done"], 1)
        self.assertEqual(r["result"]["total"], 3)
        self.assertEqual(len(r["result"]["steps"]), 2)
        self.assertEqual(self.song.tempo, 125.0)
        self.assertEqual(self.song.undo_steps, ["begin", "end"])

    def test_batch_continue_runs_remaining_steps(self):
        steps = [
            {"cmd": "get", "args": {"path": "live_set", "prop": "no_such_prop"}},
            {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 132}},
        ]
        r = run(self.song, {"cmd": "batch", "args": {"steps": steps, "continue": True}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["done"], 1)
        self.assertEqual(len(r["result"]["steps"]), 2)
        self.assertEqual(self.song.tempo, 132.0)

    def test_batch_disallows_nested_special_commands(self):
        for bad in ("batch", "reload", "survey", "watch"):
            r = run(self.song, {"cmd": "batch", "args": {"steps": [{"cmd": bad}]}}, self.surface)
            self.assertEqual(r["error"], "bad-arg", bad)

    def test_idempotency_key_replays_first_reply_without_rerunning(self):
        req = {"cmd": "call", "key": "k1", "args": {"path": "live_set", "fn": "undo"}}
        r1 = run(self.song, req, self.surface)
        r2 = run(self.song, req, self.surface)
        self.assertTrue(r1["ok"])
        self.assertNotIn("replayed", r1)
        self.assertTrue(r2["ok"])
        self.assertIs(r2["replayed"], True)
        self.assertEqual(len(self.song.calls), 1)


class _StreamConn(object):
    def __init__(self):
        self.streaming = False
        self.alive = True
        self.sent = []
        self.closers = []


class _StreamSurface(FakeSurface):
    def __init__(self, song):
        FakeSurface.__init__(self, song)
        self.lcli_conn = _StreamConn()

    def lcli_send(self, conn, obj):
        if not conn.alive:
            return False
        conn.sent.append(obj)
        return True

    def lcli_on_close(self, conn, fn):
        conn.closers.append(fn)

    def lcli_alive(self, conn):
        return conn.alive


class WatchAndTickTest(unittest.TestCase):
    def setUp(self):
        self.song = world()
        self.surface = _StreamSurface(self.song)

    def test_watch_initial_change_watching_and_close_cleanup(self):
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"}]}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertTrue(self.surface.lcli_conn.streaming)
        self.assertEqual(r["result"]["watching"][0]["value"], 120.0)

        w = run(self.song, {"cmd": "watching"}, self.surface)
        self.assertEqual(len(w["result"]), 1)

        self.song.tempo = 128.0
        self.assertEqual(len(self.surface.lcli_conn.sent), 1)
        self.assertEqual(self.surface.lcli_conn.sent[0]["event"], "change")
        self.assertEqual(self.surface.lcli_conn.sent[0]["value"], 128.0)

        for fn in list(self.surface.lcli_conn.closers):
            fn()
        self.assertEqual(run(self.song, {"cmd": "watching"}, self.surface)["result"], [])
        self.assertEqual(self.song._tempo_listeners, [])

    def test_watch_wildcard_skips_refused_listener(self):
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "*"}]}}, self.surface)
        self.assertTrue(r["ok"], r)
        watched_props = {s["prop"] for s in r["result"]["watching"]}
        self.assertIn("tempo", watched_props)
        self.assertIn("is_playing", watched_props)
        skipped_props = {s["prop"] for s in r["result"].get("skipped", [])}
        self.assertIn("refused_metric", skipped_props)

    def test_watch_coalesced_every_and_gone_on_tick(self):
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"}], "every": 50}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.song.tempo = 121.0
        self.song.tempo = 122.0
        self.assertEqual(self.surface.lcli_conn.sent, [])
        handlers.tick(self.surface)
        self.assertEqual(len(self.surface.lcli_conn.sent), 1)
        self.assertEqual(self.surface.lcli_conn.sent[0]["value"], 122.0)

        self.song._dead = True
        handlers.tick(self.surface)
        self.assertEqual(self.surface.lcli_conn.sent[-1]["event"], "gone")
        self.assertEqual(run(self.song, {"cmd": "watching"}, self.surface)["result"], [])

    def test_watch_errors(self):
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "read_only_prop"}]}}, self.surface)
        self.assertEqual(r["error"], "not-observable")
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set tempo", "prop": "tempo"}]}}, self.surface)
        self.assertEqual(r["error"], "not-observable")


class BrowserCommandsTest(unittest.TestCase):
    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)
        app = Live.Application.get_application()
        self._old_browser = app.browser
        b = Live.Browser.Browser(self.song)
        reverb = Live.Browser.BrowserItem("Reverb", is_loadable=True, is_device=True, uri="query:AudioFx#Reverb",
                                          children=[Live.Browser.BrowserItem("Hall.adv", is_loadable=True, uri="query:AudioFx#Reverb:Hall")])
        delay = Live.Browser.BrowserItem("Delay", is_loadable=True, is_device=True, uri="query:AudioFx#Delay")
        synth = Live.Browser.BrowserItem("Synth", is_loadable=True, is_device=True, uri="query:Inst#Synth", replaces_existing=True)
        b.audio_effects = Live.Browser.BrowserItem("audio_effects", is_folder=True, children=[reverb, delay])
        b.instruments = Live.Browser.BrowserItem("instruments", is_folder=True, children=[synth])
        echo = Live.Browser.BrowserItem("Echo", is_loadable=True, is_device=True, uri="userfolder:/tmp#Echo.amxd")
        b.user_folders = [Live.Browser.BrowserItem("My Devices", is_folder=True, children=[echo])]
        app.browser = b
        self.browser = b

    def tearDown(self):
        Live.Application.get_application().browser = self._old_browser

    def test_browse_roots_and_folders(self):
        r = run(self.song, {"cmd": "browse"}, self.surface)
        self.assertTrue(r["ok"], r)
        roots = [item["root"] for item in r["result"]]
        self.assertIn("audio_effects", roots)
        self.assertIn("My Devices", roots)
        places = [item for item in r["result"] if item.get("place")]
        self.assertEqual(len(places), 1)

        r = run(self.song, {"cmd": "browse", "args": {"path": "audio_effects/Reverb"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual([c["name"] for c in r["result"]], ["Hall.adv"])

    def test_search_and_token_pagination(self):
        r = run(self.song, {"cmd": "search", "args": {"text": "hall", "roots": ["audio_effects"], "loadable": True}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertTrue(r["result"]["done"])
        self.assertEqual([m["name"] for m in r["result"]["matches"]], ["Hall.adv"])

        old_budget = handlers.SEARCH_BUDGET_S
        handlers.SEARCH_BUDGET_S = -1.0  # force zero items per chunk -> token returned immediately
        try:
            r1 = run(self.song, {"cmd": "search", "args": {"text": "reverb", "roots": ["audio_effects"]}}, self.surface)
            self.assertFalse(r1["result"]["done"])
            tok = r1["result"]["token"]
        finally:
            handlers.SEARCH_BUDGET_S = old_budget
        r2 = run(self.song, {"cmd": "search", "args": {"token": tok}}, self.surface)
        self.assertTrue(r2["result"]["done"])
        self.assertEqual([m["name"] for m in r2["result"]["matches"]], ["Reverb"])

    def test_load_position_replace_and_replaced_report(self):
        r = run(self.song, {"cmd": "load", "args": {"item": "My Devices/Echo.amxd", "track": "live_set tracks 0", "position": 0}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["loaded"]["name"], "Echo")
        self.assertEqual(r["result"]["index"], 0)
        self.assertEqual(r["result"]["devices"], ["Echo", "EQ Drums"])

        # hot-swap clears hotswap_target afterward
        r = run(self.song, {"cmd": "load", "args": {"item": "audio_effects/Delay", "replace": "live_set tracks 0 devices 0"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertIsNone(self.browser.hotswap_target)
        self.assertEqual(r["result"]["devices"], ["Delay", "EQ Drums"])

        # instrument replacing existing device reports replaced
        r = run(self.song, {"cmd": "load", "args": {"item": "instruments/Synth", "track": "live_set tracks 1"}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["replaced"], ["EQ Bass"])

        # non-loadable folder refused
        r = run(self.song, {"cmd": "load", "args": {"item": "audio_effects", "track": "live_set tracks 0"}}, self.surface)
        self.assertEqual(r["error"], "bad-arg")


class HandlersReliabilityTest(unittest.TestCase):
    """Phase 2B: B4, B8, B9, B10, S12."""

    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)
        self.cap = handlers.REGISTRY_CAP
        self.addCleanup(setattr, handlers, "REGISTRY_CAP", self.cap)

    def add_command(self, name, fn):
        handlers.COMMANDS[name] = fn
        self.addCleanup(handlers.COMMANDS.pop, name, None)

    # B4
    def test_tick_coalescing_survives_a_backward_wall_clock(self):
        import itertools
        from unittest import mock
        surface = _StreamSurface(self.song)
        backwards = itertools.count(1e9, -3600.0)  # every read is an hour earlier
        with mock.patch.object(handlers.time, "time", side_effect=lambda: next(backwards)):
            run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"}], "every": 50}}, surface)
            self.song.tempo = 121.0
            handlers.tick(surface)
            self.song.tempo = 122.0
            time.sleep(0.06)
            handlers.tick(surface)
        self.assertEqual([e["value"] for e in surface.lcli_conn.sent], [121.0, 122.0])

    def test_search_budget_survives_a_backward_wall_clock(self):
        import itertools
        from unittest import mock
        app = Live.Application.get_application()
        old = app.browser
        self.addCleanup(setattr, app, "browser", old)
        b = Live.Browser.Browser(self.song)
        b.audio_effects = Live.Browser.BrowserItem("audio_effects", is_folder=True, children=[
            Live.Browser.BrowserItem("Reverb", is_loadable=True, is_device=True)])
        b.user_folders = []
        app.browser = b
        backwards = itertools.count(1e9, -3600.0)
        with mock.patch.object(handlers, "SEARCH_BUDGET_S", 0.0), \
                mock.patch.object(handlers.time, "time", side_effect=lambda: next(backwards)):
            r = run(self.song, {"cmd": "search", "args": {"text": "reverb", "roots": ["audio_effects"]}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertFalse(r["result"]["done"], "an exhausted budget must hand back a token")

    # B8
    def test_batch_with_a_bad_step_changes_nothing(self):
        set_tempo = {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 140}}
        for bad in ({"cmd": "watch"}, 5, {"cmd": "get", "args": [1]}):
            r = run(self.song, {"cmd": "batch", "args": {"steps": [set_tempo, bad]}}, self.surface)
            self.assertEqual(r["error"], "bad-arg", (bad, r))
            self.assertIn("step 1", r["message"])
            self.assertEqual(self.song.tempo, 120.0, bad)
        self.assertEqual(self.song.undo_steps, [])

    def test_batch_keeps_the_warnings_of_every_step(self):
        import warnings
        self.add_command("warn1", lambda surface, args: warnings.warn("first") or 1)
        self.add_command("warn2", lambda surface, args: warnings.warn("second") or 2)
        r = run(self.song, {"cmd": "batch", "args": {"steps": [{"cmd": "warn1"}, {"cmd": "warn2"}]}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r.get("warnings"), ["first", "second"])

    def test_batch_continue_records_an_unexpected_exception(self):
        def boom(surface, args):
            raise RuntimeError("boom")
        self.add_command("boom", boom)
        steps = [{"cmd": "boom"}, {"cmd": "set", "args": {"path": "live_set", "prop": "tempo", "value": 133}}]
        r = run(self.song, {"cmd": "batch", "args": {"steps": steps, "continue": True}}, self.surface)
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["result"]["steps"][0]["error"], "exception")
        self.assertEqual(r["result"]["done"], 1)
        self.assertEqual(self.song.tempo, 133.0)
        # without continue the whole batch still replies "exception", as before
        r = run(self.song, {"cmd": "batch", "args": {"steps": steps}}, self.surface)
        self.assertEqual(r["error"], "exception")

    # B9
    def test_watch_registers_one_closer_per_connection(self):
        surface = _StreamSurface(self.song)
        conn = surface.lcli_conn
        tempo = {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"}]}}
        for _ in range(3):
            self.assertTrue(run(self.song, tempo, surface)["ok"])
        r = run(self.song, {"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"},
                                                               {"path": "live_set", "prop": "read_only_prop"}]}}, surface)
        self.assertEqual(r["error"], "not-observable")
        self.assertEqual(len(conn.closers), 1)
        self.assertEqual(len(run(self.song, {"cmd": "watching"}, surface)["result"]), 3)
        conn.closers[0]()
        self.assertEqual(run(self.song, {"cmd": "watching"}, surface)["result"], [])
        self.assertEqual(self.song._tempo_listeners, [])

    # B10
    def test_registry_evicts_the_least_recently_used_id(self):
        handlers.REGISTRY_CAP = 3
        a, b, c, d = (Live.Clip.MidiNote(n) for n in range(4))
        ia, ib, ic = (handlers._id_for(self.surface, x) for x in (a, b, c))
        handlers._obj_for_id(self.surface, ia)  # a is used again
        handlers._id_for(self.surface, d)
        by_id = handlers._registry(self.surface)["by_id"]
        self.assertIn(ia, by_id)
        self.assertNotIn(ib, by_id)
        handlers._id_for(self.surface, c)  # c is handed out again
        handlers._id_for(self.surface, Live.Clip.MidiNote(9))
        self.assertIn(ic, by_id)

    def test_a_vector_over_the_cap_leaves_no_parent_behind(self):
        handlers.REGISTRY_CAP = 5
        vec = Live.Clip.MidiNoteVector([Live.Clip.MidiNote(p) for p in range(8)])
        handlers._plain(self.surface, vec)
        reg = handlers._registry(self.surface)
        self.assertTrue(set(reg.get("vector_of", {})) <= set(reg["by_id"]), (reg.get("vector_of"), list(reg["by_id"])))

    def test_write_commands_constant_is_gone(self):
        self.assertFalse(hasattr(handlers, "WRITE_COMMANDS"))

    # S12
    def test_malformed_input_is_bad_arg_or_bad_path_not_exception(self):
        clip = "live_set tracks 0 clip_slots 0 clip"
        cases = [
            ({"cmd": "get", "args": [1]}, "bad-arg"),
            ({"cmd": "get", "args": {"path": "live_set tracks --1"}}, "bad-path"),
            ({"cmd": "get", "args": {"path": "live_set", "prop": 5}}, "bad-arg"),
            (call(clip, "apply_note_modifications", {"id": True}), "bad-arg"),
            (call(clip, "apply_note_modifications", {"id": "x"}), "bad-arg"),
            (call(clip, "apply_note_modifications", {"vector": "Clip.MidiNoteVector", "items": [{"id": 99999}]}), "bad-id"),
            (call(clip, "add_new_notes", [{"new": "Clip.MidiNoteSpecification", "args": {"pitch": {"id": 99999}}}]), "bad-id"),
            ({"cmd": "watch", "args": {"subs": [{"path": "live_set", "prop": "tempo"}], "every": "abc"}}, "bad-arg"),
            ({"cmd": "load", "args": {"item": {"id": "7"}}}, "bad-arg"),
        ]
        surface = _StreamSurface(self.song)
        for req, code in cases:
            r = run(self.song, req, surface)
            self.assertEqual(r.get("error"), code, (req, r))
        self.assertEqual(run(self.song, {"cmd": "watching"}, surface)["result"], [])

    def test_search_limit_and_depth_must_be_positive_integers(self):
        for extra in ({"limit": "x"}, {"limit": -1}, {"depth": 2.5}, {"limit": True}):
            args = dict({"text": "reverb", "roots": []}, **extra)
            r = run(self.song, {"cmd": "search", "args": args}, self.surface)
            self.assertEqual(r.get("error"), "bad-arg", (extra, r))


class HandlerHotPathsTest(unittest.TestCase):
    """Phase 3B: B3 and the S12 hot paths."""

    def setUp(self):
        self.song = world()
        self.surface = FakeSurface(self.song)

    def test_search_walks_a_wide_folder_in_linear_time(self):
        from unittest import mock
        app = Live.Application.get_application()
        old = app.browser
        self.addCleanup(setattr, app, "browser", old)
        b = Live.Browser.Browser(self.song)
        n = 300000
        b.audio_effects = Live.Browser.BrowserItem("audio_effects", is_folder=True, children=[
            Live.Browser.BrowserItem("fx%d" % i) for i in range(n)])
        b.user_folders = []
        app.browser = b
        with mock.patch.object(handlers, "SEARCH_BUDGET_S", 600):
            t0 = time.monotonic()
            r = run(self.song, {"cmd": "search", "args": {"text": "nomatch", "roots": ["audio_effects"]}}, self.surface)
            took = time.monotonic() - t0
        self.assertTrue(r["result"]["done"], r)
        self.assertEqual(r["result"]["visited"], n + 1)
        self.assertLess(took, 2.0, "searching %d items took %.2f s" % (n, took))

    def test_idempotency_cache_keeps_the_newest_keys(self):
        for i in range(handlers.IDEMPOTENCY_CACHE + 10):
            run(self.song, {"cmd": "ping", "key": "k%d" % i}, self.surface)
        cache = self.surface._lcli_replies
        self.assertEqual(len(cache), handlers.IDEMPOTENCY_CACHE)
        self.assertNotIn("k9", cache)
        self.assertIn("k10", cache)
        self.assertIs(run(self.song, {"cmd": "ping", "key": "k265"}, self.surface).get("replayed"), True)
        self.assertNotIn("replayed", run(self.song, {"cmd": "ping", "key": "k0"}, self.surface))

    def test_idempotency_cache_left_by_an_older_version_and_unhashable_keys(self):
        old = {"ok": True, "result": "old"}
        self.surface._lcli_replies = [("a", old), (["x", 1], old)]  # the list format before Phase 3
        r = run(self.song, {"cmd": "ping", "key": "a"}, self.surface)
        self.assertEqual((r["result"], r["replayed"]), ("old", True))
        r = run(self.song, {"cmd": "ping", "key": ["x", 1]}, self.surface)
        self.assertEqual((r["result"], r["replayed"]), ("old", True))
        run(self.song, {"cmd": "ping", "key": {"b": 1, "a": 2}}, self.surface)
        r = run(self.song, {"cmd": "ping", "key": {"a": 2, "b": 1}}, self.surface)
        self.assertIs(r.get("replayed"), True)

    def test_a_numeric_path_step_indexes_without_copying(self):
        class NoCopy(list):
            def __iter__(self):
                raise AssertionError("the whole sequence was copied")

        self.song.things = NoCopy(["a", "b", "c"])
        self.assertEqual(handlers._resolve(self.surface, "live_set things 2"), "c")
        self.song.things = ["a", "b", "c"]
        self.assertEqual(handlers._resolve(self.surface, "live_set things -1"), "c")
        with self.assertRaises(handlers.CommandError) as cm:
            handlers._resolve(self.surface, "live_set things 9")
        self.assertEqual(cm.exception.code, "bad-path")

    def test_a_guarded_delete_resolves_each_expect_path_once(self):
        from unittest import mock
        seen = []
        real = handlers._resolve

        def counting(surface, path):
            seen.append(path)
            return real(surface, path)

        with mock.patch.object(handlers, "_resolve", counting):
            r = run(self.song, call("live_set", "delete_track", 1, expect={"live_set tracks 1": "Bass"}))
        self.assertTrue(r["ok"], r)
        self.assertEqual(seen.count("live_set tracks 1"), 1, seen)

    def test_load_reads_the_device_list_once_after_loading(self):
        app = Live.Application.get_application()
        old = app.browser
        self.addCleanup(setattr, app, "browser", old)
        b = Live.Browser.Browser(self.song)
        b.audio_effects = Live.Browser.BrowserItem("audio_effects", is_folder=True, children=[
            Live.Browser.BrowserItem("Delay", is_loadable=True, is_device=True, uri="query:AudioFx#Delay")])
        b.user_folders = []
        app.browser = b
        reads = []

        class Counting(list):
            def __iter__(self):  # count only the reads handlers.py makes, not the stub's own
                import sys
                if sys._getframe(1).f_code.co_filename == handlers.__file__:
                    reads.append(1)
                return list.__iter__(self)

        track = self.song.tracks[0]
        track.devices = Counting(track.devices)
        for extra, most in (({}, 2), ({"position": 0}, 3)):
            del reads[:]
            args = dict({"item": "audio_effects/Delay", "track": "live_set tracks 0"}, **extra)
            r = run(self.song, {"cmd": "load", "args": args}, self.surface)
            self.assertTrue(r["ok"], r)
            self.assertLessEqual(len(reads), most, (extra, len(reads)))
            self.assertEqual(r["result"]["devices"], [d.name for d in list.__iter__(track.devices)])


if __name__ == "__main__":
    unittest.main()
