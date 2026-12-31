"""The installation lock, in a directory that only root can enter."""
import fcntl
import os
from pathlib import Path
import stat

INSTALL_LOCK = Path('/run/hakopod/install.lock')
# Helpers up to alpha.105 use this path, in a directory every local user can write to.
LEGACY_LOCK = Path('/run/lock/hakopod-install.lock')
HELPER = Path('/opt/hakopod/maintenance')
OWNER_UID = 0


class Lock:
    """Held until close(); usable as a context manager."""
    def __init__(self):
        self.descriptors = []

    def close(self):
        while self.descriptors: os.close(self.descriptors.pop())

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def add(self, descriptor):
        self.descriptors.append(descriptor)
        fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)


def older_helper():
    """Whether the installed helper only knows the legacy lock."""
    return HELPER.is_dir() and not (HELPER / 'locks.py').is_file()


def acquire(path=INSTALL_LOCK):
    """Take the lock or raise BlockingIOError; the legacy lock too while a helper needs it."""
    lock = Lock()
    try:
        try: path.parent.mkdir(mode=0o700)
        except FileExistsError: pass
        info = path.parent.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022:
            raise ValueError(str(path.parent) + ' must be a directory that only root can write to')
        lock.add(os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600))
        if path == INSTALL_LOCK and older_helper(): take_legacy(lock, LEGACY_LOCK)
        return lock
    except BaseException:
        lock.close()
        raise


def take_legacy(lock, path):
    """Lock out an older helper without trusting a file another user may have put there."""
    refusal = (str(path) + ' does not belong to root. Check that no Hakopod operation is running, '
               'remove it, then retry.')
    for _ in range(5):
        try:
            descriptor = os.open(path, os.O_RDWR | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
        except FileExistsError:
            # Without O_CREAT the kernel's protection of files in shared directories does not apply.
            try: descriptor = os.open(path, os.O_RDWR | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK)
            except FileNotFoundError: continue
            except OSError: raise ValueError(refusal) from None
        info = os.fstat(descriptor)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink > 1:
            os.close(descriptor)
            raise ValueError(refusal)
        try: lock.add(descriptor)
        except BlockingIOError:
            if info.st_uid != OWNER_UID: raise ValueError(refusal) from None
            raise
        try: current = os.stat(path, follow_symlinks=False)
        except FileNotFoundError: continue
        if (current.st_dev, current.st_ino) != (info.st_dev, info.st_ino): continue
        if info.st_uid == OWNER_UID:
            os.fchmod(descriptor, 0o600)
            return
        # Nobody holds the other user's file. Keep it locked while a root-owned one replaces it.
        path.unlink()
    raise ValueError(refusal)
