/*
 * Teleport
 * Copyright (C) 2026  Gravitational, Inc.
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */

package slack

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/pelletier/go-toml"
	"github.com/stretchr/testify/require"
)

func TestParseSRECommand(t *testing.T) {
	for text, want := range map[string]string{
		"investigate":                    "investigate ",
		"Investigate `1A2B3C4D5E6F7A8B`": "investigate 1a2b3c4d5e6f7a8b",
		"submit":                         "submit ",
		" run ":                          "run ",
		"done":                           "done ",
		"investigate the payments alert": "",
		"investigate further":            "",
		"investigate 1a2b3c":             "",
		"run the tests":                  "",
		"done?":                          "",
		"submit it":                      "",
	} {
		command, fingerprint, ok := parseSRECommand(text)
		require.Equal(t, want != "", ok, text)
		if ok {
			require.Equal(t, want, command+" "+fingerprint, text)
		}
	}
}

// TestSREConfig reads the [beams.sre] block of config.toml.example, uncommented.
func TestSREConfig(t *testing.T) {
	tree, err := toml.Load(`
[beams]
enabled = true
[beams.sre]
phase = "slack-sre"
roles = "beam-user,oncall-reader"
[beams.sre.env]
CR_KUBE_CLUSTER = "example-k8s"
CR_APPROVAL_ROLE = "oncall-writer"
`)
	require.NoError(t, err)
	var conf Config
	require.NoError(t, tree.Unmarshal(&conf))
	require.Equal(t, SREConfig{
		Phase: "slack-sre",
		Roles: "beam-user,oncall-reader",
		Env:   map[string]string{"CR_KUBE_CLUSTER": "example-k8s", "CR_APPROVAL_ROLE": "oncall-writer"},
	}, conf.Beams.SRE)
}

func TestAlertFingerprints(t *testing.T) {
	require.Equal(t, []string{"1a2b3c4d5e6f7a8b"}, alertFingerprints("*Fingerprint:* `1a2b3c4d5e6f7a8b`\nfingerprint: 1A2B3C4D5E6F7A8B"))
	require.Equal(t, []string{"0f0f0f0f0f0f0f0f", "1a2b3c4d5e6f7a8b"}, alertFingerprints("Fingerprint: 1a2b3c4d5e6f7a8b\nFingerprint: 0f0f0f0f0f0f0f0f"))
	require.Empty(t, alertFingerprints("pod web-1a2b3c4d5e6f7a8b crashed; trace 1a2b3c4d5e6f7a8b"), "only labeled fingerprints count")
	require.Empty(t, alertFingerprints("Fingerprint: 1a2b3c4d5e6f7a8b9c"), "too long")
}

// TestThreadParentText reads an Alertmanager message, whose template text is
// in an attachment.
func TestThreadParentText(t *testing.T) {
	var query url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		query.Set("path", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"messages":[{"type":"message","text":"","bot_id":"B1","attachments":[{"fallback":"[FIRING:1] KubePodCrashLooping","title":"[FIRING:1] KubePodCrashLooping","text":"*Alert:* web is crash looping\n*Fingerprint:* 1a2b3c4d5e6f7a8b"}]}]}`)
	}))
	defer srv.Close()

	text, err := Bot{client: resty.New().SetBaseURL(srv.URL)}.ThreadParentText(t.Context(), "C1", "1700000000.000100")
	require.NoError(t, err)
	require.Equal(t, []string{"1a2b3c4d5e6f7a8b"}, alertFingerprints(text))
	require.Equal(t, url.Values{"path": {"/conversations.replies"}, "channel": {"C1"}, "ts": {"1700000000.000100"}, "limit": {"1"}}, query)
}

// writeFakeOncallTSH fakes tsh, with the on-call CLI in the thread's beam.
// Fingerprint ffffffffffffffff fails the investigation after it started its
// beam, eeeeeeeeeeeeeeee isn't firing, dddddddddddddddd loses the connection
// before any result, and cccccccccccccccc right after the agent's own output.
// A file in dir changes the next such command: fail-add, fail-submit (nothing
// filed), fail-setup (filed, then failed), fail-run (no approval in time),
// fail-midrun (lost the executor after a step), fail-teardown, fail-rm, and
// gone-rm (the beam was already deleted). A file named ls replaces the
// beam list.
func writeFakeOncallTSH(t *testing.T) (tshPath, logPath, dir string) {
	dir = t.TempDir()
	logPath = filepath.Join(dir, "calls")
	tshPath = filepath.Join(dir, "tsh")
	script := `#!/bin/sh
echo "$@" >> ` + logPath + `
case "$3 $4" in
"beams ls")
  if [ -e ` + dir + `/ls ]; then cat ` + dir + `/ls; exit; fi
  echo '[{"id":"sre-beam","uuid":"beam-uuid","owner":"alice@example.com"},{"id":"inv","uuid":"inv-uuid","owner":"bot-beam-beam-uuid"},{"id":"lost","uuid":"lost-uuid","owner":"bot-beam-beam-uuid"},{"id":"exec","uuid":"exec-uuid","owner":"bot-beam-inv-uuid"}]' ;;
"beams add")
  if [ -e ` + dir + `/fail-add ]; then rm ` + dir + `/fail-add; echo 'ERROR: no capacity' >&2; exit 1; fi
  echo '{"id":"sre-beam"}' ;;
"beams rm")
  if [ -e ` + dir + `/fail-rm ]; then rm ` + dir + `/fail-rm; echo 'ERROR: proxy unavailable' >&2; exit 1; fi
  if [ -e ` + dir + `/gone-rm ]; then rm ` + dir + `/gone-rm; echo "ERROR: \"beam\" \"$5\" does not exist" >&2; exit 1; fi
  echo ok ;;
"beams exec")
  case "$6" in
  *"'ffffffffffffffff'"*)
    echo '{"outcome":"failed","summary":null,"draft":null,"conclusion":null,"investigator":"inv-uuid","error":"the agent gave up"}'
    echo 'error: the agent gave up' >&2
    exit 1 ;;
  *"'dddddddddddddddd'"*)
    echo 'ERROR: connection lost' >&2
    exit 1 ;;
  *"'cccccccccccccccc'"*)
    echo '{"type":"assistant","text":"<!channel> checking the pods"}'
    echo 'ERROR: connection lost' >&2
    exit 1 ;;
  *"'eeeeeeeeeeeeeeee'"*)
    echo '{"outcome":"failed","summary":null,"draft":null,"conclusion":null,"investigator":null,"error":"no firing alert with fingerprint eeeeeeeeeeeeeeee"}'
    echo 'error: no firing alert with fingerprint eeeeeeeeeeeeeeee' >&2
    exit 1 ;;
  *"'oncall' 'investigate'"*)
    echo 'starting investigator beam'
    echo '{"outcome":"drafted","summary":"web is out of memory. <!channel> <@UBOB> <https://evil.example|logs> & more","draft":"/home/beams/cr.yaml","conclusion":null,"investigator":"inv-uuid","error":null}' ;;
  *"'cat' '/home/beams/cr.yaml'"*) printf 'summary: raise the memory limit\nsteps:\n  - run: kubectl set resources\n' ;;
  *"'oncall' 'submit'"*)
    if [ -e ` + dir + `/fail-submit ]; then rm ` + dir + `/fail-submit; echo 'error: oncall-writer is not requestable' >&2; exit 1; fi
    if [ -e ` + dir + `/fail-setup ]; then
      rm ` + dir + `/fail-setup
      printf '%s\n' '{"requestId":"req-1","executor":"exec-uuid","error":"▶ create executor beam\n$ tsh --proxy example beams exec exec-uuid npm ci\nexecutor setup failed"}'
      echo 'error: executor setup failed' >&2
      exit 1
    fi
    echo '{"requestId":"req-1","executor":"exec-uuid"}' ;;
  *"'oncall' 'run'"*)
    if [ -e ` + dir + `/fail-run ]; then
      rm ` + dir + `/fail-run
      printf 'phase=IN_PROGRESS\nwaiting for approval: req-1 is PENDING, needs 1 approval\n'
      echo 'error: stopped waiting for approval of request req-1 after 15 minutes (PENDING, needs 1 approval). After a reviewer approves it, run npm run oncall -- run req-1 again.' >&2
      exit 1
    fi
    if [ -e ` + dir + `/fail-midrun ]; then
      rm ` + dir + `/fail-midrun
      printf 'step 1 of 2: kubectl set resources: ok\n    error: deployments.apps "web" not found\n'
      echo 'error: native executor response unavailable: ssh: unexpected EOF' >&2
      exit 1
    fi
    printf 'waiting for approval: req-1 is PENDING, needs 1 approval\nchange request req-1: COMPLETE\n' ;;
  *"'oncall' 'teardown'"*)
    if [ -e ` + dir + `/fail-teardown ]; then rm ` + dir + `/fail-teardown; echo 'error: executor unreachable' >&2; exit 1; fi
    printf 'executor log saved: /x/req-1.exec.log\nexecution summary: /x/req-1.summary.md\n# Change request req-1: execution summary <!here>\n\n- final phase: COMPLETE\nexecution journal saved: /x/req-1.exec-state.json\ntorn down req-1\n' ;;
  *) exit 3 ;;
  esac ;;
*) exit 3 ;;
esac
`
	require.NoError(t, os.WriteFile(tshPath, []byte(script), 0o700))
	return tshPath, logPath, dir
}

func sreRunner(t *testing.T, tshPath string, parent func() string) (BeamsCommandRunner, *[]string) {
	var parents []string
	runner := BeamsCommandRunner{
		Config: BeamsConfig{
			TSHPath:        tshPath,
			Proxy:          "example.teleport.sh:443",
			PluginIdentity: "/plugin-identity",
			ProfilesDir:    t.TempDir(),
			Users:          map[string]string{"UALICE": "alice@example.com", "UBOB": "bob@example.com"},
			SRE: SREConfig{
				Phase: "slack-sre",
				Roles: "beam-user,oncall-reader",
				Env:   map[string]string{"CR_MODEL": "claude-sonnet", "CR_APPROVAL_ROLE": "oncall-writer"},
			},
		},
		MintIdentity: fakeMint,
		ThreadParent: func(_ context.Context, channel, threadTS string) (string, error) {
			parents = append(parents, channel+"-"+threadTS)
			return parent(), nil
		},
	}
	for _, user := range []string{"UALICE", "UBOB"} {
		require.NoError(t, os.MkdirAll(filepath.Join(runner.Config.ProfilesDir, "T1", user), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(runner.Config.ProfilesDir, "T1", user, "delegation-session"), []byte(testSessionID), 0o600))
	}
	return runner, &parents
}

func TestSREThreadCommands(t *testing.T) {
	tshPath, logPath, dir := writeFakeOncallTSH(t)
	runner, parents := sreRunner(t, tshPath, func() string { return "[FIRING:1] KubePodCrashLooping\nFingerprint: 1A2B3C4D5E6F7A8B" })
	var progress []string
	ctx := withProgress(t.Context(), func(text string) { progress = append(progress, text) })
	thread := "C1-1700000000.000100"
	threadPath := filepath.Join(runner.Config.ProfilesDir, "T1", "UALICE", "threads", thread)
	ask := func(text string) string {
		t.Helper()
		reply, err := runner.Ask(ctx, "T1", "UALICE", thread, text)
		require.NoError(t, err, text)
		return reply
	}

	require.Equal(t, "There's no investigation in this thread yet. Start one with `investigate`.", ask("submit"))

	reply := ask("investigate")
	require.Equal(t, []string{thread}, *parents, "the fingerprint comes from the thread's first message")
	require.Equal(t, "web is out of memory. &lt;!channel&gt; &lt;@UBOB&gt; &lt;https://evil.example|logs&gt; &amp; more\n```summary: raise the memory limit\nsteps:\n  - run: kubectl set resources```\nSay `submit` to file it for approval, or `done` to drop it.", reply)
	require.False(t, runner.FollowsThread("T1", "UALICE", thread), "talk in the alert thread stays between people")
	require.Contains(t, ask("investigate"), "already has an investigation")

	// Someone else's commands here would run in their own beam.
	bobSays := func(text string) string {
		reply, err := runner.Ask(ctx, "T1", "UBOB", thread, text)
		require.NoError(t, err)
		return reply
	}
	require.Equal(t, "<@UALICE> already has an investigation in this thread. It runs in their beam, so only they can `submit`, `run` or `done` it.", bobSays("investigate"))
	require.Equal(t, bobSays("investigate"), bobSays("run"))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-submit"), nil, 0o600))
	_, err := runner.Ask(ctx, "T1", "UALICE", thread, "submit")
	require.ErrorContains(t, err, "oncall-writer is not requestable")
	require.Equal(t, "Filed change request `req-1` for approval. Once a reviewer approves it, say `run`.", ask("submit"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-run"), nil, 0o600))
	require.Equal(t, "Change request `req-1` didn't finish: stopped waiting for approval of request req-1 after 15 minutes (PENDING, needs 1 approval).\n\nSay `run` after a reviewer approves it.", ask("run"))
	// Any other failure keeps the output, so the steps that ran stay visible.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-midrun"), nil, 0o600))
	_, err = runner.Ask(ctx, "T1", "UALICE", thread, "run")
	require.ErrorContains(t, err, "step 1 of 2: kubectl set resources: ok")
	require.ErrorContains(t, err, "ssh: unexpected EOF")
	require.NotContains(t, err.Error(), "after a reviewer approves it")
	require.Equal(t, "```waiting for approval: req-1 is PENDING, needs 1 approval\nchange request req-1: COMPLETE```\n\nSay `done` to clean up.", ask("run"))

	// A failed teardown keeps everything, so done can be said again.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-teardown"), nil, 0o600))
	_, err = runner.Ask(ctx, "T1", "UALICE", thread, "done")
	require.ErrorContains(t, err, "executor unreachable")
	st, err := readSREState(threadPath + ".sre")
	require.NoError(t, err)
	require.Equal(t, sreState{Beam: "sre-beam", Fingerprint: "1a2b3c4d5e6f7a8b", Outcome: "drafted", Investigator: "inv-uuid", Draft: "/home/beams/cr.yaml", RequestID: "req-1", Executor: "exec-uuid"}, st)

	// The step summary is posted as soon as teardown prints it, even when
	// deleting a beam fails next.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-rm"), nil, 0o600))
	progress = nil
	_, err = runner.Ask(ctx, "T1", "UALICE", thread, "done")
	require.ErrorContains(t, err, "proxy unavailable")
	require.Equal(t, []string{"executor log saved: /x/req-1.exec.log\nexecution summary: /x/req-1.summary.md\n# Change request req-1: execution summary &lt;!here&gt;\n\n- final phase: COMPLETE\nexecution journal saved: /x/req-1.exec-state.json\ntorn down req-1"}, progress)

	// The next done skips the finished teardown. It also deletes a beam the
	// thread's beam started that the bot never heard of, but not the
	// executor, which teardown removes.
	require.Equal(t, "Deleted the investigation's beam `inv` and the investigation's beam `lost` and this thread's beam `sre-beam`.", ask("done"))
	_, err = os.Stat(threadPath + ".sre")
	require.True(t, os.IsNotExist(err))

	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.NotContains(t, string(calls), "--identity=/plugin-identity", "every command runs as the user")
	for _, call := range []string{
		"beams add --no-console --format=json --phase=slack-sre --roles=beam-user,oncall-reader",
		"beams exec sre-beam 'env' 'CR_APPROVAL_ROLE=oncall-writer' 'CR_MODEL=claude-sonnet' 'oncall' 'investigate' '--fingerprint' '1a2b3c4d5e6f7a8b' '--json' < /dev/null",
		"'oncall' 'submit' '/home/beams/cr.yaml' '--parent' 'inv-uuid' '--json' < /dev/null",
		"'oncall' 'run' 'req-1' < /dev/null",
		"'oncall' 'teardown' 'req-1' < /dev/null",
		"beams rm inv-uuid\n",
		"beams rm lost-uuid\n",
		"beams rm sre-beam\n",
	} {
		require.Contains(t, string(calls), call)
	}
	require.Equal(t, 2, strings.Count(string(calls), "'oncall' 'teardown'"), "teardown runs again only after it failed")
	require.NotContains(t, string(calls), "beams rm exec-uuid")
}

func TestSREFingerprintChoice(t *testing.T) {
	tshPath, logPath, dir := writeFakeOncallTSH(t)
	parent := "Fingerprint: 1a2b3c4d5e6f7a8b\nFingerprint: 0f0f0f0f0f0f0f0f"
	runner, parents := sreRunner(t, tshPath, func() string { return parent })
	ctx := t.Context()
	ask := func(thread, text string) string {
		t.Helper()
		reply, err := runner.Ask(ctx, "T1", "UALICE", thread, text)
		require.NoError(t, err, text)
		return reply
	}

	require.Equal(t, "This message has 2 alerts: `0f0f0f0f0f0f0f0f`, `1a2b3c4d5e6f7a8b`. Say which one to look at: `investigate <fingerprint>`.", ask("C1-1.1", "investigate"))
	parent = "Something broke"
	require.Contains(t, ask("C1-1.1", "investigate"), "I couldn't find an alert fingerprint")
	calls, _ := os.ReadFile(logPath)
	require.NotContains(t, string(calls), "beams add", "no beam until there's one alert to look at")

	// A named fingerprint needs no alert, and a failed run keeps its
	// investigator beam for done.
	*parents = nil
	reply := ask("C1-2.2", "investigate ffffffffffffffff")
	require.Empty(t, *parents)
	require.Equal(t, "The investigation of alert `ffffffffffffffff` failed: the agent gave up\n\nSay `done` to clean up, then `investigate` to try again.", reply)
	st, err := readSREState(filepath.Join(runner.Config.ProfilesDir, "T1", "UALICE", "threads", "C1-2.2.sre"))
	require.NoError(t, err)
	require.Equal(t, "inv-uuid", st.Investigator)

	// With no beam left behind, the next investigate can start right away.
	reply = ask("C1-3.3", "investigate eeeeeeeeeeeeeeee")
	require.Equal(t, "The investigation of alert `eeeeeeeeeeeeeeee` failed: no firing alert with fingerprint eeeeeeeeeeeeeeee\n\nSay `investigate` to try again.", reply)
	require.NotContains(t, ask("C1-3.3", "investigate 0123456789abcdef"), "already has an investigation")

	// Without a result the investigation may still be running, so it isn't
	// started twice.
	_, err = runner.Ask(ctx, "T1", "UALICE", "C1-4.4", "investigate dddddddddddddddd")
	require.ErrorContains(t, err, "connection lost")
	require.Contains(t, ask("C1-4.4", "investigate dddddddddddddddd"), "already has an investigation")

	// The agent's own last line isn't a result, and its text can't ping.
	_, err = runner.Ask(ctx, "T1", "UALICE", "C1-5.5", "investigate cccccccccccccccc")
	require.ErrorContains(t, err, "connection lost")
	require.ErrorContains(t, err, "&lt;!channel&gt;")
	require.NotContains(t, err.Error(), "<!channel>")

	// A thread whose beam couldn't be created isn't claimed.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-add"), nil, 0o600))
	_, err = runner.Ask(ctx, "T1", "UALICE", "C1-6.6", "investigate 0123456789abcdef")
	require.ErrorContains(t, err, "no capacity")
	_, err = os.Stat(filepath.Join(runner.Config.ProfilesDir, "T1", "UALICE", "threads", "C1-6.6.sre"))
	require.True(t, os.IsNotExist(err))
	require.NotContains(t, ask("C1-6.6", "investigate 0123456789abcdef"), "already has an investigation")
}

// TestSREOneInvestigationPerThread starts two people's investigate at once in
// one thread. Only one starts.
func TestSREOneInvestigationPerThread(t *testing.T) {
	tshPath, logPath, _ := writeFakeOncallTSH(t)
	runner, _ := sreRunner(t, tshPath, nil)
	var both sync.WaitGroup
	both.Add(2)
	runner.ThreadParent = func(context.Context, string, string) (string, error) {
		// Both are past the first check for someone else's investigation.
		both.Done()
		both.Wait()
		return "Fingerprint: 1a2b3c4d5e6f7a8b", nil
	}
	replies := make(chan string, 2)
	for _, user := range []string{"UALICE", "UBOB"} {
		go func() {
			reply, err := runner.Ask(t.Context(), "T1", user, "C1-1.1", "investigate")
			if err != nil {
				reply = "error: " + err.Error()
			}
			replies <- reply
		}()
	}
	got := []string{<-replies, <-replies}
	slices.Sort(got)
	require.Regexp(t, "^<@U(ALICE|BOB)> already has an investigation in this thread", got[0])
	require.True(t, strings.HasPrefix(got[1], "web is out of memory."), got[1])
	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(calls), "beams add"))
}

// TestSREDoneWithBeamsGone runs done after beams were deleted by hand or
// expired.
func TestSREDoneWithBeamsGone(t *testing.T) {
	tshPath, logPath, dir := writeFakeOncallTSH(t)
	runner, _ := sreRunner(t, tshPath, nil)
	threads := filepath.Join(runner.Config.ProfilesDir, "T1", "UALICE", "threads")
	require.NoError(t, os.MkdirAll(threads, 0o700))
	filed := sreState{Beam: "sre-beam", Fingerprint: "1a2b3c4d5e6f7a8b", Outcome: "drafted", Investigator: "inv-uuid", Draft: "/home/beams/cr.yaml", RequestID: "req-1", Executor: "exec-uuid"}
	done := func(thread string, st sreState, beams string) string {
		t.Helper()
		require.NoError(t, writeSREState(filepath.Join(threads, thread+".sre"), st))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "ls"), []byte(beams), 0o600))
		reply, err := runner.Ask(t.Context(), "T1", "UALICE", thread, "done")
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(threads, thread+".sre"))
		require.True(t, os.IsNotExist(err), "the thread is clean")
		return reply
	}

	// The thread's beam expired first, so the bot deletes the executor itself.
	require.Equal(t, "This thread's beam is gone, so the log of change request `req-1` couldn't be saved.\n\nDeleted the beam that ran change request `req-1` and the investigation's beam `inv`.",
		done("C1-1.1", filed, `[{"id":"inv","uuid":"inv-uuid"},{"id":"exec","uuid":"exec-uuid"}]`))
	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(calls), "beams rm exec-uuid\n")
	require.NotContains(t, string(calls), "beams rm sre-beam\n", "the thread's beam is already gone")

	// With the thread's beam up, teardown runs even when the person's list
	// doesn't show the executor. A beam that's already gone counts as deleted.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gone-rm"), nil, 0o600))
	require.Equal(t, "Deleted the investigation's beam `inv` and this thread's beam `sre-beam`.",
		done("C1-2.2", filed, `[{"id":"sre-beam","uuid":"beam-uuid"},{"id":"inv","uuid":"inv-uuid"}]`))

	// The bot stopped while it created the thread's beam.
	require.Equal(t, "Nothing left to clean up.", done("C1-3.3", sreState{Fingerprint: "1a2b3c4d5e6f7a8b"}, `[]`))

	calls, err = os.ReadFile(logPath)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(calls), "'oncall' 'teardown'"), "only while the thread's beam is up")
}

// TestSRESubmitFiledThenFailed covers a submit that files the request and
// then fails to set up the beam that runs it.
func TestSRESubmitFiledThenFailed(t *testing.T) {
	tshPath, logPath, dir := writeFakeOncallTSH(t)
	runner, _ := sreRunner(t, tshPath, nil)
	statePath := filepath.Join(runner.Config.ProfilesDir, "T1", "UALICE", "threads", "C1-1.1.sre")
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	require.NoError(t, writeSREState(statePath, sreState{Beam: "sre-beam", Fingerprint: "1a2b3c4d5e6f7a8b", Outcome: "drafted", Investigator: "inv-uuid", Draft: "/home/beams/cr.yaml"}))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-setup"), nil, 0o600))
	ask := func(text string) string {
		t.Helper()
		reply, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1.1", text)
		require.NoError(t, err)
		return reply
	}

	require.Equal(t, "Filed change request `req-1`, but setting up the beam that runs it failed: executor setup failed\n\nSay `done` to clean up.", ask("submit"))
	st, err := readSREState(statePath)
	require.NoError(t, err)
	require.Equal(t, "req-1", st.RequestID)
	require.Equal(t, "exec-uuid", st.Executor)
	require.Equal(t, "Change request `req-1` is already filed. Once a reviewer approves it, say `run`, or say `done` to drop it.", ask("submit"))
	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(calls), "'oncall' 'submit'"), "no second request")
}

func TestSREOff(t *testing.T) {
	tshPath, _ := writeFakeTSH(t)
	runner, parents := sreRunner(t, tshPath, func() string { return "Fingerprint: 1a2b3c4d5e6f7a8b" })
	runner.Config.SRE = SREConfig{}
	reply, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1.1", "investigate")
	require.NoError(t, err)
	require.Contains(t, reply, "Built the page.", "the request goes to the coding agent as before")
	require.Empty(t, *parents)
}
