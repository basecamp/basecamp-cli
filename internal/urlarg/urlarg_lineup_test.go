package urlarg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractLineupMarkerID(t *testing.T) {
	for _, in := range []string{
		"789",
		"https://3.basecamp.com/0000123/my/lineup/markers/789",
		"https://3.basecamp.com/0000123/lineup/markers/789",
		"https://3.basecamp.com/0000123/lineup/markers/789/edit",
		"https://3.basecampapi.com/0000123/lineup/markers/789.json",
	} {
		id, err := ExtractLineupMarkerID(in)
		require.NoError(t, err, in)
		assert.Equal(t, "789", id, in)
	}
}

func TestExtractLineupMarkerIDRefusesWhatTheResolverRefuses(t *testing.T) {
	for _, in := range []string{
		"https://evil.example.com/0000123/lineup/markers/789",
		"https://3.basecamp.com/123/lineup/markers/789",
		"https://3.basecamp.com/0000123/lineup/markers",
		"https:///0000123/lineup/markers/789",
		"https://user@evil.example.com/0000123/lineup/markers/789",
	} {
		_, err := ExtractLineupMarkerID(in)
		assert.Error(t, err, in)
	}
}
