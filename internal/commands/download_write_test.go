package commands

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/richtext"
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

func TestOverwriteReplacesASymlinkInsteadOfFollowingIt(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("mine"), 0o600))
	path := filepath.Join(dir, "a.txt")
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}

	_, _, _, err := writeDownloadToFile(downloadOf("a.txt", strings.NewReader("new")), dir, "", true)
	require.NoError(t, err)
	got, _ := os.ReadFile(target)
	assert.Equal(t, "mine", string(got))
	got, _ = os.ReadFile(path)
	assert.Equal(t, "new", string(got))
}

func TestOverwriteKeepsAFilePrivateButNotExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	require.NoError(t, os.WriteFile(path, []byte("mine"), 0o700))

	_, _, _, err := writeDownloadToFile(downloadOf("a.txt", strings.NewReader("new")), dir, "", true)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestFailedDownloadLeavesNothingBehind(t *testing.T) {
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("cut off")))
	}
	for _, overwrite := range []bool{false, true} {
		dir := t.TempDir()
		_, _, _, err := writeDownloadToFile(downloadOf("a.txt", broken()), dir, "", overwrite)
		require.ErrorContains(t, err, "cut off")
		left, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, left)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	require.NoError(t, os.WriteFile(path, []byte("mine"), 0o600))
	_, _, _, err := writeDownloadToFile(downloadOf("a.txt", broken()), dir, "", true)
	require.Error(t, err)
	got, _ := os.ReadFile(path)
	assert.Equal(t, "mine", string(got), "a failed overwrite keeps the old file")
}

// replacingReader puts another file at path, then fails.
type replacingReader struct{ path string }

func (r replacingReader) Read([]byte) (int, error) {
	other := r.path + ".other"
	if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
		return 0, err
	}
	if err := os.Rename(other, r.path); err != nil {
		return 0, err
	}
	return 0, errors.New("cut off")
}

func TestFailedDownloadKeepsAFileThatReplacedIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file can't be replaced")
	}
	path := filepath.Join(t.TempDir(), "a.txt")
	_, err := saveDownload(path, replacingReader{path}, false)
	require.ErrorContains(t, err, "cut off")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "other", string(got))
}

// takeNameTransport answers a download only after something else has taken the
// name the download was going to use.
type takeNameTransport struct{ path string }

func (tr takeNameTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := os.WriteFile(tr.path, []byte("other"), 0o600); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("body")), Request: req}, nil
}

func TestAttachmentDownloadPicksAnotherNameWhenItsIsTaken(t *testing.T) {
	dir := t.TempDir()
	taken := filepath.Join(dir, "a.txt")
	app := showTestApp(t, takeNameTransport{path: taken})
	atts := []richtext.ParsedAttachment{{Href: "https://storage.3.basecamp.com/123/blobs/abc/download/a.txt", Filename: "a.txt"}}

	results := downloadParsedAttachments(context.Background(), app, atts, dir, nil)

	require.Len(t, results, 1)
	require.Equal(t, "downloaded", results[0].Status, results[0].Error)
	assert.Equal(t, "a-1.txt", results[0].Filename)
	got, _ := os.ReadFile(taken)
	assert.Equal(t, "other", string(got))
	got, _ = os.ReadFile(filepath.Join(dir, "a-1.txt"))
	assert.Equal(t, "body", string(got))
}
