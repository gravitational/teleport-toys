"""Local safety layer. Enforced on the Pi, never trusted to the agent.

* Latched e-stop: once tripped, every act_* tool is refused until admin_reset_estop, also after a restart.
* LAN broadcast: any node (or the physical button on the safety Pi) can trip
  e-stop on every node via UDP broadcast. The packet can only STOP the robot,
  never move it, so it is deliberately unauthenticated and works even if the
  internet / Teleport / the Beam is down.
* Heartbeat: the safety node says "alive" on the same port every ESTOP_HEARTBEAT_MS, unless it is latched. Every
  other node refuses act_* when it has not heard one for ESTOP_HEARTBEAT_TIMEOUT_MS, so a dead, cut-off or
  latched safety node (and its button) stops the robot instead of going unnoticed. Also unauthenticated: it is a
  liveness check, not access control (Teleport decides who may move the robot).
* Watchdog helper: timed motions always auto-stop.
"""
import json
import logging
import os
import socket
import threading
import time

log = logging.getLogger("safety")

ESTOP_PORT = int(os.environ.get("ESTOP_PORT", "47474"))
ESTOP_MAGIC = b"BEAMBOT-ESTOP"
HEARTBEAT_MAGIC = b"BEAMBOT-ALIVE"
ROBOT_NAME = os.environ.get("ROBOT_NAME", "beambot-sim")
HEARTBEAT = HEARTBEAT_MAGIC + b"|" + ROBOT_NAME.encode()[:100]  # named: another robot's safety node doesn't count
HEARTBEAT_MS = int(os.environ.get("ESTOP_HEARTBEAT_MS", "500"))                   # how often the safety node beats
HEARTBEAT_TIMEOUT_MS = int(os.environ.get("ESTOP_HEARTBEAT_TIMEOUT_MS", "3000"))  # silence after which others stop
MAX_MOTION_MS = int(os.environ.get("MAX_MOTION_MS", "2000"))
# The latch is saved here so a restart (Restart=always, an OOM kill, a redeploy) comes back still latched. systemd sets
# $STATE_DIRECTORY (StateDirectory=beambot-sim); ESTOP_FILE overrides it, ESTOP_FILE="" turns it off.
# shortcut: with neither set (a laptop run, the tests) the latch is in memory only, set ESTOP_FILE outside systemd.
_state_dir = os.environ.get("STATE_DIRECTORY", "").split(":")[0]
ESTOP_FILE = os.environ.get("ESTOP_FILE", _state_dir and os.path.join(_state_dir, "estop")) or None


def _load():
    """The latch saved before a restart. A file that is there but can't be read or parsed counts as latched, and so
    does no file in a folder we can't write (an SD card remounted read-only): a STOP couldn't have been saved there."""
    clear = {"estopped": False, "reason": None, "since": None, "source": None}
    if not ESTOP_FILE:
        return clear
    try:
        with open(ESTOP_FILE) as f:
            saved = json.load(f)
        return {"estopped": True, "reason": saved["reason"], "since": saved["since"], "source": saved["source"]}
    except FileNotFoundError:
        # shortcut: a STOP that failed to save is lost if the folder is writable again at the next start (a reboot
        # remounts it rw), save a second copy if one node must hold it alone (a latched safety node holds the rest).
        if os.access(os.path.dirname(ESTOP_FILE) or ".", os.W_OK):
            return clear
        return {"estopped": True, "reason": "e-stop file can't be written", "since": time.time(), "source": ESTOP_FILE}
    except Exception as e:  # noqa: BLE001  unreadable or corrupt: we can't tell, so stay latched
        return {"estopped": True, "reason": f"unreadable e-stop file ({e})", "since": time.time(), "source": ESTOP_FILE}


_lock = threading.Lock()
_state = _load()
_file_lock = threading.Lock()  # one file update at a time, so the file ends up matching the latch in memory
_stop_hooks = []
_listener = {"up": False}  # True only while the e-stop listener is bound and its thread alive
_heartbeat = {"required": True, "last": None}  # last: monotonic time of the last heartbeat heard


def register_stop_hook(fn):
    """Role modules register a function that immediately de-energizes actuators."""
    _stop_hooks.append(fn)


def _run_stop_hooks():
    for fn in _stop_hooks:
        try:
            fn()
        except Exception:  # never let one hook block the others
            log.exception("stop hook failed")


def _save():
    """Make the saved latch match the one in memory. Returns an error text, or "" (the latch in memory holds anyway)."""
    if not ESTOP_FILE:
        return ""
    with _file_lock:
        s = state()
        try:
            if s["estopped"]:
                # Write aside and rename: a kill mid-write must not leave an empty latch file.
                with open(ESTOP_FILE + ".tmp", "w") as f:
                    json.dump(s, f)
                    f.flush()
                    os.fsync(f.fileno())
                os.replace(ESTOP_FILE + ".tmp", ESTOP_FILE)
            elif os.path.lexists(ESTOP_FILE):
                os.unlink(ESTOP_FILE)
        except OSError as e:
            log.error("could not update the e-stop file %s (latched=%s), a restart reads the old one: %s",
                      ESTOP_FILE, s["estopped"], e)
            return str(e)
    return ""


def trip(reason, source="local", broadcast=True):
    """Returns an error text if the latch could not be saved (it holds in memory, a restart may lose it), or ""."""
    with _lock:
        first = not _state["estopped"]
        if first:  # a repeat (our own broadcast heard back, a second press) keeps who stopped it and when
            _state.update(estopped=True, reason=reason, since=time.time(), source=source)
    _run_stop_hooks()
    if first:
        log.warning("E-STOP tripped: %s (source=%s)", reason, source)
    try:
        if broadcast:
            send_broadcast(reason)
    finally:
        err = _save()  # motors first (this node's, then the others'), then the disk
    return err


def reset(by):
    """Returns an error text if the saved latch could not be removed (a restart would latch again), or ""."""
    with _lock:
        # A heartbeat heard before the reset may predate the STOP: wait for one from an un-latched safety node.
        _heartbeat["last"] = None
        _state.update(estopped=False, reason=None, since=None, source=None)
    err = _save()
    log.warning("E-STOP reset by %s", by)
    return err


def state():
    with _lock:
        return dict(_state)


def listener_up():
    return _listener["up"]


def heartbeat_ok():
    """True on the safety node (it sends the heartbeat) and on a node that heard it within HEARTBEAT_TIMEOUT_MS."""
    last = _heartbeat["last"]
    return not _heartbeat["required"] or (last is not None
                                          and time.monotonic() - last <= HEARTBEAT_TIMEOUT_MS / 1000.0)


def require_armed():
    from .registry import ToolError

    if not _listener["up"]:
        raise ToolError(
            f"The e-stop listener (udp/{ESTOP_PORT}) is not running on this node, so a STOP from another node "
            "would not reach it. Actuation refused. Check this node's log."
        )
    s = state()
    if s["estopped"]:
        raise ToolError(
            f"E-STOP is latched ({s['reason']!r} from {s['source']}). "
            "Actuation refused. A human must call admin_reset_estop."
        )
    if not heartbeat_ok():
        last = _heartbeat["last"]
        quiet = ("none heard since this node started or was reset" if last is None
                 else f"silent for {time.monotonic() - last:.1f} s")
        raise ToolError(
            f"No heartbeat from the safety node on udp/{ESTOP_PORT} ({quiet}; limit {HEARTBEAT_TIMEOUT_MS} ms). "
            "It may be latched (reset it too), or down or cut off so its e-stop button can't reach this node. "
            "Actuation refused until it is heard again."
        )


def stop_all_local():
    _run_stop_hooks()


def _targets():
    # Broadcast + explicit unicast peers: many Wi-Fi APs (client isolation) drop broadcast.
    bcast = os.environ.get("ESTOP_BROADCAST", "255.255.255.255")
    peers = [p.strip() for p in os.environ.get("ESTOP_PEERS", "").split(",") if p.strip()]
    return [bcast] + peers


def send_broadcast(reason):
    msg = ESTOP_MAGIC + b"|" + reason.encode()[:200]
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
    for addr in _targets():
        for _ in range(3):  # UDP is lossy; repeat
            try:
                s.sendto(msg, (addr, ESTOP_PORT))
            except OSError as e:
                log.error("e-stop send to %s failed: %s", addr, e)
                break
    s.close()


def start_listener():
    def loop():
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        if hasattr(socket, "SO_REUSEPORT"):
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        try:
            s.bind(("", ESTOP_PORT))
        except OSError as e:
            log.error("cannot bind e-stop listener on %d: %s", ESTOP_PORT, e)
            return
        log.info("e-stop listener on udp/%d", ESTOP_PORT)
        _listener["up"] = True
        try:
            while True:
                data, addr = s.recvfrom(512)
                if data.startswith(ESTOP_MAGIC):
                    reason = data[len(ESTOP_MAGIC) + 1 :].decode(errors="replace") or "remote"
                    trip(reason, source=f"lan:{addr[0]}", broadcast=False)
                elif data == HEARTBEAT:
                    _heartbeat["last"] = time.monotonic()
        finally:
            _listener["up"] = False

    threading.Thread(target=loop, name="estop-listener", daemon=True).start()


def start_heartbeat():
    """Run on the safety node: tell every node, every HEARTBEAT_MS, that the safety node is alive."""
    _heartbeat["required"] = False  # this node is the source

    def loop():
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        failing = set()
        while True:
            # Silent while latched: a node that missed the STOP (restarting, off the Wi-Fi) must not be armed by us.
            for addr in ([] if state()["estopped"] else _targets()):
                try:
                    s.sendto(HEARTBEAT, (addr, ESTOP_PORT))
                    failing.discard(addr)
                except OSError as e:
                    if addr not in failing:  # once per outage, not twice a second
                        log.error("heartbeat to %s failed: %s", addr, e)
                        failing.add(addr)
            time.sleep(HEARTBEAT_MS / 1000.0)

    threading.Thread(target=loop, name="estop-heartbeat", daemon=True).start()
    log.info("heartbeat to %s every %d ms", ", ".join(_targets()), HEARTBEAT_MS)


def timed(duration_ms, start_fn, stop_fn):
    """Run start_fn now and stop_fn after duration_ms (clamped). Blocks until done.

    Returns the ms the motion really ran: less than asked when an e-stop cut it short."""
    duration_ms = max(0, min(int(duration_ms), MAX_MOTION_MS))
    ran_ms = duration_ms
    try:
        # start_fn is inside the try: if it fails half way (the first motor written, the second not), stop_fn
        # still runs and de-energizes whatever did start.
        start_fn()
        started = time.monotonic()
        deadline = started + duration_ms / 1000.0
        while time.monotonic() < deadline:
            if state()["estopped"]:
                ran_ms = int((time.monotonic() - started) * 1000)
                break
            time.sleep(0.02)
    finally:
        try:
            stop_fn()
        except Exception:  # a transient bus error: one more try before giving up loudly
            log.exception("stop_fn failed, retrying")
            time.sleep(0.05)
            stop_fn()
    return ran_ms
