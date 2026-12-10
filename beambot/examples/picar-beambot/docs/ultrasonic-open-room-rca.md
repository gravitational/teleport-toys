# RCA: PiCar-X (HAT build) stalls or barely moves during auto-map in open rooms

**Status:** fixed, verified on hardware. **Branch:** `beambot-review-followups`, commit `0540b8d`
(on top of `ba9b117`, "an empty room no longer blocks the HAT car's forward drives").
**Scope:** `HW=hat` builds only (Arch Linux ARM + `robot_hat_lite.py`). The SunFounder driver path
(`picarx` library, default `HW`) is not affected — it has its own ultrasonic implementation.

## Summary

After deploying `ba9b117` (which made "nothing in range" a valid 343 cm reading instead of treating it
as a dead sensor), the car could drive in open rooms but auto-map runs still made only tiny or no
progress on moves ~30-40 onward, logging repeated `refused: no valid distance reading (ultrasonic
unavailable)`. The ultrasonic module was intermittently not responding to about half of its pings —
not because of a wiring fault or Python scheduling jitter, but because the control loop was
re-triggering it faster than the physical module could recover between pings. Pacing triggers to at
least 150 ms apart (`Hat.MIN_CYCLE_S`) cut the miss rate from ~47% to under 1% and fixed the problem.

## Background: the `ba9b117` fix and what it didn't cover

`Hat.ultrasonic_cm()` in `robot_hat_lite.py` returns `-1` ("no valid reading") for three distinct
reasons:
1. the echo line is still high from a previous ping when a new one starts (`stuck_high`),
2. no echo pulse starts within a short wait budget after the trigger (`no_echo_start`),
3. the measured round-trip is under the sensor's ~2 cm minimum.

Before `ba9b117`, "nothing in range" (the echo line staying high for the full 20 ms measurement
window because no object reflected a pulse) was *also* folded into reason 2's `-1`, even though it's
a completely normal reading on open floor. `ba9b117` fixed that specific case, reporting it as the
range ceiling (343 cm, a valid distance) instead. That fix is correct and unrelated to this one.

What it didn't change: reason 2 can still legitimately fire when the sensor genuinely doesn't start an
echo pulse in time — which turned out to be happening on a large fraction of calls, for a reason
unrelated to range.

## Diagnosis

### Symptom

Live auto-map runs after `ba9b117` showed:
- moves 30-40 (and beyond) making little or no net progress,
- the explorer log repeatedly recording `refused: no valid distance reading (ultrasonic unavailable)`,
- a from-scratch reproduction: a single, isolated 5 s forward `drive` MCP call (nothing else running)
  never moved the car at all — pose and `moving` stayed unchanged for the whole call.

### Ruled out: Python scheduling jitter

Hypothesis: `ba9b117` shortened the "wait for the echo pulse to start" budget from 20 ms to 5 ms to
keep each read inside the 50 ms control tick. 5 ms is a tight margin against ordinary Python/gpiod
scheduling delays (GIL handoffs, the camera thread, the asyncio MCP server), so a module that
actually *would* answer within ~1 ms could be getting missed because the reading thread wasn't
scheduled back in time.

Instrumentation added to `Hat.ultrasonic_cm()` logged, for every call: which branch it took, how many
times it polled the echo GPIO line while waiting, the largest gap between any two consecutive polls,
and the total elapsed time. 943 samples were collected with the robot stationary and nothing else
driving it, ruling out motor/camera contention as a factor.

Results contradicted the jitter hypothesis:
- **Failures** polled the echo line 90-116 times, evenly spaced about 0.04-0.05 ms apart, for the
  entire 5 ms budget, with the largest single gap between polls typically under 0.3 ms. A thread that
  was preempted for several milliseconds would show a handful of polls and one huge gap — it did not.
  The reading thread ran smoothly for the whole wait; the echo line genuinely never went high.
- **Successes** clustered tightly at ~2.3 ms elapsed, nowhere near the 5 ms deadline — not a
  population of "almost late" reads that occasionally tip over.
- The sequence of outcomes was an almost perfect alternating `S F S F S F ...` pattern: 496 successes
  and 447 failures in 943 calls, with failure runs essentially always exactly 1 long (one run of 2 in
  the whole sample). A wiring fault or random hardware flakiness would not produce such a clean
  period-2 pattern; a systematic timing mismatch would.

### Confirmed: trigger-rate mismatch with the sensor's own recovery time

Gap analysis on the same data: the next trigger landed ~78.6 ms after a success (which itself can take
up to 20 ms if it's a full-range "nothing in range" echo) but only ~56 ms after a failure (which
returns quickly, after the 5 ms budget). HC-SR04-style modules are commonly documented as needing on
the order of 60-100 ms between triggers to let the transducer's ultrasonic ringing settle, especially
after a full-range pulse that had nothing to dampen it. Our control loop pings on every single 50 ms
tick with no minimum spacing, so roughly every other trigger landed before the module had recovered
and got no response at all.

This also explains the actual drive stalls, not just the raw `-1` readings: `robot_mcp.py`'s
`_forward_blocked()` is

```python
if not ALLOW_BLIND_FORWARD and (self.distance <= 0 or now - self.distance_ok_at > SENSOR_MAX_AGE_S):
    return "no valid distance reading (ultrasonic unavailable)"
```

The `self.distance <= 0` clause fires on *any single instantaneous miss*, independent of the 0.5 s
staleness grace period (`distance_ok_at`). With ~47% of individual ticks reading `-1`, almost any
drive command had close to even odds of being halted on the very next control tick — matching both
the automap log and the from-scratch reproduction (a clean 5 s drive request never moved the car).

### Verifying the fix before committing

Rather than guess at a value, two pacing intervals were tried and measured with the same
instrumentation, confirming the mechanism and tuning the fix empirically:

| `MIN_CYCLE_S` | real triggers sampled | failures |
|---|---|---|
| (none, pre-fix) | 943 | 447 (47%) |
| 0.07 s | 298 | 124 (42%) — barely moved the needle; the natural post-success gap (~78 ms) already exceeded 0.07 s and still failed |
| 0.15 s | 146 (idle) | 0 (0%) |
| 0.15 s | 448 (during a live 5 s drive, motors+camera+MCP all active) | 1 (0.2%) |

0.15 s was chosen as the production value.

## Fix

`Hat` now remembers the time of its last trigger and its last reading. A call within `MIN_CYCLE_S`
(0.15 s) of the last trigger skips re-triggering the hardware and returns the last reading instead of
risking an unanswered ping:

```python
MIN_CYCLE_S = 0.15

def ultrasonic_cm(self, timeout=0.02):
    now = time.perf_counter()
    if now - self._last_trigger_at < self.MIN_CYCLE_S:
        return self._last_cm
    self._last_trigger_at = now
    ...  # unchanged trigger/measure logic; every exit path now also updates self._last_cm
```

This does not change `robot_mcp.py`'s staleness logic (`SENSOR_MAX_AGE_S` = 0.5 s): a value reused for
up to ~150 ms is still well inside that grace window, and the control loop's own tick (50 ms) means a
caller normally gets either a fresh reading or one reused for at most two ticks.

Net effect: the sensor is now sampled at roughly its own natural cycle time instead of being
over-driven, and `robot_mcp.py`'s forward-motion check (which reacts to any instantaneous bad reading,
not just a stale one) essentially never sees that `-1` state during normal driving.

## Verification on hardware

With the fix deployed (`/opt/picar-beambot/robot_hat_lite.py`, `picar-robot.service` restarted):

- **Isolated 5 s drive, open space, nothing else running:** ran the full duration
  (`stopped: drive time elapsed`), traveled 44.9 cm, 447/448 real ultrasonic triggers succeeded.
- **Full auto-map run:** 133 moves and 12.52 m² explored, versus 9-10 moves and ~2-3.5 m² explored on
  the same room before the fix. A single isolated `refused: no valid distance reading` appeared in the
  entire run (well within the existing 0.5 s staleness grace, and not part of a repeating pattern).
- **Real obstacle detection still works:** a separate drive test correctly stopped on a real obstacle
  (`stopped: obstacle at 3.7 cm`) rather than masking it, confirming the pacing reuse-last-reading path
  doesn't paper over genuine obstacles appearing between samples.

## What this does *not* fix / out of scope

- **Option 2 (loosen `_forward_blocked()`'s instantaneous check) was not needed.** It was identified as
  a second, independent contributing factor (any single bad tick blocks forward motion regardless of
  how fresh the last good reading was) and was planned as a fallback if pacing alone wasn't enough. It
  was not: the residual failure rate (<1%, isolated, non-repeating) is low enough that this wasn't
  required. It remains a reasonable defensive follow-up if future hardware shows a higher residual
  miss rate, since it would make the safety check rely purely on `SENSOR_MAX_AGE_S` staleness rather
  than instantaneous reads.
- **The SunFounder (`picarx` library) driver path is untouched** — it has its own ultrasonic
  implementation, not `robot_hat_lite.py`.
- **This does not address** the unrelated `RuntimeError: drive failed: ValidationError: 1 validation
  error for CallToolResult` seen at the tail of one auto-map test run, nor a subsequent, apparently
  unrelated loss of the robot's Teleport agent connectivity (`tsh ls` / `tsh apps ls` stopped showing
  the robot's node/apps) during that same test session. Both warrant separate investigation; neither
  reproduced the sensor-pacing symptom this RCA covers, and the pacing fix was already verified working
  (133 moves, 12.52 m² explored) before that unrelated error occurred.

## Changes made

- `beambot/examples/picar-beambot/robot/robot_hat_lite.py` (commit `0540b8d`): added `Hat.MIN_CYCLE_S`
  pacing to `ultrasonic_cm()` as described above. 17 lines added, 2 removed.
- No change to `robot_mcp.py`, `automap.py`, or any test in this round (Option 2 not applied — see
  above).
- Temporary debug instrumentation used to diagnose and verify this (poll counts, gap timings, outcome
  logging to `/var/lib/picar-beambot/ultrasonic_debug.log`) was **not** committed; it only ever existed
  in scratch copies on the laptop and a temporarily-deployed copy on the robot, both removed before
  finalizing. The committed/deployed file has no debug logging.
