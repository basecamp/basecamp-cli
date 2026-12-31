package commands

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// richTextFormat is the value of --format: how a command reads the rich text
// it sends. It is stated, never inferred from the content.
type richTextFormat string

const (
	richTextMarkdown richTextFormat = "markdown"
	richTextHTML     richTextFormat = "html"
)

func (f *richTextFormat) String() string {
	if *f == "" {
		return string(richTextMarkdown)
	}
	return string(*f)
}

func (f *richTextFormat) Set(v string) error {
	switch richTextFormat(strings.ToLower(v)) {
	case richTextMarkdown:
		*f = richTextMarkdown
	case richTextHTML:
		*f = richTextHTML
	default:
		return fmt.Errorf(`must be "markdown" or "html"`)
	}
	return nil
}

func (f *richTextFormat) Type() string { return "string" }

// addRichTextFormatFlag gives cmd the --format flag richTextToHTML reads.
func addRichTextFormatFlag(cmd *cobra.Command) {
	cmd.Flags().Var(new(richTextFormat), "format",
		"Rich-text input format: markdown (converted to HTML; a URL alone on its line becomes an embed) or html (sent without conversion)")
	_ = cmd.RegisterFlagCompletionFunc("format",
		cobra.FixedCompletions([]string{string(richTextMarkdown), string(richTextHTML)}, cobra.ShellCompDirectiveNoFileComp))
}

// richTextToHTML is the one place a command turns rich-text input into the
// HTML Basecamp stores. With --format html the content is returned as given.
// Otherwise it is read as Markdown, whatever it contains. Either way, a
// mention or file attachment copied from what the API returned is first
// reduced to the bare tag Basecamp expects (richtext.CollapseAttachments):
// sent back expanded, it corrupts the post. An attachment tag or a
// mention whose sgid was never filled in is refused.
//
// Content that holds HTML tags was sent as written before Markdown became the
// only default, so when --format was left unset and the Markdown keeps raw HTML
// (richtext.HasRichTextHTML), a one-line warning on stderr says how to get that
// result back. The check only words the warning; it does not choose the format.
func richTextToHTML(cmd *cobra.Command, content string) (string, error) {
	flag := cmd.Flags().Lookup("format")
	if flag == nil {
		panic(cmd.CommandPath() + " reads rich text but has no --format flag; call addRichTextFormatFlag")
	}
	if flag.Value.String() == string(richTextHTML) {
		if err := richtext.CheckAttachments(content); err != nil {
			return "", unusableSGIDUsage(err)
		}
		if err := richtext.CheckMentions(content); err != nil {
			return "", unusableSGIDUsage(err)
		}
		return richtext.CollapseAttachments(content), nil
	}
	if err := richtext.CheckAttachmentsInMarkdown(content); err != nil {
		return "", unusableSGIDUsage(err)
	}
	// Before any embed is made, and before the caller uploads local images.
	if err := richtext.CheckMentions(richtext.MarkdownToHTML(content)); err != nil {
		return "", unusableSGIDUsage(err)
	}
	content = richtext.CollapseAttachmentsInMarkdown(content)
	if !flag.Changed && richtext.HasRichTextHTML(content) {
		fmt.Fprintln(cmd.ErrOrStderr(), "Warning: content contains HTML tags and was read as Markdown, the default. "+
			"Supported tags are kept and the Markdown around them is converted. "+
			"To send HTML without Markdown conversion, pass --format html.")
	}
	return richtext.MarkdownToHTMLWithEmbeds(content, embedLinks(cmd)), nil
}

// unusableSGIDUsage turns a richtext.UnusableSGIDError into a usage error that
// says where a usable value comes from. Any other error is returned as it is.
func unusableSGIDUsage(err error) error {
	var unusable *richtext.UnusableSGIDError
	if !errors.As(err, &unusable) {
		return err
	}
	return output.ErrUsageHint(unusable.Error(),
		"Use the attachable_sgid from basecamp people show <id> --json, or a file's from basecamp attach <file> --json. "+
			"Comments, messages, cards, to-dos, schedule entries and chat lines also take @First.Last, or [@Name](person:ID) with an id from basecamp people list")
}
