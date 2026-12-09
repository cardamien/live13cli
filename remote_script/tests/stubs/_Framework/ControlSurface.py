# Stand-in for Live's _Framework.ControlSurface: just what Live13CLI uses.
class ControlSurface(object):
    def __init__(self, c_instance):
        self._c_instance = c_instance
        self.logged = []

    def song(self):
        return self._c_instance  # the tests hand the Song stand-in in as c_instance

    def log_message(self, text):
        self.logged.append(text)

    def update_display(self):
        pass

    def disconnect(self):
        pass
