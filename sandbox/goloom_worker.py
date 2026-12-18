"""One execution in a no-network disposable container. Only JSON exits it."""
import base64
import itertools
import json
import os
import resource
import signal
import stat
import subprocess
import sys
import tempfile
import unicodedata
from pathlib import Path

WORK = Path("/workspace")
FILE_LIMIT = 12 << 20
TOTAL_LIMIT = 24 << 20
FILE_COUNT = 50
OUT_LIMIT = 24 << 10


def name_ok(name):
    return (isinstance(name, str) and 0 < len(name.encode()) <= 180 and
            name == name.strip() and not name.startswith(".") and
            not any(c in name for c in "/\\:\x00") and
            not any(unicodedata.category(c) in ("Cc", "Cf") for c in name))


def limits():
    resource.setrlimit(resource.RLIMIT_FSIZE, (FILE_LIMIT, FILE_LIMIT))
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))


def collect(source_roots=()):
    # At most 48 additional top-level source directories exist before the command.
    # An opt-in disposable native Git worktree has one private metadata entry.
    # Exclude it from both the artifact list and the user's file count.
    with os.scandir(WORK) as listing:
        visible = (e for e in listing if e.name != ".git" and e.name not in source_roots)
        entries = list(itertools.islice(visible, FILE_COUNT + 1))
    if len(entries) > FILE_COUNT:
        raise ValueError("Too many generated entries")
    files = []
    total = 0
    for entry in entries:
        if not name_ok(entry.name) or not entry.is_file(follow_symlinks=False):
            continue
        fd = os.open(entry.path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as f:
            info = os.fstat(f.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                continue
            if info.st_size > FILE_LIMIT:
                raise ValueError("Generated file exceeds the limit")
            data = f.read(min(FILE_LIMIT, TOTAL_LIMIT - total) + 1)
            if len(data) > FILE_LIMIT or total + len(data) > TOTAL_LIMIT:
                raise ValueError("Generated files exceed the limit")
        total += len(data)
        files.append({"name": entry.name, "data": base64.b64encode(data).decode("ascii")})
    return files


def main():
    raw = sys.stdin.buffer.read((34 << 20) + 1)
    if len(raw) > (34 << 20):
        raise ValueError("Input limit")
    req = json.loads(raw)
    programs = {"python_exec": ["/usr/local/bin/python", "-I", "-"],
                "bash_exec": ["/bin/bash", "--noprofile", "--norc", "-s"]}
    program = programs[req["tool"]]
    content = req["source"].encode("utf-8")
    if not content or len(content) > 32768 or b"\x00" in content:
        raise ValueError("Script limit")
    files = req.get("files") or []
    if len(files) > FILE_COUNT:
        raise ValueError("Input file count")
    total = 0
    for f in files:
        name = f["name"]
        if not name_ok(name):
            raise ValueError("Invalid name")
        data = base64.b64decode(f["data"], validate=True)
        total += len(data)
        if len(data) > FILE_LIMIT or total > TOTAL_LIMIT:
            raise ValueError("Input file limit")
        with (WORK / name).open("xb") as handle:
            handle.write(data)
    # Nested source is read-only from GoLoom's perspective: writes are disposable;
    # persistent changes still go through exact file_edit and human Git review.
    sources = req.get("sources") or []
    if len(sources) > 48:
        raise ValueError("Source file count")
    source_bytes = 0
    top_names = {f["name"] for f in files}
    for f in sources:
        name = f["name"]
        if not isinstance(name, str) or len(name.encode()) > 360:
            raise ValueError("Invalid source name")
        parts = name.split("/")
        if not (2 <= len(parts) <= 8) or parts[0] in top_names or not all(
                name_ok(p) and len(p.encode()) <= 96 and not p.endswith(".") for p in parts):
            raise ValueError("Invalid source path")
        data = base64.b64decode(f["data"], validate=True)
        source_bytes += len(data)
        # Verified dependency bytes are supplied by the app, not downloaded here.
        limit = (1 << 20) if len(parts) == 2 and parts[0] == "goloom-deps" else 262144
        if len(data) > limit or source_bytes > 4 << 20 or source_bytes + total > TOTAL_LIMIT:
            raise ValueError("Source input limit")
        dst = WORK.joinpath(*parts)
        dst.parent.mkdir(parents=True, exist_ok=True)
        with dst.open("xb") as handle:
            handle.write(data)
    with tempfile.TemporaryFile(dir="/tmp") as out, tempfile.TemporaryFile(dir="/tmp") as err:
        p = subprocess.Popen(program, cwd=WORK, stdin=subprocess.PIPE, stdout=out,
                             stderr=err, start_new_session=True, preexec_fn=limits,
                             env={"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/tmp",
                                  "LANG": "C.UTF-8", "MPLCONFIGDIR": "/tmp/matplotlib",
                                  "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                                  "GIT_TERMINAL_PROMPT": "0", "GIT_ALLOW_PROTOCOL": ""})
        try:
            p.communicate(content, timeout=45)
        except subprocess.TimeoutExpired:
            code = 124
        else:
            code = p.returncode
        finally:
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            p.wait(timeout=3)
        out.seek(0)
        output = out.read(OUT_LIMIT + 1)
        err.seek(0)
        errors = err.read(OUT_LIMIT + 1)
    result = {"stdout": output[:OUT_LIMIT].decode("utf-8", errors="replace"),
              "stderr": errors[:OUT_LIMIT].decode("utf-8", errors="replace"),
              "exit_code": code, "truncated": len(output) > OUT_LIMIT or len(errors) > OUT_LIMIT,
              "files": collect({f["name"].split("/", 1)[0] for f in sources}) if code == 0 else []}
    # Avoid breaking older brokers on jobs that do not use the source bridge.
    if sources:
        result["source_files_loaded"] = len(sources)
    print(json.dumps(result, ensure_ascii=False, separators=(",", ":")))



if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, TypeError, OSError, subprocess.SubprocessError):
        sys.exit("Bounded sandbox rejected the input or output.")
