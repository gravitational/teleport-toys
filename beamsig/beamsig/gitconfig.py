"""Apply beamsig's ~/.gitconfig settings, and undo them, keeping what was there.

    python3 -I beamsig/gitconfig.py apply <record> key=value ...
    python3 -I beamsig/gitconfig.py restore <record>

`apply` remembers every key's previous value(s) in <record> (JSON) before
changing it; on a re-install, a value the user set since the last install
becomes the one to put back. `restore` puts those back, but only for keys that
still hold the value beamsig set, or still hold the previous one because the
write failed: anything the user changed since is theirs, and is left alone.
Standard library only, so it runs without the virtualenv.
"""
import json
import os
import shlex
import subprocess
import sys


def _git(*args, check=True):
    return subprocess.run(["git", "config", "--global", *args],
                          capture_output=True, text=True, check=check)


def get_all(key: str) -> list:
    p = _git("--get-all", key, check=False)
    return p.stdout.splitlines() if p.returncode == 0 else []


def _set_all(key: str, values: list):
    # One git write unless there are several values, so a failure leaves the old value.
    if values:
        _git("--replace-all", key, values[0])
    else:
        _git("--unset-all", key)           # only called for a key that is set
    # shortcut: several values take several writes, so a lock taken between them keeps
    # only the first; git reads one value of each beamsig key, so fix it only if that changes.
    for v in values[1:]:
        _git("--add", key, v)


def load(path: str) -> dict:
    try:
        with open(path) as f:
            return json.load(f)
    except FileNotFoundError:
        return {}


def _save(path: str, record: dict):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(record, f, indent=2, sort_keys=True)
    os.replace(tmp, path)


def apply(path: str, settings: dict):
    record = load(path)
    for key, value in settings.items():
        current = get_all(key)
        if key not in record:
            if current == [value]:
                continue                  # already the user's own setting
            record[key] = {"prev": current, "ours": value}
            _save(path, record)           # before the write, so a failure loses nothing
        # The user changed it since: theirs to give back. Not if it holds [value]: that
        # may be our own write, which a crash kept the record from learning of.
        elif current not in ([record[key]["ours"]], [value]):
            record[key]["prev"] = [v for v in current if v != record[key]["ours"]]
            _save(path, record)
        _set_all(key, [value])
        record[key]["ours"] = value       # after it, so a failed re-install keeps the old one
        _save(path, record)


def restore(path: str):
    """Returns (restored, removed, kept) key lists."""
    record = load(path)
    restored, removed, kept = [], [], []
    for key, entry in sorted(record.items()):
        current, prev = get_all(key), entry.get("prev") or []
        if current == prev:               # beamsig's write never landed
            restored.append(key)
        elif current != [entry["ours"]]:
            kept.append(key)
        else:
            _set_all(key, prev)
            (restored if prev else removed).append(key)
    gc = os.path.expanduser("~/.gitconfig")
    if os.path.isfile(gc) and os.path.getsize(gc) == 0:   # beamsig's keys were all it held
        os.remove(gc)
    try:
        os.remove(path)
    except FileNotFoundError:
        pass
    return restored, removed, kept


def main(argv):
    if len(argv) >= 2 and argv[0] == "apply":
        settings = dict(a.split("=", 1) for a in argv[2:])
        apply(argv[1], settings)
        return 0
    if len(argv) >= 2 and argv[0] == "restore":
        restored, removed, kept = restore(argv[1])
        for title, keys in (("Restored to their previous values:", restored),
                            ("Removed (they were not set before beamsig):", removed),
                            ("Left alone (changed since beamsig set them):", kept)):
            if keys:
                print(title)
                for k in keys:
                    print(f"  {k}")
        return 0
    print(__doc__.strip().splitlines()[2], file=sys.stderr)
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except subprocess.CalledProcessError as e:     # git's stderr says why
        sys.exit(f"{e.stderr}error: {shlex.join(e.cmd)} failed")
