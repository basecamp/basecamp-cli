package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// uploadLineType is the chat line that carries posted files. They sit beside
// its content rather than in it.
const uploadLineType = "Chat::Lines::Upload"

// uploadLineAttachments returns the files a chat upload line carries, and
// none for any other item. A line without its list is the generic recording,
// read when the line itself could not be, which says nothing about its files.
func uploadLineAttachments(item map[string]any) ([]richtext.ParsedAttachment, error) {
	if item["type"] != uploadLineType {
		return nil, nil
	}
	if item["attachments"] == nil {
		return nil, errors.New("failed to read the files on this chat line: Basecamp did not list them")
	}
	listed, err := json.Marshal(item["attachments"])
	if err != nil {
		return nil, fmt.Errorf("failed to read the files on this chat line: %w", err)
	}
	var files []basecamp.CampfireLineAttachment
	if err := json.Unmarshal(listed, &files); err != nil {
		return nil, fmt.Errorf("failed to read the files on this chat line: %w", err)
	}
	return postedFiles(files), nil
}

// chatLineAttachments returns the files that attachments download would save
// from a chat line: those in its rich text, then those posted with it.
func chatLineAttachments(line *basecamp.CampfireLine) []richtext.ParsedAttachment {
	attachments := richtext.ParseAttachments(line.Content)
	if line.Type == uploadLineType {
		attachments = append(attachments, postedFiles(line.Attachments)...)
	}
	return downloadableAttachments(attachments)
}

func postedFiles(files []basecamp.CampfireLineAttachment) []richtext.ParsedAttachment {
	attachments := make([]richtext.ParsedAttachment, len(files))
	for i, f := range files {
		attachments[i] = richtext.ParsedAttachment{
			Filename:    f.Filename,
			ContentType: f.ContentType,
			Filesize:    strconv.FormatInt(f.ByteSize, 10),
			Href:        f.DownloadURL,
		}
	}
	return attachments
}

// chatDownloadBreadcrumbs points at the download command when any of the lines
// has files. It names the line when only one does.
func chatDownloadBreadcrumbs(lines ...basecamp.CampfireLine) []output.Breadcrumb {
	var breadcrumbs []output.Breadcrumb
	for i := range lines {
		if n := len(chatLineAttachments(&lines[i])); n > 0 {
			breadcrumbs = append(breadcrumbs, attachmentBreadcrumb(strconv.FormatInt(lines[i].ID, 10), n))
		}
	}
	if len(breadcrumbs) > 1 {
		return []output.Breadcrumb{{
			Action:      "download",
			Cmd:         "basecamp attachments download <id>",
			Description: "Download the files in a message",
		}}
	}
	return breadcrumbs
}
