# Command handlers for Live13CLI. Runs on Live's main thread only.
# Reloadable: `live13cli reload` re-imports this module. State that must
# survive a reload (the id registry) lives on the surface object.
from __future__ import absolute_import

import collections
import json
import sys
import time
import warnings

import Live

VERSION = "0.7.0"


# Properties Live 13 marks deprecated (each read logs a DeprecationWarning as an
# error in Log.txt, once per session). info lists them without reading them.
# Source: Live 13's Log.txt.
DEPRECATED = {
    "current_input_routing": "input_routing_type",
    "current_input_sub_routing": "input_routing_channel",
    "current_output_routing": "output_routing_type",
    "current_output_sub_routing": "output_routing_channel",
    "input_routings": "available_input_routing_types",
    "input_sub_routings": "available_input_routing_channels",
    "output_routings": "available_output_routing_types",
    "output_sub_routings": "available_output_routing_channels",
}


class CommandError(Exception):
    def __init__(self, code, message):
        Exception.__init__(self, message)
        self.code = code
        self.message = message


def dispatch(surface, cmd, args):
    """Run one command and return its result. Python warnings raised meanwhile are
    kept on surface._lcli_warnings instead of reaching Live's log."""
    fn = COMMANDS.get(cmd)
    if fn is None:
        raise CommandError("unknown-command", "unknown command %r; known: %s" % (cmd, ", ".join(sorted(COMMANDS))))
    with warnings.catch_warnings(record=True) as caught:
        warnings.simplefilter("always")
        try:
            return fn(surface, args)
        finally:
            # merge, not overwrite: batch steps each dispatch, and _run_once resets the list per request
            surface._lcli_warnings = sorted(set(getattr(surface, "_lcli_warnings", None) or ()) |
                                            set(str(w.message) for w in caught))


IDEMPOTENCY_CACHE = 256


def run(surface, request):
    """One request -> one reply dict. The Remote Script's __init__ delegates here,
    so the whole request path is reloadable.
    A request with "key" is run at most once per script instance: a repeat gets the
    first reply back with "replayed": true (idea from 6uclz1/ableton-cli)."""
    key = _cache_key(request.get("key"))
    cache = getattr(surface, "_lcli_replies", None)
    if not isinstance(cache, dict):  # absent, or the list an older handlers.py left before a reload
        cache = surface._lcli_replies = dict((_cache_key(k), r) for k, r in (cache or ()))
    if key is not None:
        r = cache.get(key)
        if r is not None:
            r = dict(r)
            r["replayed"] = True
            return r
    reply = _run_once(surface, request)
    if key is not None:
        cache[key] = reply  # dicts keep insertion order: the first key is the oldest
        while len(cache) > IDEMPOTENCY_CACHE:
            del cache[next(iter(cache))]
    return reply


def _cache_key(key):
    """A dict key for an idempotency key; a JSON list or object becomes its canonical text."""
    try:
        hash(key)
        return key
    except TypeError:
        return ("json", json.dumps(key, sort_keys=True))


def _run_once(surface, request):
    surface._lcli_warnings = []
    surface._lcli_unsafe = request.get("unsafe") is True
    try:
        args = request.get("args") or {}
        if not isinstance(args, dict):
            raise CommandError("bad-arg", "args must be a JSON object")
        result = dispatch(surface, request.get("cmd"), args)
        reply = {"ok": True, "result": result}
    except CommandError as e:
        reply = {"ok": False, "error": e.code, "message": e.message}
    except Exception as e:
        reply = {"ok": False, "error": "exception", "message": repr(e)}
    if surface._lcli_warnings:
        reply["warnings"] = surface._lcli_warnings
    return reply


# ---- validity, ids, paths ----

try:
    from _MxDCore.LomUtils import liveobj_valid as _mxd_valid, LomPathCalculator as _PathCalc
except Exception:  # not in Live, or Live moved them
    _mxd_valid = None
    _PathCalc = None


def _valid(obj):
    if obj is None:
        return False
    if _mxd_valid is not None:
        try:
            return bool(_mxd_valid(obj))
        except Exception:
            return False
    return True


def _is_live_object(value):
    return hasattr(value, "_live_ptr")


def _registry(surface):
    reg = getattr(surface, "_lcli_ids", None)
    if reg is None:
        reg = {"next": 1, "by_key": {}, "by_id": {}}
        surface._lcli_ids = reg
    return reg


REGISTRY_CAP = 100000  # ids kept; past it the oldest are forgotten (their ids read bad-id)


def _is_callable_value(value):
    """A function or bound method: never given an id, never accepted as an argument."""
    return callable(value) and not _is_live_object(value)


def _id_for(surface, obj):
    if _is_callable_value(obj):
        raise CommandError("bad-arg", "functions get no id (call them with call)")
    reg = _registry(surface)
    key = obj._live_ptr if _is_live_object(obj) else ("py", id(obj))
    oid = reg["by_key"].get(key)
    if oid is None:
        oid = reg["next"]
        reg["next"] += 1
        reg["by_key"][key] = oid
        reg.setdefault("key_of", {})[oid] = key
        while len(reg["by_id"]) >= REGISTRY_CAP:  # evict the oldest id (dicts keep insertion order)
            old = next(iter(reg["by_id"]))
            del reg["by_id"][old]
            reg["by_key"].pop(reg["key_of"].pop(old, None), None)
            reg.get("vector_of", {}).pop(old, None)
    reg["by_id"].pop(oid, None)  # refresh the wrapper we hold and mark it recently used
    reg["by_id"][oid] = obj
    return oid


def _obj_for_id(surface, oid):
    by_id = _registry(surface)["by_id"]
    obj = by_id.pop(oid, None)
    if obj is not None:
        by_id[oid] = obj  # most recently used last: eviction takes the least recently used
    if obj is None:
        raise CommandError("bad-id", "no object with id %d (ids come from earlier replies; past %d ids the oldest are forgotten)" % (oid, REGISTRY_CAP))
    if _is_live_object(obj) and not _valid(obj):
        raise CommandError("stale-id", "object id %d no longer exists in Live" % oid)
    return obj


def _path_of(obj):
    if _PathCalc is None:
        return None
    try:
        comps = _PathCalc(obj, None).path_components
        return " ".join(str(c) for c in comps) if comps else None
    except Exception:
        return None


def _tokens(path):
    if isinstance(path, (list, tuple)):
        return [str(t) for t in path]
    return str(path).split()


def _resolve(surface, path):
    tokens = _tokens(path)
    if not tokens:
        raise CommandError("bad-path", "empty path")
    head = tokens[0]
    if head == "live_set":
        obj, rest = surface.song(), tokens[1:]
    elif head == "live_app":
        obj, rest = Live.Application.get_application(), tokens[1:]
    elif head == "id":
        if len(tokens) < 2 or not tokens[1].isdigit():
            raise CommandError("bad-path", "'id' must be followed by a number")
        obj, rest = _obj_for_id(surface, int(tokens[1])), tokens[2:]
    else:
        raise CommandError("bad-path", "path must start with live_set, live_app or id N")
    walked = tokens[: len(tokens) - len(rest)]
    for tok in rest:
        if tok.startswith("_"):
            raise CommandError("bad-path", "private names are not reachable: %r" % tok)
        try:
            if tok.isdigit():
                try:  # Live's vectors index directly; copying the whole list per hop is only the fallback
                    obj = obj[int(tok)]
                except (TypeError, KeyError):
                    obj = list(obj)[int(tok)]
            elif tok[:1] == "-" and tok[1:].isdigit():
                obj = list(obj)[int(tok)]  # negative: not every Live vector takes it
            else:
                obj = getattr(obj, tok)
        except (IndexError, AttributeError, TypeError, ValueError) as e:
            raise CommandError("bad-path", "%s -> %r failed: %s" % (" ".join(walked), tok, e))
        walked.append(tok)
    if _is_live_object(obj) and not _valid(obj):
        raise CommandError("stale-id", "%s no longer exists in Live" % " ".join(walked))
    return obj


# ---- values in and out ----

def _is_sequence(value):
    return isinstance(value, (list, tuple)) or type(value).__name__.endswith("Vector")


def _summary(surface, obj):
    name = getattr(obj, "name", None)
    return {
        "id": _id_for(surface, obj),
        "type": "%s.%s" % (type(obj).__module__.replace("Live.", ""), type(obj).__name__),
        "name": name if isinstance(name, str) else None,
        "path": _path_of(obj),
    }


def _plain(surface, value, expand=True):
    if value is None or isinstance(value, (bool, float, str)):
        return value
    if isinstance(value, int):
        if type(value) is int:
            return value
        return {"enum": type(value).__name__, "value": int(value), "name": str(value).split(".")[-1]}
    if _is_live_object(value):
        return _summary(surface, value)
    if _is_sequence(value):
        items = list(value)
        if expand:
            out = [_plain(surface, v, expand=False) for v in items]
            if type(value).__name__.endswith("Vector"):
                # remember the Live vector each item came from, so the edited items
                # can be handed back as that same vector (Live vectors cannot be built
                # from Python, e.g. MidiNoteVector for apply_note_modifications)
                reg = _registry(surface)
                parents = reg.setdefault("vector_of", {})
                for d in out:
                    # an id already evicted (vector over REGISTRY_CAP) must not be re-added: it would never be freed
                    if isinstance(d, dict) and "id" in d and d["id"] in reg["by_id"]:
                        parents[d["id"]] = value
            return out
        return {"count": len(items)}
    return _value_fields(surface, value)


def _value_fields(surface, value):
    """An object Live hands back that is not a pointer-backed Live object (MidiNote,
    RoutingType, BrowserItem, ...): an id, so it can be passed back to a function,
    plus its readable fields."""
    if _is_callable_value(value):  # no id: a registered method could be passed back as a listener
        return {"type": "method", "name": getattr(value, "__name__", None), "callable": True}
    out = {"id": _id_for(surface, value), "type": type(value).__name__}
    for n in dir(type(value)):
        if n.startswith("_"):
            continue
        member = getattr(type(value), n, None)
        if not (isinstance(member, property) or type(member).__name__ in ("property", "getset_descriptor")):
            continue
        try:
            v = getattr(value, n)
        except Exception:
            continue
        if v is None or isinstance(v, (bool, int, float, str)):
            out[n] = v if type(v) in (bool, int, float, str, type(None)) else int(v)
        elif _is_live_object(v):
            out[n] = _summary(surface, v)
    if len(out) == 2:
        out["repr"] = repr(value)[:200]
    return out


def _live_class(name):
    """'Clip.MidiNoteSpecification' -> Live.Clip.MidiNoteSpecification."""
    obj = Live
    for part in name.split("."):
        if part.startswith("_"):
            raise CommandError("bad-arg", "private names are not reachable: %r" % name)
        obj = getattr(obj, part, None)
        if obj is None:
            raise CommandError("bad-arg", "no Live class %r" % name)
    if not isinstance(obj, type):
        raise CommandError("bad-arg", "%r is not a class" % name)
    return obj


def _not_callable(value):
    if _is_callable_value(value):
        raise CommandError("bad-arg", "a function cannot be passed as an argument")
    return value


def _arg_in(surface, value):
    """JSON argument -> Python value.
    {"id": N} / {"path": "..."}: a Live object.
    {"new": "Module.Class", "args": {...} or [...]}: build one of Live's value types,
      e.g. Clip.MidiNoteSpecification for add_new_notes.
    Lists become tuples (Live's functions take tuples)."""
    if isinstance(value, dict):
        if set(value) == {"id"}:
            return _not_callable(_obj_for_id(surface, _int_id(value["id"])))
        if set(value) == {"path"}:
            return _not_callable(_resolve(surface, value["path"]))
        if "vector" in value and set(value) <= {"vector", "items"}:
            # {"vector": "Clip.MidiNoteVector", "items": [{"id": N}, ...]}: one of Live's
            # vector types filled with objects, e.g. notes read with get_all_notes_extended,
            # changed with `set id N --prop velocity`, passed to apply_note_modifications.
            items = value.get("items") or []
            parents = _registry(surface).get("vector_of", {})
            ids = [i.get("id") for i in items if isinstance(i, dict)]
            vecs = [parents.get(i) for i in ids]
            if ids and len(ids) == len(items) and all(v is not None and v is vecs[0] for v in vecs) and len(list(vecs[0])) == len(ids):
                return vecs[0]  # the vector Live returned, with its items edited in place
            try:
                vec = _live_class(str(value["vector"]))()
            except CommandError:
                raise
            except Exception as e:
                raise CommandError("bad-arg", "%s cannot be built from Python (%s): pass all the items of a vector Live returned" % (value["vector"], e))
            for item in items:
                try:
                    vec.append(_arg_in(surface, item))
                except CommandError:
                    raise
                except Exception as e:
                    raise CommandError("bad-arg", "%s.append(%r): %s" % (value["vector"], item, e))
            return vec
        if "new" in value and set(value) <= {"new", "args"}:
            cls = _live_class(str(value["new"]))
            a = value.get("args") or {}
            try:
                if isinstance(a, dict):
                    return cls(**dict((k, _arg_in(surface, v)) for k, v in a.items()))
                return cls(*[_arg_in(surface, v) for v in a])
            except CommandError:
                raise
            except Exception as e:
                raise CommandError("bad-arg", "%s(%r): %s" % (value["new"], a, e))
        raise CommandError("bad-arg", "object arguments are {\"id\": N}, {\"path\": \"...\"}, {\"new\": \"Module.Class\", \"args\": ...} or {\"vector\": \"Module.Vector\", \"items\": [...]}")
    if isinstance(value, list):
        return tuple(_arg_in(surface, v) for v in value)
    return value


def _int_id(value):
    if type(value) is not int:  # bool is an int subclass; "5", 5.5 and null are not ids
        raise CommandError("bad-arg", "an id is an integer, got %r" % (value,))
    return value


def _number_arg(args, name, default, integer=False):
    """A numeric argument (missing, null or 0 gives the default), never a bool, NaN, infinite or negative."""
    v = args.get(name) or default
    if isinstance(v, bool) or not isinstance(v, (int, float)) or v != v or v in (float("inf"), float("-inf")) or v < 0:
        raise CommandError("bad-arg", "%s must be a non-negative number, got %r" % (name, args.get(name)))
    if integer:
        if v != int(v):
            raise CommandError("bad-arg", "%s must be an integer, got %r" % (name, args.get(name)))
        return int(v)
    return float(v)


def _coerce_like(current, value):
    if isinstance(current, bool) or isinstance(value, bool):
        return bool(value)
    if isinstance(current, float) and isinstance(value, int):
        return float(value)
    if isinstance(current, int) and type(current) is not int and isinstance(value, int):
        try:
            return type(current)(value)  # Live enum
        except Exception:
            return value
    return value


def _member_name(name, what):
    if not name:
        raise CommandError("bad-arg", "missing %s name" % what)
    if not isinstance(name, str):
        raise CommandError("bad-arg", "%s name must be a string, got %r" % (what, name))
    if name.startswith("_"):
        raise CommandError("bad-arg", "private names are not reachable: %r" % name)
    return name


# ---- undo steps and guards ----

class _UndoStep(object):
    """Each write is one undo step in Live (idea from whybothercoding and livebridge).
    Nested steps (inside a batch) join the outer one."""

    def __init__(self, surface):
        self.surface = surface

    def __enter__(self):
        depth = getattr(self.surface, "_lcli_undo_depth", 0)
        self.surface._lcli_undo_depth = depth + 1
        if depth == 0:
            try:
                self.surface.song().begin_undo_step()
            except Exception:
                pass
        return self

    def __exit__(self, *exc):
        self.surface._lcli_undo_depth -= 1
        if self.surface._lcli_undo_depth == 0:
            try:
                self.surface.song().end_undo_step()
            except Exception:
                pass
        return False


DESTRUCTIVE_PREFIXES = ("delete_", "remove_")

# Functions the README documents as crashing or blocking Live, refused unless the
# request carries "unsafe": true. The reason is quoted in the error.
UNSAFE_FUNCTIONS = {
    "store_chosen_bank": "known to crash Live",
    "show_on_the_fly_message": "blocks Live until a dialog is answered",
    "set_notes": "blocks Live until a dialog is answered",
    "remove_notes": "blocks Live until a dialog is answered",
    "replace_selected_notes": "blocks Live until a dialog is answered",
}


def _check_unsafe(surface, name, args):
    why = UNSAFE_FUNCTIONS.get(name)
    if why and not (args.get("unsafe") is True or getattr(surface, "_lcli_unsafe", False)):
        raise CommandError("unsafe", "%s is refused: %s; pass --unsafe (\"unsafe\": true) to call it anyway; nothing was run" % (name, why))


def _check_expect(surface, args):
    """--expect {"<path>": "<name>", ...}: every object must exist with that name.
    Returns the checked (name, object) pairs; empty when there is no expect."""
    expect = args.get("expect")
    if not expect:
        return []
    if not isinstance(expect, dict):
        raise CommandError("bad-arg", "expect is a JSON map {\"<path>\": \"<name>\"}")
    checked = []
    for path, want in expect.items():
        obj = _resolve(surface, path)
        got = getattr(obj, "name", None)
        if got != want:
            raise CommandError("expect-failed", "%s is %r, expected %r; nothing was run" % (path, got, want))
        checked.append((want, obj))
    return checked


# child list each delete function indexes, on the object the call is made on
_DELETE_LISTS = {"delete_track": "tracks", "delete_return_track": "return_tracks",
                 "delete_scene": "scenes", "delete_device": "devices"}


def _destroy_target(obj, name, call_args):
    """The object a delete_* call destroys, or None when it cannot be derived from the call."""
    lst = _DELETE_LISTS.get(name)
    if lst is not None:
        if len(call_args) != 1 or type(call_args[0]) is not int:
            raise CommandError("bad-arg", "%s takes one integer index; nothing was run" % name)
        try:
            items = list(getattr(obj, lst))
        except Exception:
            return None
        if not 0 <= call_args[0] < len(items):
            raise CommandError("bad-arg", "%s(%d): index out of range (%d %s); nothing was run" % (name, call_args[0], len(items), lst))
        return items[call_args[0]]
    if name == "delete_clip":
        if call_args:  # Track.delete_clip(clip)
            if len(call_args) != 1 or not _is_live_object(call_args[0]):
                raise CommandError("bad-arg", "delete_clip takes one clip; nothing was run")
            return call_args[0]
        clip = getattr(obj, "clip", None)  # ClipSlot.delete_clip()
        if clip is None:
            raise CommandError("bad-arg", "the slot has no clip; nothing was run")
        return clip
    return None


def _same_object(a, b):
    if _is_live_object(a) and _is_live_object(b):
        return a._live_ptr == b._live_ptr
    return a is b


def _guard_destructive(surface, obj, name, call_args, args):
    """delete_* / remove_* need --force, or --expect naming the exact object the call
    destroys with its current name (every other expect entry must match too)."""
    checked = _check_expect(surface, args)
    if not name.startswith(DESTRUCTIVE_PREFIXES) or args.get("force"):
        return
    hint = "--expect '{\"<path of the target>\": \"<its name>\"}' or pass --force; nothing was run"
    target = _destroy_target(obj, name, call_args)
    if target is None:
        raise CommandError(
            "needs-expect",
            "%s removes something that cannot be matched to one object, so --expect cannot confirm it: pass --force; nothing was run" % name)
    if not checked:
        raise CommandError("needs-expect", "%s removes %r: confirm it with %s" % (name, getattr(target, "name", None), hint))
    for want, obj in checked:  # the objects _check_expect resolved: each path is resolved once
        if isinstance(want, str) and _same_object(obj, target):
            return
    raise CommandError(
        "expect-failed",
        "%s removes %r (%s), which no --expect entry names; use %s" % (name, getattr(target, "name", None), _path_of(target) or "path unknown", hint))


# ---- commands ----

def cmd_ping(surface, args):
    app = Live.Application.get_application()
    return {
        "pong": True,
        "live": "%d.%d.%d" % (app.get_major_version(), app.get_minor_version(), app.get_bugfix_version()),
        "python": sys.version.split()[0],
        "handlers_version": VERSION,
        "ids": len(_registry(surface)["by_id"]),
        "pump": getattr(surface, "lcli_pump", "update_display"),
        "reload": bool(getattr(surface, "lcli_reload", False)),
        "loaded_hash": getattr(surface, "lcli_loaded_hash", None),
        "disk_hash": _disk_hash(),
    }


def _disk_hash():
    try:
        return sys.modules[__package__].files_hash()
    except Exception:
        return None


def cmd_get(surface, args):
    obj = _resolve(surface, args.get("path", ""))
    prop = args.get("prop")
    if not prop:
        return _plain(surface, obj)
    prop = _member_name(prop, "property")
    try:
        value = getattr(obj, prop)
    except AttributeError as e:
        raise CommandError("bad-prop", str(e))
    if callable(value) and not _is_live_object(value):
        raise CommandError("bad-prop", "%r is a function; use call" % prop)
    return _plain(surface, value)


def cmd_set(surface, args):
    obj = _resolve(surface, args.get("path", ""))
    prop = _member_name(args.get("prop"), "property")
    if "value" not in args:
        raise CommandError("bad-arg", "missing value")
    try:
        current = getattr(obj, prop)
    except AttributeError as e:
        raise CommandError("bad-prop", str(e))
    value = _coerce_like(current, _arg_in(surface, args["value"]))
    _check_expect(surface, args)
    try:
        with _UndoStep(surface):
            setattr(obj, prop, value)
    except AttributeError as e:
        raise CommandError("read-only", "%s: %s" % (prop, e))
    except Exception as e:
        raise CommandError("live-refused", "%s = %r: %s" % (prop, value, e))
    return {"prop": prop, "value": _plain(surface, getattr(obj, prop))}


def _is_call_target(obj):
    """Live objects, Live's vectors and Live's value types; never a str, int, list or module,
    whose methods (str.format) could read what a script must not expose."""
    if _is_live_object(obj):
        return True
    # Live's classes report a bare module name ("Clip", measured with `info`); accept a class
    # only when Live's own submodule of that name holds it.
    cls = type(obj)
    mod = (getattr(cls, "__module__", "") or "").replace("Live.", "", 1)
    owner = getattr(Live, mod, None) if mod else None
    return isinstance(owner, type(sys)) and getattr(owner, cls.__name__, None) is cls


def cmd_call(surface, args):
    obj = _resolve(surface, args.get("path", ""))
    name = _member_name(args.get("fn"), "function")
    if not _is_call_target(obj):
        raise CommandError("bad-fn", "call works on Live objects; %s is a %s" % (args.get("path", ""), type(obj).__name__))
    fn = getattr(obj, name, None)
    if fn is None or not callable(fn):
        raise CommandError("bad-fn", "%s has no function %r" % (type(obj).__name__, name))
    _check_unsafe(surface, name, args)
    call_args = [_arg_in(surface, a) for a in (args.get("args") or [])]
    _guard_destructive(surface, obj, name, call_args, args)
    try:
        with _UndoStep(surface):
            result = fn(*call_args)
    except Exception as e:
        raise CommandError("live-refused", "%s(%s): %s" % (name, ", ".join(repr(a) for a in call_args), e))
    return _plain(surface, result)


def cmd_children(surface, args):
    tokens = _tokens(args.get("path", ""))
    prop = args.get("prop")
    if prop:
        tokens = tokens + [_member_name(prop, "property")]
    obj = _resolve(surface, tokens)
    if not _is_sequence(obj):
        raise CommandError("bad-prop", "not a list of children")
    return [_plain(surface, v, expand=False) for v in obj]


def _is_listener_api(name):
    return (name.startswith(("add_", "remove_")) and name.endswith("_listener")) or name.endswith("_has_listener")


def cmd_info(surface, args):
    """Members of an object: properties with value and settable flag, child lists, functions, observables."""
    obj = _resolve(surface, args.get("path", ""))
    cls = type(obj)
    names = [n for n in dir(cls) if not n.startswith("_")]
    observable = set(n[4:-9] for n in names if n.startswith("add_") and n.endswith("_listener"))
    props, children, functions = {}, {}, []
    for n in names:
        if _is_listener_api(n):
            continue
        member = getattr(cls, n, None)
        if n in DEPRECATED and (isinstance(member, property) or type(member).__name__ == "property"):
            props[n] = {"deprecated": "use %s" % DEPRECATED[n], "settable": getattr(member, "fset", None) is not None}
            continue
        if isinstance(member, property) or type(member).__name__ in ("property", "getset_descriptor"):
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always")
                try:
                    value = getattr(obj, n)
                except Exception as e:
                    props[n] = {"error": str(e)[:120]}
                    continue
            deprecated = [str(w.message) for w in caught if issubclass(w.category, DeprecationWarning)]
            if _is_sequence(value):
                entry = {"count": len(list(value)), "observable": n in observable}
                if deprecated:
                    entry["deprecated"] = deprecated[0]
                children[n] = entry
                continue
            entry = {
                "value": _plain(surface, value, expand=False),
                "settable": getattr(member, "fset", None) is not None,
                "observable": n in observable,
            }
            if deprecated:
                entry["deprecated"] = deprecated[0]
            props[n] = entry
        elif callable(member):
            functions.append(n)
    return {
        "object": _plain(surface, obj, expand=False) if _is_live_object(obj) else None,
        "type": "%s.%s" % (cls.__module__, cls.__name__),
        "properties": props,
        "children": children,
        "functions": functions,
    }


def _kind(member):
    tname = type(member).__name__
    if tname == "property":
        return "property"
    if callable(member):
        return "function"
    return tname


def cmd_survey(surface, args):
    """List every public class and member in Live's internal `Live` module."""
    out = {}
    for mod_name in sorted(dir(Live)):
        if mod_name.startswith("_"):
            continue
        mod = getattr(Live, mod_name)
        classes = {}
        for cls_name in sorted(dir(mod)):
            if cls_name.startswith("_"):
                continue
            cls = getattr(mod, cls_name)
            if not isinstance(cls, type):
                continue
            members = {}
            for m in sorted(dir(cls)):
                if m.startswith("_"):
                    continue
                try:
                    members[m] = _kind(getattr(cls, m))
                except Exception as e:
                    members[m] = "error:%s" % type(e).__name__
            classes[cls_name] = members
        out[mod_name] = classes
    return out


MAX_BATCH_STEPS = 1000


def cmd_batch(surface, args):
    """Run several requests in one round trip and one undo step; stops at the first
    error unless "continue" is true. Returns one result per step."""
    steps = args.get("steps")
    if not isinstance(steps, list) or not steps:
        raise CommandError("bad-arg", "batch needs a non-empty list of steps")
    if len(steps) > MAX_BATCH_STEPS:
        raise CommandError("bad-arg", "batch has %d steps; the limit is %d" % (len(steps), MAX_BATCH_STEPS))
    # Check every step before running any, so a malformed step cannot abort a batch
    # whose earlier steps already changed the set.
    for i, step in enumerate(steps):
        if not isinstance(step, dict):
            raise CommandError("bad-arg", "step %d: a step is {\"cmd\": ..., \"args\": {...}}; nothing was run" % i)
        cmd = step.get("cmd")
        if cmd in ("batch", "reload", "survey", "watch"):
            raise CommandError("bad-arg", "step %d: %s cannot run inside a batch; nothing was run" % (i, cmd))
        if not isinstance(step.get("args") or {}, dict):
            raise CommandError("bad-arg", "step %d: args must be a JSON object; nothing was run" % i)
    results = []
    with _UndoStep(surface):
        for i, step in enumerate(steps):
            try:
                results.append({"ok": True, "result": dispatch(surface, step.get("cmd"), step.get("args") or {})})
            except CommandError as e:
                results.append({"ok": False, "error": e.code, "message": e.message})
                if not args.get("continue"):
                    break
            except Exception as e:
                if not args.get("continue"):
                    raise  # as before: the whole batch replies "exception"
                results.append({"ok": False, "error": "exception", "message": repr(e)[:300]})
    return {"steps": results, "done": sum(1 for r in results if r["ok"]), "total": len(steps)}


def cmd_signatures(surface, args):
    """Each public function of Live's classes with its built-in description, which
    holds the call signature (Boost.Python), e.g. 'create_midi_track( (Song)arg1, (int)arg2) -> Track'.
    args.class narrows to one 'Module.Class'."""
    only = args.get("class")
    out = {}
    for mod_name in sorted(dir(Live)):
        if mod_name.startswith("_"):
            continue
        mod = getattr(Live, mod_name)
        for cls_name in sorted(dir(mod)):
            if cls_name.startswith("_"):
                continue
            cls = getattr(mod, cls_name)
            if not isinstance(cls, type):
                continue
            key = "%s.%s" % (mod_name, cls_name)
            if only and key != only:
                continue
            fns = {}
            for n in sorted(dir(cls)):
                if n.startswith("_"):
                    continue
                m = getattr(cls, n, None)
                if m is None or isinstance(m, property) or type(m).__name__ in ("property", "getset_descriptor") or not callable(m):
                    continue
                if isinstance(m, type):
                    continue
                doc = (getattr(m, "__doc__", None) or "").strip()
                fns[n] = doc[:600]
            if fns:
                out[key] = fns
    return out


# ---- watch: Live listeners streamed as event lines ----
#
# A watch keeps its connection open. Each subscription adds Live's own
# add_<prop>_listener; the callback (on Live's main thread) reads the new value
# and sends {"event": "change", ...}. With "every" (ms) changes are coalesced and
# sent at most that often from tick(). Closing the connection removes the
# listeners; a deleted object ends its subscription with {"event": "gone"}.

def _subs(surface):
    subs = getattr(surface, "_lcli_subs", None)
    if subs is None:
        subs = surface._lcli_subs = []
    return subs


def _observable_props(obj):
    names = dir(type(obj))
    return sorted(n[4:-9] for n in names if n.startswith("add_") and n.endswith("_listener"))


def _read(surface, obj, prop):
    with warnings.catch_warnings(record=True):
        warnings.simplefilter("always")
        return _plain(surface, getattr(obj, prop))


def _event(sub, kind, value=None):
    e = {"event": kind, "sub": sub["n"], "path": sub["path"], "prop": sub["prop"], "t": round(time.time(), 3)}
    if kind in ("change", "initial"):
        e["value"] = value
    return e


def _unsubscribe(surface, sub):
    if sub.get("closed"):
        return
    sub["closed"] = True
    try:
        if _valid(sub["obj"]) and getattr(sub["obj"], "%s_has_listener" % sub["prop"])(sub["cb"]):
            getattr(sub["obj"], "remove_%s_listener" % sub["prop"])(sub["cb"])
    except Exception:
        pass
    subs = _subs(surface)
    if sub in subs:
        subs.remove(sub)


def _close_with(surface, conn):
    """One closer per connection, which ends every subscription still open on it, so
    ended subscriptions are not pinned on the connection until it closes."""
    conns = getattr(surface, "_lcli_watch_conns", None)
    if conns is None:
        conns = surface._lcli_watch_conns = []
    if any(c is conn for c in conns):
        return

    def close_all():
        for sub in list(_subs(surface)):
            if sub["conn"] is conn:
                _unsubscribe(surface, sub)
        conns[:] = [c for c in conns if c is not conn]

    conns.append(conn)
    surface.lcli_on_close(conn, close_all)


def cmd_watch(surface, args):
    """Stream changes of one or more properties. args: {"subs": [{"path": "...", "prop": "name" or "*"}],
    "every": ms}. The reply lists the subscriptions with their current values; events follow on
    the same connection until it closes."""
    conn = getattr(surface, "lcli_conn", None)
    if conn is None or not hasattr(surface, "lcli_send"):
        raise CommandError("no-stream", "this transport cannot stream; restart Live after install.sh")
    every = _number_arg(args, "every", 0) / 1000.0
    wanted = args.get("subs") or []
    if not wanted:
        raise CommandError("bad-arg", "watch needs at least one {path, prop}")
    made = []
    skipped = []
    try:
        for w in wanted:
            path = w.get("path", "")
            obj = _resolve(surface, path)
            if not _is_live_object(obj):
                raise CommandError("not-observable", "%s is not a Live object" % path)
            props = _observable_props(obj) if w.get("prop") == "*" else [_member_name(w.get("prop"), "property")]
            for prop in props:
                if not hasattr(obj, "add_%s_listener" % prop):
                    raise CommandError("not-observable", "%s has no listener for %r; observable: %s" % (
                        type(obj).__name__, prop, ", ".join(_observable_props(obj))))
                if prop in DEPRECATED:
                    continue
                n = getattr(surface, "_lcli_sub_next", 1)
                surface._lcli_sub_next = n + 1
                sub = {"n": n, "obj": obj, "prop": prop, "path": _path_of(obj) or path, "conn": conn,
                       "every": every, "last": 0.0, "pending": False}

                def callback(sub=sub):
                    if sub.get("closed"):
                        return
                    if sub["every"]:
                        sub["pending"] = True
                        return
                    try:
                        value = _read(surface, sub["obj"], sub["prop"])
                    except Exception as e:
                        value = {"error": str(e)[:200]}
                    if not surface.lcli_send(sub["conn"], _event(sub, "change", value)):
                        _unsubscribe(surface, sub)

                sub["cb"] = callback
                try:
                    getattr(obj, "add_%s_listener" % prop)(callback)
                except Exception as e:
                    # Live refuses listeners on properties that do not apply to this
                    # object (audio meters on a MIDI track): skip them for "*"
                    if w.get("prop") == "*":
                        skipped.append({"prop": prop, "why": str(e)[:160]})
                        continue
                    raise CommandError("live-refused", "add_%s_listener: %s" % (prop, e))
                _subs(surface).append(sub)
                made.append(sub)
                _close_with(surface, conn)
    except Exception:
        for sub in made:
            _unsubscribe(surface, sub)
        raise
    conn.streaming = True
    out = []
    for sub in made:
        try:
            value = _read(surface, sub["obj"], sub["prop"])
        except Exception as e:
            value = {"error": str(e)[:200]}
        out.append({"sub": sub["n"], "path": sub["path"], "prop": sub["prop"], "value": value})
    result = {"watching": out}
    if skipped:
        result["skipped"] = skipped
    return result


def tick(surface):
    """Called by the transport every pump: coalesced sends and deleted objects."""
    now = time.monotonic()  # a wall-clock jump must not stall or burst coalesced sends
    for sub in list(_subs(surface)):
        if not _valid(sub["obj"]):
            surface.lcli_send(sub["conn"], _event(sub, "gone"))
            _unsubscribe(surface, sub)
            continue
        if not surface.lcli_alive(sub["conn"]):
            _unsubscribe(surface, sub)
            continue
        if sub["pending"] and now - sub["last"] >= sub["every"]:
            sub["pending"] = False
            sub["last"] = now
            try:
                value = _read(surface, sub["obj"], sub["prop"])
            except Exception as e:
                value = {"error": str(e)[:200]}
            surface.lcli_send(sub["conn"], _event(sub, "change", value))


def cmd_watching(surface, args):
    """Current subscriptions (for checking that closed watches left nothing behind)."""
    return [{"sub": s["n"], "path": s["path"], "prop": s["prop"]} for s in _subs(surface)]


# ---- browser: browse, search, load ----
#
# Browser items have no Live pointer; they get registry ids like other values.
# Names in the browser drop the file extension ("Echo", not
# "Echo.amxd"). Listing a folder's children can take hundreds of ms the
# first time (Live indexes it), so search walks in time-boxed chunks and hands
# back a token the CLI uses to continue.

BROWSER_ROOTS = ("audio_effects", "clips", "current_project", "drums", "instruments", "max_for_live",
                 "midi_effects", "packs", "plugins", "samples", "sounds", "user_library")
SEARCH_BUDGET_S = 0.15


def _browser():
    return Live.Application.get_application().browser


def _root_item(name):
    b = _browser()
    if name in BROWSER_ROOTS:
        return getattr(b, name)
    for f in b.user_folders:
        if f.name == name:
            return f
    raise CommandError("bad-path", "no browser root %r; roots: %s, or a Place: %s" % (
        name, ", ".join(BROWSER_ROOTS), ", ".join(f.name for f in b.user_folders)))


def _item_summary(surface, item):
    d = _value_fields(surface, item)
    d.pop("type", None)
    return d


def _browser_path(path):
    parts = [p for p in str(path).split("/") if p]
    if not parts:
        raise CommandError("bad-path", "empty browser path")
    item = _root_item(parts[0])
    for part in parts[1:]:
        want = part[:-5] if part.lower().endswith(".amxd") else part
        match = None
        for child in item.children:
            if child.name == want or child.name.lower() == want.lower():
                match = child
                break
        if match is None:
            raise CommandError("bad-path", "%r has no item %r (names drop the file extension)" % (item.name, part))
        item = match
    return item


def _item_arg(surface, spec):
    """An item given as {"id": N} or a browser path "root/Folder/Name"."""
    if isinstance(spec, dict) and "id" in spec:
        return _obj_for_id(surface, _int_id(spec["id"]))
    if isinstance(spec, str):
        return _browser_path(spec)
    raise CommandError("bad-arg", "item is {\"id\": N} or a browser path like \"audio_effects/Reverb\"")


def cmd_browse(surface, args):
    """Children of a browser folder: args.path "root/Folder/..." ("" lists the roots and Places)."""
    path = args.get("path") or ""
    if not path:
        b = _browser()
        return [dict(_item_summary(surface, getattr(b, r)), root=r) for r in BROWSER_ROOTS] + \
               [dict(_item_summary(surface, f), root=f.name, place=True) for f in b.user_folders]
    item = _browser_path(path)
    return [_item_summary(surface, c) for c in item.children]


def cmd_search(surface, args):
    """Walk browser roots for items whose name contains args.text (case-insensitive).
    Time-boxed: returns {"matches": [...], "token": T} while more remains; pass
    args.token to continue. args.roots (list), args.loadable (bool), args.limit, args.depth."""
    jobs = getattr(surface, "_lcli_search", None)
    if jobs is None:
        jobs = surface._lcli_search = {}
    token = args.get("token")
    if token:
        job = jobs.get(token)
        if job is None:
            raise CommandError("bad-arg", "unknown or expired search token")
    else:
        text = str(args.get("text") or "").lower()
        if not text:
            raise CommandError("bad-arg", "search needs text")
        roots = args.get("roots") or ["audio_effects", "instruments", "midi_effects", "max_for_live", "drums",
                                      "sounds", "user_library"] + [f.name for f in _browser().user_folders]
        queue = collections.deque()  # breadth-first: popleft is O(1), list.pop(0) shifted the whole queue
        for r in roots:
            item = _browser_path(r)
            queue.append((item, r, 0))
        n = getattr(surface, "_lcli_search_next", 1)
        surface._lcli_search_next = n + 1
        token = "s%d" % n
        job = jobs[token] = {"text": text, "queue": queue, "limit": _number_arg(args, "limit", 50, integer=True),
                             "depth": _number_arg(args, "depth", 8, integer=True), "loadable": bool(args.get("loadable")),
                             "found": 0, "visited": 0}
        for k in list(jobs):  # keep a few jobs only
            if k != token and len(jobs) > 8:
                del jobs[k]
    start = time.monotonic()
    matches = []
    while job["queue"] and time.monotonic() - start < SEARCH_BUDGET_S and job["found"] < job["limit"]:
        item, where, depth = job["queue"].popleft()
        job["visited"] += 1
        if depth > 0 and job["text"] in item.name.lower() and (item.is_loadable or not job["loadable"]):
            d = _item_summary(surface, item)
            d["where"] = where
            matches.append(d)
            job["found"] += 1
        # roots and devices are not flagged as folders but have children (devices hold presets)
        if (depth == 0 or item.is_folder or item.is_device) and depth < job["depth"]:
            for child in item.children:
                job["queue"].append((child, "%s/%s" % (where, child.name), depth + 1))
    done = not job["queue"] or job["found"] >= job["limit"]
    out = {"matches": matches, "visited": job["visited"], "done": done}
    if done:
        jobs.pop(token, None)
    else:
        out["token"] = token
    return out


def cmd_load(surface, args):
    """Load a browser item onto a track: args.item ({"id": N} or "root/Folder/Name"),
    args.track (path), args.position (device index after loading), args.replace (path
    of a device to hot-swap). Returns the loaded device. Max for Live devices block
    Live while Max starts (about 18 s the first time, 4 s after)."""
    item = _item_arg(surface, args.get("item"))
    if not item.is_loadable:
        raise CommandError("bad-arg", "%r is not loadable" % item.name)
    song = surface.song()
    browser = _browser()
    replace = args.get("replace")
    if replace:
        target = _resolve(surface, replace)
        track = target
        while track is not None and not isinstance(track, Live.Track.Track):
            track = getattr(track, "canonical_parent", None)
    else:
        track = _resolve(surface, args.get("track") or "live_set view selected_track")
        target = None
    if not isinstance(track, Live.Track.Track):
        raise CommandError("bad-arg", "track must be a track path")
    _check_expect(surface, args)
    song.view.selected_track = track
    before = list(track.devices)
    before_names = [d.name for d in before]
    with _UndoStep(surface):
        try:
            if target is not None:
                browser.hotswap_target = target
            browser.load_item(item)
        finally:
            if target is not None:
                try:
                    browser.hotswap_target = None  # Live stays in hot-swap mode otherwise
                except Exception:
                    pass
        after = list(track.devices)
        new = [d for d in after if all(d != b for b in before)]
        gone = [before_names[i] for i, b in enumerate(before) if all(b != d for d in after)]
        if not new:
            return {"loaded": None, "devices": [_summary(surface, d) for d in after],
                    "note": "no new device on the track (item may have gone into a rack, or is not a device)"}
        dev = new[0]
        pos = args.get("position")
        if pos is not None and target is None:
            song.move_device(dev, track, int(pos))
            after = list(track.devices)  # the move changed the order: one fresh snapshot
    out = {"loaded": _summary(surface, dev), "index": after.index(dev) if dev in after else None,
           "devices": [d.name for d in after], "item_uri": getattr(item, "uri", None)}
    if gone and target is None:
        # an instrument loaded onto a track that has one replaces it (undo brings it back)
        out["replaced"] = gone
    return out


COMMANDS = {
    "ping": cmd_ping,
    "browse": cmd_browse,
    "search": cmd_search,
    "load": cmd_load,
    "watch": cmd_watch,
    "watching": cmd_watching,
    "signatures": cmd_signatures,
    "batch": cmd_batch,
    "get": cmd_get,
    "set": cmd_set,
    "call": cmd_call,
    "children": cmd_children,
    "info": cmd_info,
    "survey": cmd_survey,
}
