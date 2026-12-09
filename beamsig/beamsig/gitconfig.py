"""Apply beamsig's ~/.gitconfig settings, and undo them, keeping what was there.

    python3 -m beamsig.gitconfig apply <record> key=value ...
    python3 -m beamsig.gitconfig restore <record> [key ...]

`apply` remembers every key's previous value(s) in <record> (JSON) before
changing it. `restore` puts those back, but only for keys that still hold the
value beamsig set: anything the user changed since is theirs, and is left
alone. Given keys, it restores only those and keeps the rest of the record.
Standard library only, so it runs without the virtualenv.
"""
import json
import os
import subprocess
import sys


def _git(*args, check=True):
    return subprocess.run(["git", "config", "--global", *args],
                          capture_output=True, text=True, check=check)


def get_all(key: str) -> list:
    p = _git("--get-all", key, check=False)
    return p.stdout.splitlines() if p.returncode == 0 else []


def _set_all(key: str, values: list):
    _git("--unset-all", key, check=False)
    for v in values:
        _git("--add", key, v)


def load(path: str) -> dict:
    try:
        with open(path) as f:
            text = f.read()
    except FileNotFoundError:
        return {}
    try:
        return json.loads(text)
    except ValueError:
        # An older install wrote "key<TAB>value" lines and kept no previous
        # values; restoring those means removing them.
        out = {}
        for line in text.splitlines():
            k, _, v = line.partition("\t")
            if k:
                out[k] = {"ours": v, "prev": []}
        return out


def _save(path: str, record: dict):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(record, f, indent=2, sort_keys=True)
    os.replace(tmp, path)


def apply(path: str, settings: dict) -> dict:
    record = load(path)
    for key, value in settings.items():
        current = get_all(key)
        if key in record:
            entry = record[key]           # keep the value from before beamsig
        elif current == [value]:
            continue                      # already the user's own setting
        else:
            entry = {"prev": current}
        _set_all(key, [value])
        entry["ours"] = value
        record[key] = entry
    _save(path, record)
    return record


def restore(path: str, keys=None):
    """Returns (restored, removed, kept) key lists."""
    record = load(path)
    restored, removed, kept = [], [], []
    for key, entry in sorted(record.items()):
        if keys is not None and key not in keys:
            continue
        if get_all(key) != [entry["ours"]]:
            kept.append(key)
            continue
        _set_all(key, entry.get("prev") or [])
        (restored if entry.get("prev") else removed).append(key)
    if keys is not None:
        done = restored + removed + kept
        if done:
            _save(path, {k: v for k, v in record.items() if k not in done})
        return restored, removed, kept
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
        restored, removed, kept = restore(argv[1], argv[2:] or None)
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
    sys.exit(main(sys.argv[1:]))
