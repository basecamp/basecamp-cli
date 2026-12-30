package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// maxChatPictures is how many files Basecamp takes on one chat line.
const maxChatPictures = 500

// chatPictureTypes are the images Basecamp's chat shows together on one line.
// Any other file gets a line of its own, as on the web: files sharing a line
// also share its label, which would stand where each one's name belongs.
var chatPictureTypes = []string{
	"image/jpeg", "image/png", "image/gif", "image/webp", "image/heic", "image/heif", "image/avif",
}

// chatFile is a local file to post in a chat. given is its path as the caller
// wrote it, for errors.
type chatFile struct {
	given, path, mime string
}

func (f chatFile) name() string { return filepath.Base(f.path) }

// open returns the file for reading, or an error that names it.
func (f chatFile) open() (*os.File, error) {
	file, err := os.Open(f.path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.given, err)
	}
	return file, nil
}

// uploadError converts an SDK error from sending the file, naming the file.
func (f chatFile) uploadError(err error) error {
	sdkErr := convertSDKError(err)
	if outErr, ok := sdkErr.(*output.Error); ok {
		outErr.Message = fmt.Sprintf("%s: %s", f.given, outErr.Message)
		return outErr
	}
	return fmt.Errorf("%s: %w", f.given, sdkErr)
}

// chatFileLine is the files of one chat line: a file on its own, or two or
// more pictures. sgids are the pictures' once they are uploaded.
type chatFileLine struct {
	files []chatFile
	sgids []string
}

// planChatFiles checks the files and arranges them into chat lines: the
// pictures together, where the first of them was given, and every other file on
// its own. It needs no network.
func planChatFiles(paths []string) ([]*chatFileLine, error) {
	if err := validateAttachPaths(paths); err != nil {
		return nil, err
	}

	var lines []*chatFileLine
	var pictures *chatFileLine
	for _, given := range paths {
		path := richtext.NormalizeDragPath(given)
		file := chatFile{given: given, path: path, mime: richtext.DetectMIME(path)}
		if pictures != nil && slices.Contains(chatPictureTypes, file.mime) {
			pictures.files = append(pictures.files, file)
			continue
		}
		line := &chatFileLine{files: []chatFile{file}}
		lines = append(lines, line)
		if slices.Contains(chatPictureTypes, file.mime) {
			pictures = line
		}
	}

	if pictures != nil && len(pictures.files) > maxChatPictures {
		return nil, output.ErrUsageHint(
			fmt.Sprintf("%d pictures are too many for one chat line", len(pictures.files)),
			fmt.Sprintf("Post at most %d at a time", maxChatPictures))
	}
	return lines, nil
}

// stageChatPictures uploads the pictures that will share a line, which posts
// nothing yet, so a picture that can't be uploaded stops the post before
// anything of it is in the chat.
func stageChatPictures(ctx context.Context, app *appctx.App, lines []*chatFileLine) error {
	for _, line := range lines {
		if len(line.files) < 2 {
			continue
		}
		for _, picture := range line.files {
			file, err := picture.open()
			if err != nil {
				return err
			}
			staged, err := app.Account().Attachments().Create(ctx, picture.name(), picture.mime, file)
			file.Close()
			if err != nil {
				return picture.uploadError(err)
			}
			line.sgids = append(line.sgids, staged.AttachableSGID)
		}
	}
	return nil
}

// postChatFiles posts the planned lines, whose shared pictures are staged. The
// notice says when Basecamp left pictures off a line.
func postChatFiles(ctx context.Context, app *appctx.App, chatID int64, lines []*chatFileLine) (posted []*basecamp.CampfireLine, notice string, err error) {
	for _, line := range lines {
		if len(line.files) == 1 {
			upload, err := postChatFile(ctx, app, chatID, line.files[0])
			if err != nil {
				return posted, notice, err
			}
			posted = append(posted, upload)
			continue
		}

		upload, err := app.Account().Campfires().CreateLine(ctx, chatID, "", &basecamp.CreateLineOptions{
			Type:  basecamp.LineTypeUpload,
			Name:  fmt.Sprintf("%d images", len(line.files)), // the label Basecamp's own composer gives them
			SGIDs: line.sgids,
		})
		if err != nil {
			return posted, notice, convertSDKError(err)
		}
		if upload == nil {
			return posted, notice, output.ErrAPI(0, "Basecamp took the pictures but didn't answer with the chat line")
		}
		if left := len(line.files) - len(upload.Attachments); left > 0 {
			notice = fmt.Sprintf("Basecamp left %d of %d pictures off the line", left, len(line.files))
		}
		posted = append(posted, upload)
	}
	return posted, notice, nil
}

func postChatFile(ctx context.Context, app *appctx.App, chatID int64, f chatFile) (*basecamp.CampfireLine, error) {
	file, err := f.open()
	if err != nil {
		return nil, err
	}
	defer file.Close()

	line, err := app.Account().Campfires().CreateUpload(ctx, chatID, f.name(), f.mime, file)
	if err != nil {
		return nil, f.uploadError(err)
	}
	return line, nil
}

// chatUploadSummary describes the lines files were posted as.
func chatUploadSummary(files int, posted []*basecamp.CampfireLine) string {
	if len(posted) > 1 {
		ids := make([]string, len(posted))
		for i, line := range posted {
			ids[i] = fmt.Sprintf("#%d", line.ID)
		}
		return fmt.Sprintf("Uploaded %d files as %d messages (%s)", files, len(posted), strings.Join(ids, ", "))
	}

	line := posted[0]
	if files > 1 {
		return fmt.Sprintf("Uploaded %d pictures as one message (#%d)", len(line.Attachments), line.ID)
	}
	name := line.Title
	if len(line.Attachments) > 0 {
		if line.Attachments[0].Filename != "" {
			name = line.Attachments[0].Filename
		}
		if size := line.Attachments[0].ByteSize; size > 0 {
			return fmt.Sprintf("Uploaded %s (%s) (#%d)", name, humanSize(size), line.ID)
		}
	}
	return fmt.Sprintf("Uploaded %s (#%d)", name, line.ID)
}
