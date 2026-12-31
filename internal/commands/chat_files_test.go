package commands

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	stageFile = "POST /99999/attachments.json"
	postLine  = "POST /99999/chats/700/lines.json"
	postFile  = "POST /99999/chats/700/uploads.json"
)

// chatFiles writes a small file under each name and returns their paths.
func chatFiles(t *testing.T, names ...string) []string {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(paths[i], []byte(name), 0o600))
	}
	return paths
}

// newChatFilesFake is a chat, 700, that is also the Campfire of ping 500.
func newChatFilesFake() *pingsFake {
	f := newPingsFakeWithPeople()
	f.on("GET", "/99999/circles/500.json", 200, pingJSON(500, 700, "Jason Fried", false, pingPersonJSON(1001, "Jason Fried", "jason@example.com")))
	f.on("POST", "/99999/attachments.json", 201, `{"attachable_sgid":"sgid-picture"}`)
	f.on("POST", "/99999/chats/700/lines.json", 201, `{"id":801,"title":"2 images","created_at":"2026-12-30T15:15:25.688Z","attachments":[{"filename":"a.png"},{"filename":"b.jpg"}]}`)
	f.on("POST", "/99999/chats/700/uploads.json", 201, `{"id":802,"created_at":"2026-12-30T15:15:25.688Z","attachments":[{"filename":"notes.pdf","byte_size":2000}]}`)
	return f
}

// writes are the requests that changed something, in order.
func (f *pingsFake) writes() []string {
	var writes []string
	for _, r := range f.requests {
		if r[:4] == "POST" {
			writes = append(writes, r)
		}
	}
	return writes
}

func TestUploadPostsPicturesAsOneLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  func() *cobra.Command
		args []string
	}{
		{"chat upload", NewChatCmd, []string{"upload", "--room", "700"}},
		{"pings upload", NewPingsCmd, []string{"upload", "500"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatFilesFake()
			env, err := runPings(t, f, tc.cmd, append(tc.args, chatFiles(t, "a.png", "b.jpg")...)...)
			require.NoError(t, err)

			assert.Equal(t, []string{stageFile, stageFile, postLine}, f.writes())
			assert.Equal(t, map[string]any{
				"type": "upload", "name": "2 images", "sgid": []any{"sgid-picture", "sgid-picture"},
			}, f.body(postLine))
			assert.Equal(t, "Uploaded 2 pictures as one message (#801)", env.Summary)
			assert.EqualValues(t, 801, dataMap(t, env)["id"])
			assert.Empty(t, env.Notice)
		})
	}
}

func TestUploadPostsOtherFilesOnTheirOwn(t *testing.T) {
	f := newChatFilesFake()
	env, err := runPings(t, f, NewChatCmd, append([]string{"upload", "--room", "700"},
		chatFiles(t, "a.png", "notes.pdf", "b.jpg")...)...)
	require.NoError(t, err)

	assert.Equal(t, []string{stageFile, stageFile, postLine, postFile}, f.writes())
	assert.Equal(t, "Uploaded 3 files as 2 messages (#801, #802)", env.Summary)
	assert.Equal(t, map[string]any{"upload_ids": []any{801.0, 802.0}}, dataMap(t, env))
}

func TestUploadOfOnePictureIsUnchanged(t *testing.T) {
	f := newChatFilesFake()
	_, err := runPings(t, f, NewChatCmd, append([]string{"upload", "--room", "700"}, chatFiles(t, "a.png", "notes.pdf")...)...)
	require.NoError(t, err)
	assert.Equal(t, []string{postFile, postFile}, f.writes())
}

func TestUploadSaysWhenAPictureWasLeftOff(t *testing.T) {
	f := newChatFilesFake()
	env, err := runPings(t, f, NewChatCmd, append([]string{"upload", "--room", "700"}, chatFiles(t, "a.png", "b.jpg", "c.gif")...)...)
	require.NoError(t, err)
	assert.Equal(t, "Uploaded 2 pictures as one message (#801)", env.Summary)
	assert.Equal(t, "Basecamp left 1 of 3 pictures off the line", env.Notice)
}

func TestPostAttachesPicturesAsOneLineAfterTheText(t *testing.T) {
	f := newChatFilesFake()
	files := chatFiles(t, "a.png", "b.jpg")
	env, err := runPings(t, f, NewChatCmd, "post", "--room", "700", "Before and after", "--attach", files[0], "--attach", files[1])
	require.NoError(t, err)

	assert.Equal(t, []string{stageFile, stageFile, postLine, postLine}, f.writes(), "pictures are uploaded before the text is posted")
	assert.Equal(t, "upload", f.body(postLine)["type"], "the pictures' line comes last")
	assert.Equal(t, "Posted message #801 with 2 attachment(s)", env.Summary)
	assert.Equal(t, []any{801.0}, dataMap(t, env)["upload_ids"])
}

func TestPostPostsNothingWhenAFileCannotBeUploaded(t *testing.T) {
	for name, files := range map[string][]string{
		"pictures":    {"a.png", "b.jpg"},
		"one picture": {"a.png"},
		"a document":  {"notes.pdf"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatFilesFake()
			f.on("POST", "/99999/attachments.json", 422, `{"error":"no"}`)
			args := []string{"post", "--room", "700", "See attached"}
			for _, path := range chatFiles(t, files...) {
				args = append(args, "--attach", path)
			}
			_, err := runPings(t, f, NewChatCmd, args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), files[0])
			assert.Equal(t, []string{stageFile}, f.writes())
		})
	}
}

func TestPostNamesTheLineOfOneFileAfterIt(t *testing.T) {
	f := newChatFilesFake()
	f.on("POST", "/99999/chats/700/lines.json", 201, `{"id":801,"created_at":"2026-12-30T15:15:25.688Z","attachments":[{"filename":"notes.pdf"}]}`)
	env, err := runPings(t, f, NewChatCmd, "post", "--room", "700", "See attached", "--attach", chatFiles(t, "notes.pdf")[0])
	require.NoError(t, err)
	assert.Equal(t, []string{stageFile, postLine, postLine}, f.writes())
	assert.Equal(t, map[string]any{"type": "upload", "name": "notes.pdf", "sgid": []any{"sgid-picture"}}, f.body(postLine))
	assert.Empty(t, env.Notice)
}

func TestChatCommandSendsDashesAfterTheSeparator(t *testing.T) {
	for _, command := range []string{"--help", "-"} {
		f := newChatFilesFake()
		f.on("POST", "/99999/chats/700/lines.json", 202, "")
		_, err := runPings(t, f, NewChatCmd, "command", "--room", "700", "--", "deploy", command)
		require.NoError(t, err)
		assert.Equal(t, command, f.body(postLine)["command"])
	}
}

func TestTooManyPicturesAreRefusedBeforeUploading(t *testing.T) {
	pictures := slices.Repeat(chatFiles(t, "a.png"), maxChatPictures+1)
	f := newChatFilesFake()
	_, err := runPings(t, f, NewChatCmd, append([]string{"upload", "--room", "700"}, pictures...)...)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "501 pictures are too many for one chat line")
	assert.Empty(t, f.requests)

	lines, err := planChatFiles(pictures[1:])
	require.NoError(t, err)
	require.Len(t, lines, 1)
	assert.Len(t, lines[0].files, maxChatPictures)
}

func TestChatCommandSendsACommand(t *testing.T) {
	for _, bot := range []string{"deploy", "!deploy"} {
		t.Run(bot, func(t *testing.T) {
			f := newChatFilesFake()
			f.on("POST", "/99999/chats/700/lines.json", 202, "")
			env, err := runPings(t, f, NewChatCmd, "command", bot, "beta <now>", "--room", "700")
			require.NoError(t, err)

			assert.Equal(t, map[string]any{
				"type": "integration_command", "service_name": "deploy", "command": "beta <now>", "content": "!deploy beta <now>",
			}, f.body(postLine))
			assert.Equal(t, map[string]any{"chatbot": "deploy", "command": "beta <now>", "queued": true}, dataMap(t, env))
			assert.Equal(t, "Sent to !deploy: the command and any answer will appear in the chat", env.Summary)
		})
	}
}

func TestChatCommandRefusesBadArgumentsBeforeTheNetwork(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"a name with a space", `invalid chatbot name "deploy beta"`, []string{"deploy beta"}},
		{"only a !", `invalid chatbot name "!"`, []string{"!", "beta"}},
		{"an unquoted command", "takes the command as one argument", []string{"deploy", "beta", "now"}},
		{"a room that is no ID", "Invalid chat room ID", []string{"deploy", "beta", "--room", "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatFilesFake()
			_, err := runPings(t, f, NewChatCmd, append([]string{"command"}, tc.args...)...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, f.requests)
		})
	}
}

func TestChatCommandRetryKeepsTheChat(t *testing.T) {
	for _, tc := range []struct {
		where []string
		want  string
	}{
		{nil, "Quote it: basecamp chat command deploy 'beta now'"},
		{[]string{"--room", "700"}, "Quote it: basecamp chat command --room 700 deploy 'beta now'"},
		{[]string{"--in", "Test Project"}, "Quote it: basecamp chat command --in 'Test Project' deploy 'beta now'"},
	} {
		_, err := runPings(t, newChatFilesFake(), NewChatCmd, append([]string{"command", "deploy", "beta", "now"}, tc.where...)...)
		require.Error(t, err)
		assert.Equal(t, tc.want, pingsErrorHint(t, err))
	}
}

func TestChatCommandSaysAnAgentCannotSendOne(t *testing.T) {
	f := newChatFilesFake()
	f.on("POST", "/99999/chats/700/lines.json", 403, "")
	_, err := runPings(t, f, NewChatCmd, "command", "deploy", "beta", "--room", "700")
	require.Error(t, err)
	assert.Contains(t, pingsErrorHint(t, err), "An agent signed in as itself can't send chatbot commands")
}

func TestChatPostSaysACommandWasOnlyPosted(t *testing.T) {
	for message, want := range map[string]string{
		"!deploy beta now": "Posted as text, which no chatbot answers. To send !deploy a command: basecamp chat command --room 700 deploy 'beta now'",
		"!deploy --help":   "Posted as text, which no chatbot answers. To send !deploy a command: basecamp chat command --room 700 -- deploy --help",
		"!deploy -":        "Posted as text, which no chatbot answers. To send !deploy a command: basecamp chat command --room 700 -- deploy -",
		"!deploy":          "",
		"Wow! deploy beta": "",
	} {
		t.Run(message, func(t *testing.T) {
			f := newChatFilesFake()
			env, err := runPings(t, f, NewChatCmd, "post", message, "--room", "700")
			require.NoError(t, err)
			assert.Equal(t, message, f.body(postLine)["content"])
			assert.Nil(t, f.body(postLine)["type"])
			assert.Equal(t, want, env.Notice)
		})
	}
}

func TestPingsPostToAChatbotSaysItWasSent(t *testing.T) {
	f := newChatFilesFake()
	f.on("POST", "/99999/chats/700/lines.json", 202, "")
	env, err := runPings(t, f, NewPingsCmd, "post", "500", "!deploy beta")
	require.NoError(t, err)
	assert.Equal(t, "Sent to the chatbot: the message and any answer will appear in the ping", env.Summary)
	assert.JSONEq(t, `{"queued":true}`, string(env.Data))
	assert.Empty(t, env.Notice)
}
