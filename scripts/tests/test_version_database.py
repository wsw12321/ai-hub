import hashlib
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch


sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy/version-manager"))
try:
    import database
finally:
    sys.path.pop(0)


NAME = "gateway-20261201T235959Z.dump.age"


class VersionDatabaseTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.directory = self.root / "backups"
        self.migrations = self.root / "target/internal/store/migrations"
        self.migrations.mkdir(parents=True)
        self.logs = []
        self.run = Mock()
        config = patch.multiple(database, ROOT=self.root, run=self.run)
        config.start()
        self.addCleanup(config.stop)

    def write_backup(self, name=NAME):
        self.directory.mkdir(exist_ok=True)
        path = self.directory / name
        path.write_bytes(b"ciphertext")
        checksum = self.directory / (name + ".sha256")
        checksum.write_text(hashlib.sha256(path.read_bytes()).hexdigest() + "  " + name + "\n")
        return path, checksum

    def test_backup_and_drill_report_only_safe_status(self):
        self.assertEqual(database.backups(), [])
        path, _ = self.write_backup()
        self.run.return_value = f"encrypted PostgreSQL backup written to {path}\nprivate output"
        self.assertEqual(database.backup(self.logs.append), NAME)
        self.assertEqual(self.run.call_args.args, (str(self.root / "scripts/backup-postgres.sh"),))
        self.assertEqual(database.backups(), [
            {"name": NAME, "size": 10, "created_at": "2026-12-01T23:59:59+00:00"}
        ])
        database.drill(NAME, self.logs.append)
        self.assertEqual(self.run.call_args.args, (str(self.root / "scripts/restore-drill.sh"), str(path)))
        self.assertNotIn("private output", " ".join(self.logs))

    def test_backup_requires_exact_receipt_and_correct_digest(self):
        path, _ = self.write_backup()
        for output in ("secret", f"encrypted PostgreSQL backup written to /tmp/{NAME}",
                       f"encrypted PostgreSQL backup written to {path}\n"
                       f"encrypted PostgreSQL backup written to {path}"):
            with self.subTest(output=output), self.assertRaises(database.Failure):
                self.run.return_value = output
                database.backup(self.logs.append)
        self.run.return_value = f"encrypted PostgreSQL backup written to {path}"
        path.write_bytes(b"corrupted")
        with self.assertRaises(database.Failure):
            database.backup(self.logs.append)
        self.assertNotIn("secret", " ".join(self.logs))

    def test_latest_thirty_complete_backups_only(self):
        names = [f"gateway-20261201T2300{i:02d}Z.dump.age" for i in range(31)]
        for name in names:
            self.write_backup(name)
        (self.directory / NAME).touch()
        self.write_backup("gateway-20261301T235959Z.dump.age")
        self.assertEqual([item["name"] for item in database.backups()], names[:0:-1])

    def test_drill_rejects_untrusted_paths_and_checksum_references(self):
        path, checksum = self.write_backup()
        for name in ("../" + NAME, str(path), NAME + "\n", None):
            with self.subTest(name=name), self.assertRaises(database.Failure):
                database.drill(name, self.logs.append)
        for suffix in ("  ../../other\n", "  " + NAME + "\n" + "a" * 64 + "  other\n", ""):
            checksum.write_text("a" * 64 + suffix)
            with self.subTest(suffix=suffix), self.assertRaises(database.Failure):
                database.drill(NAME, self.logs.append)
        checksum.unlink()
        with self.assertRaises(database.Failure):
            database.drill(NAME, self.logs.append)
        self.run.assert_not_called()

    def test_drill_rejects_symlinks(self):
        path, checksum = self.write_backup()
        for entry in (path, checksum, self.directory):
            with self.subTest(entry=entry):
                original = entry.rename(self.root / "original")
                entry.symlink_to(original)
                self.assertEqual(database.backups(), [])
                with self.assertRaises(database.Failure):
                    database.drill(NAME, self.logs.append)
                entry.unlink()
                original.rename(entry)
        self.run.assert_not_called()

    def write_migrations(self):
        rows = []
        for name in ("0001_a.sql", "0002_b.sql", "0002_c.sql"):
            body = f"-- {name}\nSELECT 1;\n".encode()
            (self.migrations / name).write_bytes(body)
            rows.append([name, hashlib.sha256(body).hexdigest()])
        return rows

    def test_migration_check_uses_current_compose_and_target_sql(self):
        rows = self.write_migrations()
        target = self.root / "target"
        self.run.return_value = json.dumps(rows[:1])
        self.assertEqual(database.check(target, allow_pending=True), 2)
        args = self.run.call_args.args
        self.assertEqual(args[:4], (str(self.root / "scripts/compose.sh"), "exec", "-T", "postgres"))
        self.assertIn("/run/secrets/postgres_password", " ".join(args))
        self.assertIn("--host=127.0.0.1", " ".join(args))
        with self.assertRaises(database.Failure):
            database.check(target, allow_pending=False)
        self.run.return_value = json.dumps(rows)
        self.assertEqual(database.check(target, allow_pending=False), 0)

    def test_rejects_unknown_modified_gapped_and_invalid_ledgers(self):
        rows = self.write_migrations()
        for output in ("", "null", "{}", "[]", "private output", json.dumps([rows[0], rows[2]]),
                       json.dumps(rows + [["0003_new.sql", "0" * 64]]),
                       json.dumps([[rows[0][0], "0" * 64]]), json.dumps(rows[::-1])):
            with self.subTest(output=output), self.assertRaises(database.Failure) as error:
                self.run.return_value = output
                database.check(self.root / "target", allow_pending=True)
            self.assertNotIn("private output", str(error.exception))

    def test_rejects_missing_empty_and_linked_migrations(self):
        target = self.root / "target"
        with self.assertRaises(database.Failure):
            database.check(target, allow_pending=True)
        path = self.migrations / "0001_a.sql"
        path.write_text("  ")
        with self.assertRaises(database.Failure):
            database.check(target, allow_pending=True)
        path.unlink()
        path.symlink_to(Path(__file__))
        with self.assertRaises(database.Failure):
            database.check(target, allow_pending=True)
        self.run.assert_not_called()


if __name__ == "__main__":
    unittest.main()
