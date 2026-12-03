"""STOP on a stalled SD card, and STOP with both robot routes hung (review round 5 follow-ups).

The motors already stopped before the disk write. These cover what was left:
- the STOP *answer* waited for the write (twice: both routes saved the file, one after the other),
- the blocking write ran on the robot servers' only thread, freezing video and telemetry,
- /api/stop had no timeout on its MCP route, so with both routes hung it never answered.
"""
import asyncio
import json
import os
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from types import SimpleNamespace

import httpx
import pytest

from conftest import ROOT, ROBOT_DIR, _clean_env, free_port, wait_robot_ready
from test_review_findings import SlowProxy, new_robot, own_robot, rm, MCP_HEADERS  # noqa: F401  (fixtures)

SLOW_ROBOT = ROOT / "tests/helpers/slow_disk_robot.py"


@pytest.fixture
def slow_robot(tmp_path):
    """The real robot server with every fsync stalled by `stall` seconds, saving its latch to a real file."""
    procs = []

    def spawn(stall):
        port, stream = free_port(), free_port()
        halt = tmp_path / f"halted-{port}"
        p = subprocess.Popen([sys.executable, str(SLOW_ROBOT)], cwd=ROBOT_DIR,
                             env=_clean_env(SIMULATE=1, ROBOT_PORT=port, STREAM_PORT=stream, SAY_CMD="true",
                                            HALT_FILE=halt, FSYNC_STALL_S=stall),
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        procs.append(p)
        wait_robot_ready(f"http://127.0.0.1:{stream}")
        return SimpleNamespace(port=port, stream_port=stream, mcp=f"http://127.0.0.1:{port}/mcp",
                               stream=f"http://127.0.0.1:{stream}", halt_file=halt)
    yield spawn
    for p in procs:
        p.kill()
        p.wait(5)


def tele(r, timeout=10):
    return httpx.get(f"{r.stream}/telemetry", timeout=timeout).json()


def mcp_call(r, tool, args=None, timeout=60):
    body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": args or {}}}
    resp = httpx.post(r.mcp, json=body, headers=MCP_HEADERS, timeout=timeout)
    line = next(ln for ln in resp.text.splitlines() if ln.startswith("data:")) if "data:" in resp.text else resp.text
    return json.loads(line.removeprefix("data:"))


def timed(fn):
    t0 = time.time()
    out = fn()
    return out, time.time() - t0


# --------------------------------------------------------------------------- the robot answers STOP without the disk
@pytest.mark.parametrize("route", ["stream", "mcp"])
def test_a_stop_answers_before_a_stalled_latch_write_finishes(slow_robot, route):
    r = slow_robot(stall=4)
    mcp_call(r, "drive", {"speed": 20, "seconds": 3, "wait": False})
    if route == "stream":
        resp, took = timed(lambda: httpx.post(f"{r.stream}/stop", timeout=30))
        assert resp.status_code == 200 and resp.json()["halted"] is True, resp.text
        text = resp.json()["result"]
    else:
        res, took = timed(lambda: mcp_call(r, "stop"))
        text = res["result"]["content"][0]["text"]
    assert took < 1.5, f"the {route} STOP answered after {took:.1f}s: it waited for the disk"
    assert "still being saved" in text, text          # and it says the restart-proof copy isn't on disk yet
    t = tele(r)
    assert t["halted"] is True and t["moving"] is False and t["latch_saved"] is False
    time.sleep(4.5)
    assert r.halt_file.exists() and tele(r)["latch_saved"] is True


@pytest.mark.parametrize("route", ["stream", "mcp"])
def test_video_and_telemetry_keep_flowing_during_a_stalled_write(slow_robot, route):
    r = slow_robot(stall=3)
    threading.Thread(target=lambda: httpx.post(f"{r.stream}/stop", timeout=30) if route == "stream"
                     else mcp_call(r, "stop"), daemon=True).start()
    time.sleep(0.2)                                    # the write is stalled now
    for _ in range(3):
        _, took = timed(lambda: tele(r, timeout=5))
        assert took < 0.5, f"/telemetry took {took:.1f}s during a {route} STOP's disk write"
        _, took = timed(lambda: httpx.get(f"{r.stream}/snapshot.jpg", timeout=5))
        assert took < 0.5, f"/snapshot.jpg took {took:.1f}s during a {route} STOP's disk write"
        res, took = timed(lambda: mcp_call(r, "get_telemetry", timeout=5))
        assert took < 0.5 and "result" in res, f"MCP get_telemetry took {took:.1f}s during a {route} STOP's write"
        time.sleep(0.3)


def test_both_routes_at_once_write_the_latch_once(slow_robot):
    """The dashboard sends both STOPs together. The second used to queue behind the first's write and then write again
    (2 x the stall before it answered)."""
    r = slow_robot(stall=3)
    out = {}
    a = threading.Thread(target=lambda: out.update(stream=timed(lambda: httpx.post(f"{r.stream}/stop", timeout=30))))
    b = threading.Thread(target=lambda: out.update(mcp=timed(lambda: mcp_call(r, "stop"))))
    a.start(), b.start()
    a.join(30), b.join(30)
    assert out["stream"][1] < 1.5 and out["mcp"][1] < 1.5, {k: round(v[1], 2) for k, v in out.items()}
    t0 = time.time()
    while not tele(r)["latch_saved"] and time.time() - t0 < 10:
        time.sleep(0.2)
    took = time.time() - t0
    assert tele(r)["latch_saved"] is True and took < 4.5, f"the latch took {took:.1f}s more to save: written twice?"


def test_a_stop_on_an_already_saved_latch_does_not_write_again(rm, monkeypatch, tmp_path):
    monkeypatch.setattr(rm, "HALT_FILE", str(tmp_path / "halted"))
    saves = []
    orig = rm.Robot._save_halt
    monkeypatch.setattr(rm.Robot, "_save_halt", staticmethod(lambda on: (saves.append(on), orig(on))[1]))
    r = new_robot(rm)
    assert r.emergency_stop() == "stopped"
    assert r.emergency_stop() == "stopped" and saves == [True], saves
    r.resume()
    assert r.emergency_stop() == "stopped" and saves == [True, False, True], "after a Resume the latch is saved again"


def test_a_failed_latch_write_is_reported_and_retried_by_the_next_stop(rm, monkeypatch, tmp_path):
    monkeypatch.setattr(rm, "HALT_FILE", str(tmp_path / "halted"))
    r = new_robot(rm)
    with monkeypatch.context() as m:
        def denied(*a, **k):
            raise PermissionError("read-only file system")
        m.setattr(os, "open", denied)
        text = r.emergency_stop()
    assert "could not be saved" in text and "read-only" in text and r.halted, text
    assert r.emergency_stop() == "stopped" and (tmp_path / "halted").exists()


def test_a_resume_during_a_stalled_stop_write_stays_consistent(rm, monkeypatch, tmp_path):
    f = tmp_path / "halted"
    monkeypatch.setattr(rm, "HALT_FILE", str(f))
    orig = rm.Robot._save_halt
    monkeypatch.setattr(rm.Robot, "_save_halt", staticmethod(lambda on: (time.sleep(1.0 if on else 0), orig(on))[1]))
    r = new_robot(rm)
    text, took = timed(r.emergency_stop)
    assert took < 0.9 and "still being saved" in text
    r.resume()                                         # waits for the write, then clears it
    assert r.halted is False and not f.exists() and r.halt_saved is False
    r.emergency_stop()                                 # pressed again: it must be written again
    t0 = time.time()
    while not r.halt_saved and time.time() - t0 < 5:   # set after the write and fsync; the file appears before that
        time.sleep(0.05)
    assert f.exists() and r.halted and r.halt_saved


def test_a_save_request_handled_after_a_resume_writes_nothing(rm, monkeypatch, tmp_path):
    """A STOP's save can be handled late (the writer was busy). If a Resume got in first, it must not bring back a
    latch file for a robot that is running again: a restart would latch it for no reason."""
    f = tmp_path / "halted"
    monkeypatch.setattr(rm, "HALT_FILE", str(f))
    r = new_robot(rm)
    with r.halt_io:                                    # the writer is busy: the STOP's save has to wait
        r.emergency_stop()
        r.halted = False                               # what resume() leaves behind once it gets the file lock
    with r.save_cv:
        r.save_cv.wait_for(lambda: r.save_done >= r.save_req, timeout=5)
    assert not f.exists() and r.halt_saved is False


def test_stop_pressed_again_while_resume_clears_the_file_stays_latched(rm, monkeypatch, tmp_path):
    """The reviewer's untested race: STOP lands while resume() is removing the saved latch."""
    f = tmp_path / "halted"
    monkeypatch.setattr(rm, "HALT_FILE", str(f))
    r = new_robot(rm)
    r.emergency_stop()
    orig = rm.Robot._save_halt

    def slow_clear(on):
        if not on:
            threading.Thread(target=r.emergency_stop).start()   # STOP again, mid-clear
            time.sleep(0.5)
        return orig(on)
    monkeypatch.setattr(rm.Robot, "_save_halt", staticmethod(slow_clear))
    with pytest.raises(RuntimeError, match="STOP was pressed again"):
        r.resume()
    monkeypatch.setattr(rm.Robot, "_save_halt", staticmethod(orig))
    t0 = time.time()
    while not f.exists() and time.time() - t0 < 5:
        time.sleep(0.05)
    assert r.halted is True and f.exists(), "the second STOP's latch was lost"
    with pytest.raises(RuntimeError, match="latched"):
        r.drive(20, 0.2, 0, wait=False)


def test_stop_pressed_while_resume_waits_for_the_latch_write_stays_latched(rm, monkeypatch, tmp_path):
    """STOP, Resume (it waits for that STOP's slow latch write), STOP again. Resume read the STOP count only after the
    wait, so it cleared the newer STOP too."""
    f = tmp_path / "halted"
    monkeypatch.setattr(rm, "HALT_FILE", str(f))
    orig = rm.Robot._save_halt
    monkeypatch.setattr(rm.Robot, "_save_halt", staticmethod(lambda on: (time.sleep(1.0 if on else 0), orig(on))[1]))
    r = new_robot(rm)
    r.emergency_stop()                                 # its latch write takes 1 s
    out = {}

    def resume():
        try:
            out["resume"] = r.resume()
        except RuntimeError as e:
            out["resume"] = str(e)
    t = threading.Thread(target=resume)
    t.start()
    time.sleep(0.3)                                    # Resume is waiting for the write
    r.emergency_stop()                                 # STOP pressed after Resume
    t.join(5)
    assert "STOP was pressed again" in out["resume"] and r.halted is True, out
    with pytest.raises(RuntimeError, match="latched"):
        r.drive(20, 0.2, 0, wait=False)
    assert f.exists() and r.halt_saved, "the newer STOP's saved latch was removed"


# --------------------------------------------------------------------------- the dashboard's STOP always answers
def test_a_stop_never_answers_with_an_earlier_stops_mcp_call(monkeypatch):
    """STOP, Resume, STOP: the second STOP must not be answered by the first one's MCP call, which may have reached the
    robot before the Resume."""
    import app as beam_app
    sent = []

    async def stream_down():
        raise ConnectionError("stream app down")

    async def mcp_stop():
        n = len(sent)
        sent.append(n)
        await asyncio.sleep(0.5)
        return "mcp", f"stopped #{n}"
    monkeypatch.setattr(beam_app, "_stop_via_stream", stream_down)
    monkeypatch.setattr(beam_app, "_stop_via_mcp", mcp_stop)

    async def go():
        first = asyncio.create_task(beam_app.robot_estop())
        await asyncio.sleep(0.3)                       # (a Resume could land here)
        second = await beam_app.robot_estop()
        return await first, second
    first, second = asyncio.run(go())
    assert first[2] == "stopped #0" and second[2] == "stopped #1" and sent == [0, 1], (first, second)


def test_dashboard_stop_answers_fast_on_a_stalled_disk(slow_robot, start_app):
    r = slow_robot(stall=4)
    app = start_app(robot_mcp=r.mcp, ROBOT_STREAM_URL=r.stream)
    assert app.post("/api/drive", json={"speed": 20, "seconds": 3}).json()["ok"]
    time.sleep(0.3)
    resp, took = timed(lambda: app.post("/api/stop"))
    assert resp.status_code == 200 and resp.json()["ok"], resp.text
    assert took < 2.0, f"/api/stop answered after {took:.1f}s on a 4 s disk stall"
    assert tele(r)["halted"] is True and tele(r)["moving"] is False


def test_dashboard_stop_reports_a_failure_when_both_routes_hang(start_app, monkeypatch):
    """Both routes accept and then say nothing. The page must get an answer (STOP FAILED), not wait forever."""
    hung_mcp, hung_stream = SlowProxy(1, delay=120), SlowProxy(1, delay=120)
    try:
        app = start_app(robot_mcp=f"http://127.0.0.1:{hung_mcp.port}/mcp",
                        ROBOT_STREAM_URL=f"http://127.0.0.1:{hung_stream.port}", MCP_STOP_TIMEOUT_S=3)
        resp, took = timed(lambda: app.post("/api/stop"))
        assert resp.status_code == 502 and resp.json()["ok"] is False, resp.text
        assert "stream app" in resp.json()["error"] and "MCP stop" in resp.json()["error"]
        assert took < 5, f"/api/stop took {took:.1f}s with both routes hung"
        assert app.get("/api/state").json()["halted"] is True
    finally:
        hung_mcp.close()
        hung_stream.close()


def test_repeated_stops_with_mcp_hung_do_not_pile_up(monkeypatch):
    """30 STOPs with MCP hung used to leave 31 background tasks (and connections) until MCP came back. Now at most
    MAX_MCP_STOPS_IN_FLIGHT wait at once, and each gives up after MCP_STOP_TIMEOUT_S."""
    import app as beam_app
    hung = SlowProxy(1, delay=120)
    monkeypatch.setattr(beam_app, "halt", {"on": False, "at": None})
    monkeypatch.setattr(beam_app, "ROBOT_MCP_URL", f"http://127.0.0.1:{hung.port}/mcp")
    monkeypatch.setattr(beam_app, "MCP_STOP_TIMEOUT_S", 1.0)

    async def fast_stream_stop():
        return "stream", "stopped"
    monkeypatch.setattr(beam_app, "_stop_via_stream", fast_stream_stop)

    async def go():
        for _ in range(30):
            ok, via, _ = await beam_app.robot_estop()
            assert ok and via == "stream"
        peak = len(beam_app._bg)
        await asyncio.sleep(1.5)
        return peak, len(beam_app._bg)
    try:
        peak, after = asyncio.run(go())
    finally:
        hung.close()
    assert peak <= beam_app.MAX_MCP_STOPS_IN_FLIGHT, f"{peak} MCP stops were left running at once"
    assert after == 0, f"{after} MCP stops still running after their timeout"


def test_dashboard_resume_does_not_ask_again_over_mcp_when_the_robot_refuses(slow_robot, start_app):
    """STOP, Resume (the robot waits for STOP's slow latch write), STOP again. The robot refuses that Resume; the
    dashboard used to ask again with the MCP `resume` tool, and that second resume cleared the second STOP."""
    r = slow_robot(stall=2.5)
    app = start_app(robot_mcp=r.mcp, ROBOT_STREAM_URL=r.stream)
    assert app.post("/api/stop").status_code == 200
    time.sleep(0.4)                                    # STOP's MCP route lands too
    out = {}
    t = threading.Thread(target=lambda: out.update(resume=app.post("/api/resume", json={})))
    t.start()
    time.sleep(0.8)                                    # the robot's resume is waiting for the latch write
    assert app.post("/api/stop").status_code == 200    # STOP pressed after Resume
    t.join(30)
    assert tele(r)["halted"] is True, f"the second STOP was cleared: {out['resume'].text}"
    assert out["resume"].status_code == 502 and app.get("/api/state").json()["halted"] is True, out["resume"].text


@pytest.mark.parametrize("estop_ok", [True, False])
def test_dashboard_resume_keeps_a_stop_pressed_while_the_robot_resumed(monkeypatch, estop_ok):
    """A STOP that lands while Resume waits for the robot stands: Resume must not clear it in this app. If the STOP
    sent after it fails, the page must not say the robot stays stopped."""
    import app as beam_app
    monkeypatch.setattr(beam_app, "halt", {"on": True, "at": time.time()})
    monkeypatch.setattr(beam_app, "from_page", lambda request: True)
    monkeypatch.setattr(beam_app, "ROBOT_STREAM_URL", "http://127.0.0.1:1")   # no stream app: Resume goes over MCP

    sent = []

    async def mcp_resume(tool, args):
        if tool == "get_telemetry":
            tele = {"halted": True, "halt_gen": 7, "mono": 100}
            return beam_app.JSONResponse({"ok": True, "result": json.dumps(tele)})
        sent.append(args)
        beam_app.halt.update(at=beam_app.halt["at"] + 1)   # STOP pressed again while the robot resumed
        return beam_app.JSONResponse({"ok": True, "result": "resumed"})
    monkeypatch.setattr(beam_app, "robot_call", mcp_resume)
    stops = []

    async def estop():   # the robot may have taken that STOP before the Resume: it must be latched again
        stops.append(1)
        return (True, "mcp", "stopped") if estop_ok else (False, None, "both routes down")
    monkeypatch.setattr(beam_app, "robot_estop", estop)
    resp = asyncio.run(beam_app.resume(None))
    assert beam_app.halt["on"] is True and resp.status_code == 409, resp
    assert json.loads(resp.body)["halted"] is (True if estop_ok else None), resp.body
    # the MCP Resume names the latch it clears, and a deadline on the robot's clock
    assert stops == [1] and sent == [{"gen": 7, "until": 100 + beam_app.MCP_STOP_TIMEOUT_S}], (stops, sent)


def test_a_resume_over_mcp_gives_up_after_the_mcp_stop_timeout(monkeypatch):
    """The MCP client waits minutes for an answer, and Resume held the one-at-a-time lock all that time."""
    import app as beam_app
    monkeypatch.setattr(beam_app, "halt", {"on": True, "at": time.time()})
    monkeypatch.setattr(beam_app, "from_page", lambda request: True)
    monkeypatch.setattr(beam_app, "ROBOT_STREAM_URL", "http://127.0.0.1:1")   # no stream app: Resume goes over MCP
    monkeypatch.setattr(beam_app, "MCP_STOP_TIMEOUT_S", 0.3)

    async def hung_resume(tool, args):
        if tool == "get_telemetry":
            return beam_app.JSONResponse({"ok": True, "result": json.dumps({"halt_gen": 7, "mono": 100})})
        await asyncio.sleep(30)
    monkeypatch.setattr(beam_app, "robot_call", hung_resume)
    stops = []

    async def estop():
        stops.append(1)
        return True, "mcp", "stopped"
    monkeypatch.setattr(beam_app, "robot_estop", estop)
    resp, took = timed(lambda: asyncio.run(beam_app.resume(None)))
    assert resp.status_code == 502 and took < 2 and "no answer in 0.3 s" in json.loads(resp.body)["error"], resp.body
    assert stops == [1], "a Resume that may still land must be followed by a STOP"


class HoldResumeProxy:
    """TCP proxy to a robot's stream port (a stalled tunnel): holds each `POST /resume` for `delay` s and the robot's
    answer to it for `answer_delay` s, and drops requests that start with `drop`. The rest passes straight through.
    `answers` collects what the robot sent."""

    def __init__(self, target_port, delay, answer_delay=0, drop=None):
        self.answers, ready, loop = [], threading.Event(), asyncio.new_event_loop()

        async def pipe(r, w, upstream, resumes):
            try:
                while data := await r.read(65536):
                    if upstream and drop and data.startswith(drop):
                        return                         # never answered
                    if upstream and data.startswith(b"POST /resume"):
                        resumes.append(data)
                        await asyncio.sleep(delay)
                    if not upstream:
                        self.answers.append(data)
                        if resumes:                    # once, however many pieces the answer comes in
                            resumes.clear()
                            await asyncio.sleep(answer_delay)
                    w.write(data)
                    await w.drain()
            except OSError:
                pass
            if not upstream:   # the robot's side stays open after the dashboard gives up: a held request lands whole
                w.close()

        async def handle(cr, cw):
            sr, sw = await asyncio.open_connection("127.0.0.1", target_port)
            resumes = []
            await asyncio.gather(pipe(cr, sw, True, resumes), pipe(sr, cw, False, resumes))

        async def main():
            server = await asyncio.start_server(handle, "127.0.0.1", 0)
            self.port = server.sockets[0].getsockname()[1]
            ready.set()
            await asyncio.Event().wait()
        threading.Thread(target=loop.run_until_complete, args=(main(),), daemon=True).start()
        assert ready.wait(5)


@pytest.mark.parametrize("mode", ["stop_again", "other_client_stops", "resume_only", "stop_fails"])
def test_a_resume_held_up_in_the_tunnel_does_not_lift_the_stop_when_it_lands(own_robot, start_app, mode):
    """The reviewer's repro: the stream tunnel holds POST /resume 4.5 s, longer than the dashboard waits (3 s). The
    robot used to read the STOP count when the Resume arrived, so the late Resume cleared a STOP pressed meanwhile, or
    lifted the latch after the page had said the robot stays stopped. Another client could then drive.
    other_client_stops: held 1.5 s, inside the robot's deadline, and another client's STOP lands first.
    stop_fails: the STOP the dashboard sends after the failed Resume can't reach the robot either (MCP down, the tunnel
    drops /stop)."""
    r = own_robot()
    fails = mode == "stop_fails"
    proxy = HoldResumeProxy(r.stream_port, delay=1.5 if mode == "other_client_stops" else 4.5,
                            drop=b"POST /stop" if fails else None)
    app = start_app(robot_mcp="http://127.0.0.1:1/mcp" if fails else r.mcp,
                    ROBOT_STREAM_URL=f"http://127.0.0.1:{proxy.port}")
    if fails:
        mcp_call(r, "stop")                            # latched by another client: this dashboard can't reach a stop
    else:
        assert app.post("/api/stop").status_code == 200
    time.sleep(0.5)                                    # STOP's MCP route lands too
    out, t0 = {}, time.time()
    t = threading.Thread(target=lambda: out.update(resume=app.post("/api/resume", json={})))
    t.start()
    if mode == "stop_again":
        time.sleep(1.0)
        assert app.post("/api/stop").status_code == 200   # STOP pressed after Resume, before the Resume landed
    elif mode == "other_client_stops":
        time.sleep(0.5)
        mcp_call(r, "stop")                            # e.g. Claude Code in another beam
    t.join(30)
    assert out["resume"].status_code == 502, out["resume"].text
    # the page says the robot stays stopped only when the STOP after the failed Resume got through
    assert out["resume"].json()["halted"] is (None if fails else True), out["resume"].text
    time.sleep(max(0.0, t0 + 6 - time.time()))         # the held Resume reaches the robot
    assert tele(r)["halted"] is True, "the held Resume lifted the latch after the page said the robot stays stopped"
    assert app.get("/api/state").json()["halted"] is True
    assert any(b"still latched" in a for a in proxy.answers), "the held Resume never reached the robot"
    drive = mcp_call(r, "drive", {"speed": 20, "seconds": 0.3})["result"]   # another client
    assert drive["isError"] and "latched" in drive["content"][0]["text"], drive


def test_a_resume_that_names_an_older_stop_is_refused(own_robot):
    r = own_robot()
    mcp_call(r, "stop")
    gen = tele(r)["halt_gen"]
    mcp_call(r, "stop")                                # a newer STOP
    assert httpx.post(f"{r.stream}/resume", json={"gen": gen}).status_code == 500
    assert mcp_call(r, "resume", {"gen": gen})["result"]["isError"]
    for bad in ({"gen": None}, {"gen": "1"}, {"gen": True}, []):   # never read as "no gen" (clear whatever is latched)
        assert httpx.post(f"{r.stream}/resume", json=bad).status_code == 400, bad
    t = tele(r)
    late = {"gen": t["halt_gen"], "until": t["mono"] - 1}   # the right latch, but its sender gave up on it
    assert httpx.post(f"{r.stream}/resume", json=late).status_code == 500
    assert mcp_call(r, "resume", late)["result"]["isError"]
    for bad in (b'{"until": "soon"}', b'{"until": true}', b'{"until": NaN}', b'{"until": Infinity}'):
        assert httpx.post(f"{r.stream}/resume", content=bad, headers=MCP_HEADERS).status_code == 400, bad
    assert tele(r)["halted"] is True
    assert mcp_call(r, "resume", {"gen": tele(r)["halt_gen"]})["result"]["content"][0]["text"] == "resumed"
    assert tele(r)["halted"] is False


def test_a_resume_whose_answer_comes_back_too_late_leaves_the_robot_stopped(own_robot, start_app):
    """The robot took the Resume, but its answer reaches the dashboard after it gave up (3 s). The page says the robot
    stays stopped, so the dashboard must STOP it again."""
    r = own_robot()
    proxy = HoldResumeProxy(r.stream_port, delay=0, answer_delay=3.5)
    app = start_app(robot_mcp=r.mcp, ROBOT_STREAM_URL=f"http://127.0.0.1:{proxy.port}")
    assert app.post("/api/stop").status_code == 200
    time.sleep(0.5)
    resp = app.post("/api/resume", json={})
    assert resp.status_code == 502 and resp.json()["halted"] is True, resp.text
    assert tele(r)["halted"] is True, "the page says the robot stays stopped, but it can drive"
    time.sleep(1.5)                                    # the held answer comes through
    assert any(b'"result":"resumed"' in a for a in proxy.answers), proxy.answers   # the robot did resume


def test_a_resume_right_after_stop_waits_for_the_slower_stop_route(own_robot, start_app):
    """STOP answers once the stream app took it, while its MCP stop is still on its way. A Resume pressed then cleared
    the latch, and that MCP stop set it again (or, now that a Resume names the STOP count, refused the Resume)."""
    r = own_robot()
    slow = SlowProxy(r.port, delay=0.5)               # an MCP stop through it takes about 2 s, well under its 5 s
    try:
        app = start_app(robot_mcp=f"http://127.0.0.1:{slow.port}/mcp", ROBOT_STREAM_URL=r.stream)
        assert app.post("/api/stop").json()["via"] == "stream"
        resp = app.post("/api/resume", json={})
        assert resp.status_code == 200, resp.text
        time.sleep(3.5)                                # past any MCP stop still on its way
        assert tele(r)["halted"] is False, "the robot was latched again after the page said it resumed"
    finally:
        slow.close()


def test_a_second_resume_press_is_turned_away_while_the_first_is_on_its_way(own_robot, start_app):
    """Two Resume presses at once: the robot refused the second (it names an older STOP count) and the dashboard then
    stopped the robot again, or answered "STOP was pressed again" while the robot could drive."""
    r = own_robot()
    proxy = HoldResumeProxy(r.stream_port, delay=1.0)  # the first Resume is still on its way when the second comes
    app = start_app(robot_mcp=r.mcp, ROBOT_STREAM_URL=f"http://127.0.0.1:{proxy.port}")
    assert app.post("/api/stop").status_code == 200
    time.sleep(0.5)
    out = {}
    t = threading.Thread(target=lambda: out.update(first=app.post("/api/resume", json={})))
    t.start()
    time.sleep(0.3)
    second = app.post("/api/resume", json={})
    t.join(30)
    assert out["first"].status_code == 200, out["first"].text
    assert second.status_code == 409 and "halted" not in second.json(), second.text   # no "the robot stays stopped"
    assert tele(r)["halted"] is False


# --------------------------------------------------------------------------- STOP never queues behind other robot calls
def test_mcp_stop_does_not_wait_for_a_busy_thread_pool(rm, monkeypatch):
    """drive(wait=True), look and say each hold a thread of asyncio's default pool for seconds (8 threads on a
    4-core Pi). The MCP `stop` used to queue behind them while the car kept moving."""
    r = new_robot(rm)
    monkeypatch.setattr(rm, "robot", r)

    async def scenario():
        loop = asyncio.get_running_loop()
        loop.set_default_executor(ThreadPoolExecutor(max_workers=2))
        release = threading.Event()
        busy = [loop.run_in_executor(None, release.wait, 10) for _ in range(2)]   # every default thread is taken
        try:
            r.drive(-20, 3, 0, wait=False)
            assert r.car.speed == -20
            t0 = time.time()
            out = await asyncio.wait_for(rm.stop(), 2)
            return out, time.time() - t0
        finally:
            release.set()
            await asyncio.gather(*busy)

    out, took = asyncio.run(scenario())
    assert out.startswith("stopped") and took < 1.0, (out, took)
    assert r.car.speed == 0 and r.halted


@pytest.mark.parametrize("route", ["mcp", "stream"])
def test_a_resume_queued_behind_a_busy_thread_pool_does_not_clear_a_later_stop(rm, monkeypatch, route):
    """Resume waits for a thread of the shared pool (STOP has its own). A STOP pressed while it waits is newer: the
    Resume used to read the STOP count only once it got a thread, and cleared that STOP."""
    r = new_robot(rm)
    monkeypatch.setattr(rm, "robot", r)
    r.emergency_stop()

    async def scenario():
        loop = asyncio.get_running_loop()
        loop.set_default_executor(ThreadPoolExecutor(max_workers=2))
        release = threading.Event()
        busy = [loop.run_in_executor(None, release.wait, 10) for _ in range(2)]   # every default thread is taken
        try:
            async def body():
                return b"{}"
            request = SimpleNamespace(headers={"content-type": "application/json"}, body=body)   # a JSON POST, no gen
            resume = asyncio.ensure_future(rm.resume() if route == "mcp" else rm.resume_route(request))
            await asyncio.sleep(0.2)                   # Resume is queued for a thread
            await asyncio.wait_for(rm.stop(), 2)       # STOP pressed after it
        finally:
            release.set()
            await asyncio.gather(*busy)
        return (await asyncio.gather(resume, return_exceptions=True))[0]

    out = asyncio.run(scenario())
    assert r.halted is True, f"the later STOP was cleared: {out}"
