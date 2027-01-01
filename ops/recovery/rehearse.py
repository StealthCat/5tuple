"""Disposable v1 fixture controller. Never reads an existing backup or starts a service."""
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timedelta, timezone


def require(ok, phase):
    if not ok:
        raise RuntimeError(phase)


def encode(obj):
    return (json.dumps(obj, separators=(",", ":")) + "\n").encode()


def crypt(home, source, dest, key, decrypt):
    # Do not inherit a user's keyring, options, cached passphrase or agent.
    args = ["gpg", "--no-options", "--homedir", ".", "--batch", "--no-tty", "--no-autostart",
            "--pinentry-mode", "loopback", "--no-symkey-cache", "--passphrase-fd", "0",
            "--output", Path(os.path.relpath(dest, home)).as_posix()]
    args += ["--decrypt"] if decrypt else ["--s2k-count", "65011712", "--cipher-algo", "AES256", "--symmetric"]
    args.append(Path(os.path.relpath(source, home)).as_posix())
    result = subprocess.run(args, input=key + b"\n", cwd=home, capture_output=True, timeout=60)
    if result.returncode:
        dest.unlink(missing_ok=True)
    return result.returncode == 0


def rehearse(root, controller, command):
    for folder in ("gpg", "archive", "scratch", "journal"):
        (root / folder).mkdir(mode=0o700)
    home = root / "gpg"
    archive = root / "archive" / "fixture.gpg"
    changes = root / "journal" / "changes.jsonl"
    manifest = root / "scratch" / "fixture.json"
    checkpoint = controller / "CURRENT"
    now = datetime.now(timezone.utc).replace(microsecond=0)
    stamp = lambda instant: instant.strftime("%Y-%m-%dT%H:%M:%SZ")
    captured = now - timedelta(minutes=60)
    identity = dict(version=1, source="synthetic", generation="trial", start_revision=10)
    hour = captured.replace(minute=0, second=0)
    rows = [
        dict(store="summary", gateway="a", end_utc=stamp(now - timedelta(minutes=300)), count=11),
        dict(store="summary", gateway="a", end_utc=stamp(now - timedelta(minutes=90)), count=12),
        dict(store="detail", gateway="a", end_utc=stamp(hour), count=13),
        dict(store="detail", gateway="b", end_utc=stamp(hour), count=14),
    ]
    data = encode(dict(**identity, captured_utc=stamp(captured), summary_seconds=86400,
                       detail_seconds=2592000, detail_history=[], rows=rows))
    manifest.write_bytes(data)
    key = secrets.token_hex(32).encode()
    require(crypt(home, manifest, archive, key, False), "backup failed")
    manifest.unlink()
    journal = bytearray()
    revision = identity["start_revision"]
    for age, scope, action, values in [
        (40, "summary", "retention", dict(seconds=3600)),
        (35, "summary", "retention", dict(seconds=86400)),
        (30, "detail", "remove_gateway", dict(gateway="a")),
        (25, "detail", "add_gateway", dict(gateway="a")),
    ]:
        for phase in ("intent", "complete"):
            revision += 1
            journal.extend(encode(dict(**identity, revision=revision, scope=scope, phase=phase,
                                       effective_utc=stamp(now - timedelta(minutes=age)), action=action, **values)))
    changes.write_bytes(journal)
    # A separate test controller knows the original bytes, not a digest supplied by a restore.
    checkpoint.write_bytes(encode(dict(**identity, revision=revision,
                                       manifest_sha256=hashlib.sha256(data).hexdigest(),
                                       changes_sha256=hashlib.sha256(journal).hexdigest())))
    require(not crypt(home, archive, manifest, b"wrong", True), "wrong key accepted")
    damaged = root / "archive" / "damaged.gpg"
    damaged.write_bytes(archive.read_bytes()[:-16])
    require(not crypt(home, damaged, manifest, key, True), "truncated backup accepted")

    def restore(target, success):
        result = subprocess.run([*command, "--target", str(target), "--backup", str(manifest),
                                 "--changes", str(changes), "--checkpoint", str(checkpoint)],
                                capture_output=True, timeout=60)
        require(result.returncode == (0 if success else 1), "unexpected verifier result")
        if success:
            result_file = target / "aggregates.json"
            require(list(target.iterdir()) == [result_file], "unexpected output")
            require(json.loads(result_file.read_bytes()) == [rows[1], rows[3]], "aggregate mismatch")
            if os.name == "posix":
                require(not (target.stat().st_mode | result_file.stat().st_mode) & 0o077, "open permissions")

    start = time.monotonic()
    require(crypt(home, archive, manifest, key, True), "restore failed")
    restore(root / "baseline", True)
    elapsed = time.monotonic() - start
    interrupted = root / "partial"
    interrupted.mkdir(mode=0o700)
    (interrupted / "partial-migration").write_bytes(b"incomplete")
    restore(interrupted, False)
    manifest.unlink()
    require(crypt(home, archive, manifest, key, True), "rollback decryption failed")
    restore(root / "rollback", True)
    size = sum(p.stat().st_size for p in root.rglob("*") if p.is_file())
    print(f"Offline rehearsal passed. Decrypt and verify {elapsed:.3f}s, fixture files {size} bytes.")
    print("Recovery point 3600s before fixture start. Two controls retained, two exclusions. No daily totals.")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("usage: python3 rehearse.py PATH_TO_RECONCILE")
    with tempfile.TemporaryDirectory() as lab, tempfile.TemporaryDirectory() as trust:
        rehearse(Path(lab), Path(trust), sys.argv[1:])
