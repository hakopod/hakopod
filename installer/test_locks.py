import fcntl
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import locks


class LockTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        root = Path(temporary.name).resolve()
        self.lock, self.legacy, self.helper = root / 'run/hakopod/install.lock', root / 'shared/hakopod-install.lock', root / 'maintenance'
        self.lock.parent.parent.mkdir(); self.legacy.parent.mkdir(); self.helper.mkdir()
        for name, value in dict(INSTALL_LOCK=self.lock, LEGACY_LOCK=self.legacy, HELPER=self.helper, OWNER_UID=os.getuid()).items():
            patcher = patch.object(locks, name, value); patcher.start(); self.addCleanup(patcher.stop)

    def new_helper(self):
        (self.helper / 'locks.py').touch()

    def old_helper_locks(self):
        """What a helper up to alpha.105 does."""
        stream = self.legacy.open('a'); self.addCleanup(stream.close)
        fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return stream

    def test_lock_is_private_and_exclusive(self):
        self.new_helper()
        with locks.acquire(self.lock):
            self.assertEqual(self.lock.parent.stat().st_mode & 0o777, 0o700)
            self.assertEqual(self.lock.stat().st_mode & 0o777, 0o600)
            with self.assertRaises(BlockingIOError): locks.acquire(self.lock)
        locks.acquire(self.lock).close()
        self.assertFalse(self.legacy.exists())

    def test_unsafe_lock_directories_and_links_are_refused(self):
        self.new_helper()
        self.lock.parent.mkdir(); self.lock.parent.chmod(0o777)
        with self.assertRaisesRegex(ValueError, 'only root can write'): locks.acquire(self.lock)
        self.lock.parent.chmod(0o700)
        target = self.legacy.parent / 'target'; self.lock.symlink_to(target)
        with self.assertRaises(OSError): locks.acquire(self.lock)
        self.assertFalse(target.exists())

    def test_an_older_helper_and_a_new_installer_exclude_each_other(self):
        with self.old_helper_locks():
            with self.assertRaises(BlockingIOError): locks.acquire(self.lock)
        with locks.acquire(self.lock):
            with self.assertRaises(BlockingIOError): self.old_helper_locks()
        self.old_helper_locks().close()

    def test_a_new_helper_ignores_the_shared_path(self):
        self.new_helper()
        with self.old_helper_locks(): locks.acquire(self.lock).close()

    def test_links_in_the_shared_directory_are_not_followed(self):
        victim = self.legacy.parent / 'victim'
        for create in (lambda: self.legacy.symlink_to(victim), lambda: os.link(victim, self.legacy), lambda: os.mkfifo(self.legacy)):
            victim.write_text('keep'); victim.chmod(0o644)
            create()
            with self.assertRaisesRegex(ValueError, 'does not belong to root'): locks.acquire(self.lock)
            self.assertEqual((victim.read_text(), victim.stat().st_mode & 0o777), ('keep', 0o644))
            self.legacy.unlink()
        victim.unlink()
        self.legacy.symlink_to(victim)
        with self.assertRaises(ValueError): locks.acquire(self.lock)
        self.assertFalse(victim.exists())

    def test_another_users_file_is_replaced_only_while_nobody_holds_it(self):
        self.legacy.write_text('')
        before = self.legacy.stat().st_ino
        real = os.fstat
        def foreign(descriptor):
            info = real(descriptor)
            if info.st_ino != before: return info
            values = list(info); values[4] = os.getuid() + 1
            return os.stat_result(values)
        with patch.object(locks.os, 'fstat', side_effect=foreign):
            held = self.old_helper_locks()
            with self.assertRaisesRegex(ValueError, 'does not belong to root.*remove it'): locks.acquire(self.lock)
            self.assertEqual(self.legacy.stat().st_ino, before)
            held.close()
            with locks.acquire(self.lock):
                self.assertNotEqual(self.legacy.stat().st_ino, before)
                self.assertEqual(self.legacy.stat().st_mode & 0o777, 0o600)
                with self.assertRaises(BlockingIOError): self.old_helper_locks()

    def test_every_root_tool_uses_the_private_lock(self):
        root = Path(__file__).resolve().parents[1]
        for path in [*Path(__file__).parent.glob('*.py'), root / 'scripts/install.sh']:
            if path.name.startswith('test_') or path.name == 'locks.py': continue
            self.assertNotIn('/run/lock/hakopod-install.lock', path.read_text(), path.name)


if __name__ == '__main__': unittest.main()
