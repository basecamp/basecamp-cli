package commands

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"golang.org/x/net/html"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newCommentsReplyCmd() *cobra.Command {
	var edit bool
	var attachFiles []string
	var quote string

	cmd := &cobra.Command{
		Use:   "reply <comment-id|comment-url> <content>",
		Short: "Reply to a comment",
		Long: `Reply to someone's comment, showing it above yours.

You can pass either a comment ID or a comment's URL. The reply goes on the item
that comment is on, which is looked up for you.

Basecamp shows the whole comment above your reply. To show only the part you are
answering, pass its words with --quote. They have to be in that comment.

The content is written as for 'basecamp comments create': Markdown, or HTML with
--format html, with @mentions, and - to read it from stdin.`,
		Example: `  basecamp comments reply 789 "Agreed, let's do that"
  basecamp comments reply 789 "Friday works" --quote "Can we ship on Friday?"
  basecamp comments reply https://3.basecamp.com/0000123/buckets/456/todos/111#__recording_789 "On it"
  basecamp comments reply 789 - < reply.md`,
		Annotations: map[string]string{"agent_notes": "Takes the comment's ID, not the item's; a comment URL's #__recording_789 fragment is that ID\nReplying to a reply works the same way\nTo comment on the item without answering anyone, use comments create"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if len(args) == 0 {
				return missingArg(cmd, "<comment-id|comment-url>")
			}
			if err := refuseEditWithContent(args, edit); err != nil {
				return err
			}
			if cmd.Flags().Changed("quote") && strings.TrimSpace(quote) == "" {
				return output.ErrUsageHint("--quote is empty", "Leave it out to show the whole comment above your reply")
			}
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}

			// With no content to read, say so before signing in or asking for an account.
			if !edit && strings.TrimSpace(strings.Join(args[1:], "")) == "" {
				_, err := readCommentContent(cmd, args, edit)
				return err
			}

			// The comment is found before the content is read, so a bad
			// reference does not cost the caller a drained pipe.
			scope := newFollowUpScope(app)
			commentID, err := resolveCommentTrigger(cmd, app, args[0])
			if err != nil {
				return err
			}
			scopeArgs := scope.args(app.Config.AccountID)
			original, err := replyableComment(cmd, app, commentID, scopeArgs)
			if err != nil {
				return err
			}
			if quote != "" && !commentContains(original.Content, quote) {
				return output.ErrUsageHint(
					fmt.Sprintf("--quote is not in comment #%d", commentID),
					fmt.Sprintf("Copy the words from the comment, without Markdown or HTML: basecamp comments show %d%s", commentID, scopeArgs))
			}

			content, err := readCommentContent(cmd, args, edit)
			if err != nil || content == "" {
				return err
			}

			project := ""
			if original.Bucket != nil && original.Bucket.ID != 0 {
				project = strconv.FormatInt(original.Bucket.ID, 10)
			}
			body, mentionNotice, err := buildCommentHTML(cmd, app, content, mentionScope(app, project, projectFlagValue(cmd), app.Flags.Project), attachFiles)
			if err != nil {
				return err
			}

			reply, err := app.Account().Comments().Create(cmd.Context(), original.Parent.ID, &basecamp.CreateCommentRequest{
				Content:    body,
				OriginalID: commentID,
				Excerpt:    strings.TrimSpace(quote),
			})
			if err != nil {
				err = convertSDKError(err)
				var e *output.Error
				if errors.As(err, &e) && e.Code == output.CodeNotFound {
					return commentGoneError(commentID, original.Parent.ID, scopeArgs)
				}
				return err
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("comment"),
				output.WithSummary(fmt.Sprintf("Replied to comment #%d", commentID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp comments show %d", reply.ID) + scopeArgs,
						Description: "View reply",
					},
					output.Breadcrumb{
						Action:      "update",
						Cmd:         commentUpdateCmd(reply) + scopeArgs,
						Description: "Update reply",
					},
				),
			}
			if mentionNotice != "" {
				respOpts = append(respOpts, output.WithDiagnostic(mentionNotice))
			}
			return app.OK(reply, respOpts...)
		},
	}

	cmd.Flags().StringVar(&quote, "quote", "", "Words from the comment to show above your reply, instead of all of it")
	cmd.Flags().BoolVar(&edit, "edit", false, "Open $EDITOR to compose content")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")

	allowDash(cmd, "arg:1+")

	addRichTextFormatFlag(cmd)
	return cmd
}

// replyableComment reads the comment a reply answers. Basecamp refuses a reply
// to one in the trash with a bare 404, so that is said here instead.
func replyableComment(cmd *cobra.Command, app *appctx.App, commentID int64, scopeArgs string) (*basecamp.Comment, error) {
	comment, err := app.Account().Comments().Get(cmd.Context(), commentID)
	if err != nil {
		err = convertSDKError(err)
		var e *output.Error
		if errors.As(err, &e) && e.Code == output.CodeNotFound {
			e.Message = fmt.Sprintf("Comment #%d not found", commentID)
			e.Hint = "Pass the ID of a comment, not of the item it is on: basecamp comments list <id|url> lists an item's comments"
		}
		return nil, err
	}
	if comment == nil || comment.ID == 0 || comment.Parent == nil || comment.Parent.ID == 0 {
		return nil, &output.Error{
			Code:    output.CodeAPI,
			Message: fmt.Sprintf("Comment #%d came back without the item it is on, so there is nowhere to reply", commentID),
		}
	}
	if comment.Status == basecamp.RecordingStatusTrashed {
		return nil, commentGoneError(commentID, comment.Parent.ID, scopeArgs)
	}
	return comment, nil
}

func commentGoneError(commentID, parentID int64, scopeArgs string) error {
	return output.ErrUsageHint(
		fmt.Sprintf("Comment #%d is in the trash or deleted, so nothing was posted", commentID),
		fmt.Sprintf("Comment on the item instead: basecamp comments create %d <text>%s", parentID, scopeArgs))
}

// commentContains reports whether a comment's text has the quoted words in it.
// Basecamp stores any quote it is sent, so words nobody wrote would be shown as
// theirs. How much space is between two words doesn't matter, and where a line
// or a mention begins or ends a quote may have a space or not, since a copied
// selection varies there.
func commentContains(content, quote string) bool {
	var text strings.Builder
	tokens := html.NewTokenizer(strings.NewReader(content))
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		token := tokens.Token()
		if kind == html.TextToken {
			text.WriteString(token.Data)
		} else if !inlineTags[token.Data] {
			text.WriteRune(quoteBreak)
		}
	}

	var pattern strings.Builder
	for i, word := range strings.Fields(quote) {
		if i > 0 {
			pattern.WriteString("[ " + string(quoteBreak) + "]")
		}
		for j, r := range []rune(word) {
			if j > 0 {
				pattern.WriteString(string(quoteBreak) + "?")
			}
			pattern.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	found, err := regexp.MatchString(pattern.String(), collapseSpaces(text.String()))
	return err == nil && found
}

// quoteBreak marks where a line or an attachment begins or ends. The HTML
// tokenizer never returns a NUL as text.
const quoteBreak = '\x00'

// inlineTags are the tags Basecamp's text can have in the middle of a word.
var inlineTags = map[string]bool{
	"a": true, "b": true, "code": true, "del": true, "em": true, "i": true, "ins": true, "mark": true,
	"s": true, "span": true, "strike": true, "strong": true, "sub": true, "sup": true, "u": true,
}

// collapseSpaces turns each run of spaces and breaks into one break if it has
// any, and otherwise into one space.
func collapseSpaces(s string) string {
	var out strings.Builder
	gap := rune(-1)
	for _, r := range s {
		switch {
		case r == quoteBreak:
			gap = quoteBreak
		case unicode.IsSpace(r):
			if gap != quoteBreak {
				gap = ' '
			}
		default:
			if gap >= 0 {
				out.WriteRune(gap)
				gap = -1
			}
			out.WriteRune(r)
		}
	}
	return out.String()
}
