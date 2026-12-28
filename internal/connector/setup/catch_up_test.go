//go:build unix

package setup

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheCatchUpRoundTripsAndTheDefaultIsNotWritten(t *testing.T) {
	assert.Equal(t, CatchUp(4*time.Hour), validFile(t).CatchingUp(), "a file from before the key catches up too")
	for _, tc := range []struct{ typed, key string }{
		{"24h", `"24h"`}, {"90m", `"1h30m"`}, {"30m", `"30m"`}, {"0", `"0"`}, {"45s", `"45s"`}, {"168h", `"168h"`},
		{"4h", ""}, {"240m", ""},
	} {
		t.Run(tc.typed, func(t *testing.T) {
			window, err := ParseCatchUp(tc.typed)
			require.NoError(t, err)
			path, err := Path(configDir(t), "agent")
			require.NoError(t, err)
			f, err := Apply(validFile(t), Changes{CatchUp: &window})
			require.NoError(t, err)
			require.NoError(t, save(path, f))

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var raw map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &raw))
			assert.Equal(t, tc.key, string(raw["catch_up"]))

			loaded, err := Load(path)
			require.NoError(t, err)
			assert.Equal(t, window, loaded.CatchingUp())

			kept, err := Apply(loaded, Changes{})
			require.NoError(t, err)
			assert.Equal(t, window, kept.CatchingUp(), "a setup that doesn't name it keeps it")
		})
	}
}

func TestSettingTheDefaultCatchUpAgainRemovesTheKey(t *testing.T) {
	day, def := CatchUp(24*time.Hour), CatchUp(DefaultCatchUp)
	f, err := Apply(validFile(t), Changes{CatchUp: &day})
	require.NoError(t, err)
	f, err = Apply(f, Changes{CatchUp: &def})
	require.NoError(t, err)
	assert.Nil(t, f.CatchUp)
}

func TestACatchUpNoStartCouldUseIsRefused(t *testing.T) {
	for _, typed := range []string{"", "4", "overnight", "1d", "-1h", "169h"} {
		_, err := ParseCatchUp(typed)
		assert.Error(t, err, typed)
	}
	for _, value := range []string{`"-1h"`, `"200h"`, `"soon"`, `4`} {
		var c CatchUp
		assert.Error(t, json.Unmarshal([]byte(value), &c), value)
	}
}
