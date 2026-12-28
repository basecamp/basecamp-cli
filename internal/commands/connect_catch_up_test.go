//go:build unix

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector/setup"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// --catch-up sets how far back a start picks up what it missed, a later setup
// keeps it, and show says what is in force, the default included.
func TestConnectSetupSetsTheCatchUp(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)

	inForce := func(t *testing.T, says string) time.Duration {
		t.Helper()
		var styled, raw bytes.Buffer
		for buf, format := range map[*bytes.Buffer]output.Format{&styled: output.FormatStyled, &raw: output.FormatJSON} {
			app := newConnectSetupApp(t, s, "agent")
			app.Output = output.New(output.Options{Format: format, Writer: buf})
			out, err := runConnectShowCmd(t, app)
			require.NoError(t, err, out)
		}
		assert.Contains(t, styled.String(), says)
		var envelope struct {
			Data struct {
				CatchUp setup.CatchUp `json:"catch_up"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(raw.Bytes(), &envelope), raw.String())
		return time.Duration(envelope.Data.CatchUp)
	}
	assert.Equal(t, 4*time.Hour, inForce(t, "up to 4h before it starts"))

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--catch-up", "24h")
	require.NoError(t, err, out)
	assert.Equal(t, 24*time.Hour, inForce(t, "up to 24h before it starts"))

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), serveArg())
	require.NoError(t, err, out)
	assert.Equal(t, 24*time.Hour, inForce(t, "up to 24h before it starts"), "kept by a setup that doesn't name it")

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--catch-up", "0")
	require.NoError(t, err, out)
	assert.Zero(t, inForce(t, "are not picked up"))
}

func TestConnectSetupRefusesABadCatchUp(t *testing.T) {
	for _, typed := range []string{"", "1d", "-1h", "200h"} {
		t.Run(typed, func(t *testing.T) {
			s := startConnectSetupServer(t)
			_, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg(), "--catch-up", typed)
			require.Error(t, err)
			assert.Equal(t, output.CodeUsage, usageError(t, err).Code)
			assert.Contains(t, err.Error(), "--catch-up")
			assertNotWritten(t, "agent")
		})
	}
}

// A person signed in where connect.json names an agent is told that, not that
// their identity isn't the 0 a flag nobody passed names.
func TestAPersonsLoginOnAnAgentsProfileIsCalledThat(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	file, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	storeConnectProfile(t, s, "agent", setupBotToken)

	checks := connectDoctorChecks(context.Background(), connectProfile{app: newConnectSetupApp(t, s, "agent"), name: "agent", file: file})
	var said string
	for _, c := range checks {
		if c.Status == setup.StatusFail {
			said += c.Name + ": " + c.Message + " " + c.Hint + "\n"
		}
	}
	assert.Contains(t, said, fmt.Sprintf("signed in as a person (person %d), not as the agent its connect.json names (person %d)", setupBotPerson, file.Agent.PersonID))
	assert.Contains(t, said, "basecamp auth agent connect -P agent")
	assert.NotContains(t, said, "expect-identity")
}
