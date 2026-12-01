package commands

import (
	"encoding/json"

	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// lineFile is a file posted in a Ping or Campfire, as a chat upload line
// lists it under attachments.
type lineFile struct {
	Filename    string      `json:"filename"`
	ContentType string      `json:"content_type"`
	ByteSize    json.Number `json:"byte_size"`
	DownloadURL string      `json:"download_url"`
}

// lineAttachments returns the files a chat upload line carries, which sit
// beside its content rather than in it.
func lineAttachments(item map[string]any) []richtext.ParsedAttachment {
	var files []lineFile
	if listed, err := json.Marshal(item["attachments"]); err == nil {
		_ = json.Unmarshal(listed, &files)
	}
	attachments := make([]richtext.ParsedAttachment, len(files))
	for i, f := range files {
		attachments[i] = richtext.ParsedAttachment{
			Filename:    f.Filename,
			ContentType: f.ContentType,
			Filesize:    f.ByteSize.String(),
			Href:        f.DownloadURL,
		}
	}
	return attachments
}
