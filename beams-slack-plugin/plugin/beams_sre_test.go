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
	"strings"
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
// beam, eeeeeeeeeeeeeeee isn't firing, and dddddddddddddddd loses the
// connection before any result. A fail-submit, fail-teardown or fail-rm file
// in dir fails the next such command.
func writeFakeOncallTSH(t *testing.T) (tshPath, logPath, dir string) {
	dir = t.TempDir()
	logPath = filepath.Join(dir, "calls")
	tshPath = filepath.Join(dir, "tsh")
	script := `#!/bin/sh
echo "$@" >> ` + logPath + `
case "$3 $4" in
"beams ls") echo '[{"id":"sre-beam","uuid":"beam-uuid","owner":"alice@example.com"},{"id":"inv","uuid":"inv-uuid","owner":"bot-beam-beam-uuid"},{"id":"lost","uuid":"lost-uuid","owner":"bot-beam-beam-uuid"},{"id":"exec","uuid":"exec-uuid","owner":"bot-beam-inv-uuid"}]' ;;
"beams add") echo '{"id":"sre-beam"}' ;;
"beams rm")
  if [ -e ` + dir + `/fail-rm ]; then rm ` + dir + `/fail-rm; echo 'ERROR: proxy unavailable' >&2; exit 1; fi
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
  *"'eeeeeeeeeeeeeeee'"*)
    echo '{"outcome":"failed","summary":null,"draft":null,"conclusion":null,"investigator":null,"error":"no firing alert with fingerprint eeeeeeeeeeeeeeee"}'
    echo 'error: no firing alert with fingerprint eeeeeeeeeeeeeeee' >&2
    exit 1 ;;
  *"'oncall' 'investigate'"*)
    echo 'starting investigator beam'
    echo '{"outcome":"drafted","summary":"web is out of memory.","draft":"/home/beams/cr.yaml","conclusion":null,"investigator":"inv-uuid","error":null}' ;;
  *"'cat' '/home/beams/cr.yaml'"*) printf 'summary: raise the memory limit\nsteps:\n  - run: kubectl set resources\n' ;;
  *"'oncall' 'submit'"*)
    if [ -e ` + dir + `/fail-submit ]; then rm ` + dir + `/fail-submit; echo 'error: oncall-writer is not requestable' >&2; exit 1; fi
    echo '{"requestId":"req-1","executor":"exec-uuid"}' ;;
  *"'oncall' 'run'"*) printf 'waiting for approval: req-1 is PENDING, needs 1 approval\nchange request req-1: COMPLETE\n' ;;
  *"'oncall' 'teardown'"*)
    if [ -e ` + dir + `/fail-teardown ]; then rm ` + dir + `/fail-teardown; echo 'error: executor unreachable' >&2; exit 1; fi
    printf 'executor log saved: /x/req-1.exec.log\nexecution summary: /x/req-1.summary.md\n# Change request req-1: execution summary\n\n- final phase: COMPLETE\nexecution journal saved: /x/req-1.exec-state.json\ntorn down req-1\n' ;;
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
	require.Equal(t, "web is out of memory.\n```summary: raise the memory limit\nsteps:\n  - run: kubectl set resources```\nSay `submit` to file it for approval, or `done` to drop it.", reply)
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
	require.Equal(t, "```waiting for approval: req-1 is PENDING, needs 1 approval\nchange request req-1: COMPLETE```\n\nSay `done` to clean up.", ask("run"))

	// A failed teardown keeps everything, so done can be said again.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-teardown"), nil, 0o600))
	_, err = runner.Ask(ctx, "T1", "UALICE", thread, "done")
	require.ErrorContains(t, err, "executor unreachable")
	st, err := readSREState(threadPath + ".sre")
	require.NoError(t, err)
	require.Equal(t, sreState{Beam: "sre-beam", Fingerprint: "1a2b3c4d5e6f7a8b", Outcome: "drafted", Investigator: "inv-uuid", Draft: "/home/beams/cr.yaml", RequestID: "req-1"}, st)

	// The step summary is posted as soon as teardown prints it, even when
	// deleting a beam fails next.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail-rm"), nil, 0o600))
	progress = nil
	_, err = runner.Ask(ctx, "T1", "UALICE", thread, "done")
	require.ErrorContains(t, err, "proxy unavailable")
	require.Equal(t, []string{"executor log saved: /x/req-1.exec.log\nexecution summary: /x/req-1.summary.md\n# Change request req-1: execution summary\n\n- final phase: COMPLETE\nexecution journal saved: /x/req-1.exec-state.json\ntorn down req-1"}, progress)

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
	tshPath, logPath, _ := writeFakeOncallTSH(t)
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
	require.Contains(t, ask("C1-1.1", "investigate it"), "That isn't an alert fingerprint")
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
