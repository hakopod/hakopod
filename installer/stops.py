"""Stop requests (Ctrl-C, a closed terminal, a shutdown) that never leave a change half done.

The handler only notes the request. Work stops at the next check(), between two steps. Inside
held() it does not stop at all: something is being put back, or may not be interrupted.
"""
import atexit
import contextlib
import os
import signal

SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
requested = ''
holds = 0


class Interrupted(ValueError):
    """The person, a closed terminal or the system asked to stop."""


def say(text):
    """Print without failing when the terminal is gone; safe inside a signal handler."""
    with contextlib.suppress(OSError): os.write(2, (text + '\n').encode())


def note(number, _frame=None):
    global requested
    say('Still working. The server must not stay half changed, so please wait.' if requested or holds
        else 'Stop requested. Waiting for the next safe point.')
    requested = requested or signal.Signals(number).name


def install():
    for number in SIGNALS: signal.signal(number, note)
    # Python restores the default at its exit; a late Ctrl-C would then look like a cut-off update.
    atexit.register(lambda: [signal.signal(number, signal.SIG_IGN) for number in SIGNALS])


def check():
    if requested and not holds: raise Interrupted('Interrupted by ' + requested)


@contextlib.contextmanager
def held():
    global holds
    holds += 1
    try: yield
    finally: holds -= 1
