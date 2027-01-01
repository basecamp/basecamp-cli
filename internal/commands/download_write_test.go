package commands

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

func downloadOf(name string, body io.Reader) *basecamp.DownloadResult {
	return &basecamp.DownloadResult{Filename: name, Body: io.NopCloser(body)}
}

func TestWriteDownloadToFileKeepsAnExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.pdf")
	require.NoError(t, os.WriteFile(path, []byte("mine"), 0o600))

	_, _, _, err := writeDownloadToFile(downloadOf("report.pdf", strings.NewReader("theirs")), dir, "", false)
	require.ErrorContains(t, err, "already exists")
	got, _ := os.ReadFile(path)
	assert.Equal(t, "mine", string(got))

	_, _, _, err = writeDownloadToFile(downloadOf("report.pdf", strings.NewReader("theirs")), dir, "", true)
	require.NoError(t, err)
	got, _ = os.ReadFile(path)
	assert.Equal(t, "theirs", string(got))
}

func TestDownloadsDontFollowADanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Symlink(target, filepath.Join(dir, "a.txt")); err != nil {
		t.Skip(err)
	}

	_, _, _, err := writeDownloadToFile(downloadOf("a.txt", strings.NewReader("x")), dir, "", false)
	require.Error(t, err)
	assert.Equal(t, "a-1.txt", uniqueFilename(dir, map[string]bool{}, "a.txt"))
	_, _, err = writeBodyToFile(strings.NewReader("x"), dir, "a.txt")
	require.Error(t, err)
	assert.NoFileExists(t, target)
}

func TestDownloadFilename(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf": "report.pdf", ".hidden": "_.hidden", "a/../.hidden": "_.hidden",
		"": "download", ".": "download", "..": "download", "/": "download",
	} {
		assert.Equal(t, want, downloadFilename(in), in)
	}
	assert.Equal(t, "_.hidden", uniqueFilename(t.TempDir(), map[string]bool{}, ".hidden"))
}

func TestFailedDownloadLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	broken := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("cut off")))
	_, _, _, err := writeDownloadToFile(downloadOf("a.txt", broken), dir, "", false)
	require.Error(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
}
