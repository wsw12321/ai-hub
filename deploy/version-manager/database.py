"""PostgreSQL preflight and encrypted backups for the host version manager."""

from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import re
import stat

from common import ROOT, BACKUP_RE, Failure, run


def _artifact(name, verify=False):
    if not isinstance(name, str) or not BACKUP_RE.fullmatch(name):
        raise Failure("备份文件名无效")
    directory = ROOT / "backups"
    path = directory / name
    checksum = directory / (name + ".sha256")
    try:
        stamp = datetime.strptime(name, "gateway-%Y%m%dT%H%M%SZ.dump.age")
        if not stat.S_ISDIR(directory.lstat().st_mode):
            raise Failure("备份目录无效")
        info, manifest = path.lstat(), checksum.lstat()
        if not stat.S_ISREG(info.st_mode) or not stat.S_ISREG(manifest.st_mode) or not info.st_size:
            raise Failure("备份或校验文件无效")
        # The drill script runs sha256sum -c. Only allow this exact file as its input.
        with checksum.open("rb") as stream:
            line = stream.read(256)
        digest = line[:64]
        if not re.fullmatch(b"[0-9a-f]{64}", digest) or line[64:] != b"  " + name.encode() + b"\n":
            raise Failure("备份校验文件格式无效")
        if verify:
            actual = hashlib.sha256()
            with path.open("rb") as stream:
                for block in iter(lambda: stream.read(1024 * 1024), b""):
                    actual.update(block)
            if actual.hexdigest().encode() != digest:
                raise Failure("备份 SHA-256 校验失败")
    except (OSError, ValueError):
        raise Failure("无法读取备份或校验文件") from None
    return {"name": name, "size": info.st_size, "created_at": stamp.replace(tzinfo=timezone.utc).isoformat()}


def backups():
    directory = ROOT / "backups"
    try:
        if not stat.S_ISDIR(directory.lstat().st_mode):
            return []
        names = sorted((p.name for p in directory.iterdir() if BACKUP_RE.fullmatch(p.name)), reverse=True)
    except FileNotFoundError:
        return []
    except OSError:
        raise Failure("无法列出备份目录") from None
    result = []
    for name in names:
        try:
            result.append(_artifact(name))
        except Failure:
            continue  # Incomplete pairs, invalid files or concurrent pruning.
        if len(result) == 30:
            break
    return result


def backup(log):
    log("正在加密备份 PostgreSQL 数据库")
    output = run(str(ROOT / "scripts/backup-postgres.sh"), timeout=3600, error="数据库加密备份失败")
    prefix = f"encrypted PostgreSQL backup written to {ROOT / 'backups'}/"
    names = [line[len(prefix):] for line in output.splitlines() if line.startswith(prefix)]
    if len(names) != 1:
        raise Failure("无法确认新备份文件")
    name = names[0]
    _artifact(name, verify=True)
    log(f"备份已通过 SHA-256 校验，文件为 {name}")
    return name


def drill(name, log):
    # The script rechecks the digest before decrypting into a disposable volume.
    _artifact(name)
    log(f"正在隔离环境中演练恢复 {name}")
    run(str(ROOT / "scripts/restore-drill.sh"), str(ROOT / "backups" / name),
        timeout=7200, error="数据库恢复演练失败，请检查备份、密钥及临时卷清理状态")
    log("数据库恢复演练通过")


def _target_migrations(target):
    # Mirror internal/store/migrate.go: full filenames (two migrations share 0058),
    # lexical order and SHA-256 of the original bytes, including line endings.
    directory = target
    migrations = []
    try:
        for part in ("internal", "store", "migrations"):
            directory = directory / part
            if not stat.S_ISDIR(directory.lstat().st_mode):
                raise Failure("目标版本的迁移目录无效")
        for path in sorted(directory.iterdir()):
            if not path.name.endswith(".sql"):
                continue
            if not stat.S_ISREG(path.lstat().st_mode):
                raise Failure("目标版本的迁移文件无效")
            sql = path.read_bytes()
            if not sql.strip():
                raise Failure("目标版本包含空迁移文件")
            migrations.append([path.name, hashlib.sha256(sql).hexdigest()])
    except OSError:
        raise Failure("无法读取目标版本的数据库迁移文件") from None
    if not migrations:
        raise Failure("目标版本缺少数据库迁移文件")
    return migrations


def check(target: Path, allow_pending: bool) -> int:
    expected = _target_migrations(target)
    # Read the SCRAM password inside PostgreSQL's container only.
    output = run(
        str(ROOT / "scripts/compose.sh"), "exec", "-T", "postgres", "sh", "-eu", "-c",
        '''PGPASSWORD=$(cat /run/secrets/postgres_password)
           export PGPASSWORD
           exec psql --host=127.0.0.1 --username=gateway --dbname=gateway --no-password \
             --no-psqlrc --tuples-only --no-align --set=ON_ERROR_STOP=1 --command="$1"''',
        "check-migrations",
        """SELECT json_agg(json_build_array(name, encode(checksum, 'hex')) ORDER BY name COLLATE "C")
           FROM schema_migrations""",
        error="无法读取 PostgreSQL 迁移记录",
    )
    try:
        applied = json.loads(output)
    except ValueError:
        raise Failure("无法解析数据库迁移记录") from None
    if not isinstance(applied, list) or not applied:
        raise Failure("数据库迁移记录为空或无效")
    # Reject downgrades, gaps, unknown migrations and modified SQL before deployment.
    if applied != expected[:len(applied)]:
        raise Failure("数据库迁移记录与目标版本不兼容，已阻止切换")
    pending = len(expected) - len(applied)
    if pending and not allow_pending:
        raise Failure(f"目标版本仍有 {pending} 项数据库迁移未执行")
    return pending
