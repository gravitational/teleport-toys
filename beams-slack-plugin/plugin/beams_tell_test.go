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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

var testPeople = []SlackPerson{
	{ID: "UPRIYA", Name: "priya.r", RealName: "Priya Raman", DisplayName: "Priya"},
	{ID: "UBOB", Name: "bob", RealName: "Bob Smith"},
	{ID: "UANNE", Name: "anne", RealName: "Anne Lee"},
}

func TestMatchPeople(t *testing.T) {
	ids := func(people []SlackPerson) []string {
		var out []string
		for _, p := range people {
			out = append(out, p.ID)
		}
		return out
	}
	require.Equal(t, []string{"UPRIYA"}, ids(matchPeople(testPeople, "Priya")))
	require.Equal(t, []string{"UPRIYA"}, ids(matchPeople(testPeople, "@priya.r")))
	require.Equal(t, []string{"UPRIYA"}, ids(matchPeople(testPeople, "raman")))
	require.Equal(t, []string{"UBOB"}, ids(matchPeople(testPeople, "bob smith")))
	require.Equal(t, []string{"UPRIYA"}, ids(matchPeople(testPeople, "priya r")))
	require.Empty(t, matchPeople(testPeople, "ann"))
	require.Empty(t, matchPeople(testPeople, "carol"))
	require.Len(t, matchPeople(append(testPeople, SlackPerson{ID: "UPRIYA2", RealName: "Priya Smith"}), "priya"), 2)
}

func TestParseTell(t *testing.T) {
	who, message, ok := parseTell("tell Priya :: The website is down. We're on it.")
	require.True(t, ok)
	require.Equal(t, "Priya", who)
	require.Equal(t, "The website is down. We're on it.", message)
	_, _, ok = parseTell("tell Priya the website is down")
	require.False(t, ok)
	_, _, ok = parseTell("publish")
	require.False(t, ok)
}

type fakeSlack struct {
	mu    sync.Mutex
	posts []string
}

func (f *fakeSlack) find(_ context.Context, query string) ([]SlackPerson, error) {
	if id := mentionID.FindStringSubmatch(query); id != nil {
		for _, p := range testPeople {
			if p.ID == id[1] {
				return []SlackPerson{p}, nil
			}
		}
	}
	return matchPeople(testPeople, query), nil
}

func (f *fakeSlack) post(_ context.Context, channel, threadTS, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, channel+" "+threadTS+" "+text)
	return nil
}

func tellRunner(t *testing.T, reply string) (BeamsCommandRunner, *fakeSlack, string) {
	tshPath, logPath := writeFakeTSH(t)
	slack := &fakeSlack{}
	runner := BeamsCommandRunner{
		Config: BeamsConfig{
			TSHPath:     tshPath,
			ProfilesDir: t.TempDir(),
			BotName:     "teleport-beams-bot",
			Users:       map[string]string{"UALICE": "alice@example.com"},
		},
		MintIdentity: fakeMint,
		Chat: func(context.Context, beamsSession, string, []chatMessage) (string, error) {
			return reply, nil
		},
		FindPeople: slack.find,
		Post:       slack.post,
	}
	waitForBackground(t, &runner)
	_, err := runner.Run(t.Context(), "T1", "UALICE", "connect "+testSessionID)
	require.NoError(t, err)
	return runner, slack, logPath
}

func TestBotTellsSomeoneInThread(t *testing.T) {
	runner, slack, _ := tellRunner(t, "BEAMS_BOT_ACTION: tell Priya :: The production website is down. We're on it.\nI'll let Priya know.")
	out, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1700000000.007000", "tell Priya the website is down")
	require.NoError(t, err)
	require.Equal(t, "I'll let Priya know.", out)
	require.Equal(t, []string{"C1 1700000000.007000 <@UPRIYA> message from <@UALICE>: The production website is down. We're on it."}, slack.posts)
}

func TestBotTellsSomeoneByDirectMessage(t *testing.T) {
	runner, slack, _ := tellRunner(t, "BEAMS_BOT_ACTION: tell <@UPRIYA> :: The website is down. We're on it.\nOn it.")
	out, err := runner.Ask(t.Context(), "T1", "UALICE", "D1-1700000000.008000", "tell <@UPRIYA> the website is down")
	require.NoError(t, err)
	require.Equal(t, "On it.\n\nSent Priya Raman a direct message.", out)
	require.Equal(t, []string{"UPRIYA  Message from <@UALICE>: The website is down. We're on it."}, slack.posts)
}

func TestBotTellNeedsOnePerson(t *testing.T) {
	runner, slack, _ := tellRunner(t, "BEAMS_BOT_ACTION: tell An :: hi\nBEAMS_BOT_ACTION: tell carol :: hi\nSure.")
	testPeople = append(testPeople, SlackPerson{ID: "UAN2", RealName: "An Two"}, SlackPerson{ID: "UAN3", RealName: "An Three"})
	t.Cleanup(func() { testPeople = testPeople[:3] })
	out, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1700000000.009000", "tell An and carol hi")
	require.NoError(t, err)
	require.Contains(t, out, "More than one person matches An (An Two, An Three)")
	require.Contains(t, out, "I couldn't find anyone in Slack called carol")
	require.Empty(t, slack.posts)
}

func TestBotWaitsToTellWhenHandingOff(t *testing.T) {
	runner, slack, logPath := tellRunner(t, "BEAMS_BOT_ACTION: tell Priya :: The production website is down. We're on it.\nHANDOFF")
	_, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1700000000.010000", "tell Priya the website is down and write a script to test it")
	require.NoError(t, err)
	require.Empty(t, slack.posts, "nobody is messaged before the plan is approved")

	// The coding agent gets the whole request, so it can send the message after approval.
	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(calls), "'--permission-mode' 'plan'")
	require.Contains(t, string(calls), "Request: tell Priya the website is down and write a script to test it")

	// The same person is not messaged twice in one request.
	s, err := runner.newSession(t.Context(), "T1", "UALICE")
	require.NoError(t, err)
	told := map[string]string{}
	require.Empty(t, s.tell(t.Context(), "C1", "1.2", "tell Priya :: once", told))
	require.Empty(t, s.tell(t.Context(), "C1", "1.2", "tell priya.r :: twice", told))
	require.Len(t, slack.posts, 1)
	require.True(t, strings.HasSuffix(slack.posts[0], "once"))
}

func TestBotHandsOffAfterASentence(t *testing.T) {
	runner, slack, logPath := tellRunner(t, "BEAMS_BOT_ACTION: tell Priya :: The website is down. We're on it.\nGot it, I've let Priya know. Now let's write that script.\n\nHANDOFF")
	out, err := runner.Ask(t.Context(), "T1", "UALICE", "C1-1700000000.011000", "tell Priya the website is down and set up a monitor")
	require.NoError(t, err)
	require.NotContains(t, out, "HANDOFF")
	require.Empty(t, slack.posts)
	calls, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(calls), "beams exec mine 'claude'")
}

// A plan run that only messages someone, with no approve line, still waits
// for a yes, and the message goes out after it.
func TestBotTellWaitsForYes(t *testing.T) {
	runner, slack, _ := tellRunner(t, "BEAMS_BOT_ACTION: tell Priya :: The site is down. We are on it.\nHANDOFF")
	runner.Config.TSHPath = filepath.Join(t.TempDir(), "tsh")
	script := `#!/bin/sh
case "$3 $4" in
"beams ls") echo '[{"id":"mine","owner":"alice@example.com"}]' ;;
"beams exec")
  case "$6" in
  *"'plan'"*) printf 'The site returns HTTP 503.\nBEAMS_BOT_ACTION: tell Priya :: The site is down. We are on it.\n' ;;
  *) printf 'Told Priya.\nBEAMS_BOT_ACTION: tell Priya :: The site is down. We are on it.\n' ;;
  esac ;;
*) echo ok ;;
esac
`
	require.NoError(t, os.WriteFile(runner.Config.TSHPath, []byte(script), 0o700))
	thread := "C1-1700000000.012000"

	out, err := runner.Ask(t.Context(), "T1", "UALICE", thread, "check the site and tell Priya if it is down")
	require.NoError(t, err)
	require.Equal(t, "The site returns HTTP 503.\n\nReply *yes* to go ahead, or tell me what to change.", out)
	require.Empty(t, slack.posts)

	_, err = runner.Ask(t.Context(), "T1", "UALICE", thread, "yes")
	require.NoError(t, err)
	require.Equal(t, []string{"C1 1700000000.012000 <@UPRIYA> message from <@UALICE>: The site is down. We are on it."}, slack.posts)
}
