# Stand-in for Max for Live's LomUtils: validity and canonical paths of the Live stand-ins.
def liveobj_valid(obj):
    return getattr(obj, "_live_ptr", None) is not None and not getattr(obj, "_dead", False)


class LomPathCalculator(object):
    def __init__(self, obj, root):
        self.path_components = obj._lom_path()
