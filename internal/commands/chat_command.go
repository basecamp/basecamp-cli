package commands

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// chatbotName is what Basecamp allows as a chatbot's name.
var chatbotName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// chatbotCall is a message Basecamp's own composer sends to a chatbot instead
// of posting it: "!deploy beta".
var chatbotCall = regexp.MustCompile(`(?s)^!([A-Za-z0-9_]+) (.*\S.*)$`)

func newChatCommandCmd(project, chatID *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "command <chatbot> <command>",
		Short: "Send a command to a chatbot",
		Long: `Send a command to a chatbot, as typing "!deploy beta" in the chat does.

<chatbot> is its name, with or without the !, and <command> is everything after
it, quoted as one argument.

Basecamp posts your command in the chat and then the chatbot's answer, usually
within seconds: read both with 'basecamp chat messages'. It doesn't say whether
a chatbot by that name exists. If none does, the command is posted and nothing
answers.

An agent signed in as itself can't send chatbot commands.

Use - as the command argument to read it from stdin.`,
		Example: `  basecamp chat command deploy "beta" --in my-project`,
		Args:    cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if len(args) == 0 {
				return missingArg(cmd, "<chatbot>")
			}
			bot := strings.TrimPrefix(args[0], "!")
			if !chatbotName.MatchString(bot) {
				return output.ErrUsageHint(fmt.Sprintf("invalid chatbot name %q", args[0]),
					`A chatbot's name is letters, digits and underscores: basecamp chat command deploy "beta"`)
			}
			if len(args) == 1 {
				return missingArg(cmd, "<command>")
			}
			if len(args) > 2 {
				// The retry must reach the chat this one named.
				var where string
				if *project != "" {
					where = "--in " + shellQuote(*project) + " "
				}
				if *chatID != "" {
					where += "--room " + shellQuote(*chatID) + " "
				}
				return output.ErrUsageHint("chat command takes the command as one argument",
					"Quote it: "+chatCommandLine(where, bot, strings.Join(args[1:], " ")))
			}
			if *chatID != "" {
				if _, err := strconv.ParseInt(*chatID, 10, 64); err != nil {
					return output.ErrUsage("Invalid chat room ID")
				}
			}
			command, err := resolveContentValue(cmd, args[1], 1, "<command>")
			if err != nil {
				return err
			}
			if strings.TrimSpace(command) == "" {
				return missingArg(cmd, "<command>")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			roomID, projectID, err := resolveChatRoom(cmd, app, *chatID, *project)
			if err != nil {
				return err
			}
			return sendChatCommand(cmd, app, roomID, bot, command, chatRoomNav(strconv.FormatInt(roomID, 10), projectID))
		},
	}

	allowDash(cmd, "arg:1")

	return cmd
}

func sendChatCommand(cmd *cobra.Command, app *appctx.App, chatID int64, bot, command string, nav chatNav) error {
	_, err := app.Account().Campfires().CreateLine(cmd.Context(), chatID, "!"+bot+" "+command, &basecamp.CreateLineOptions{
		Type:        basecamp.LineTypeIntegrationCommand,
		ServiceName: bot,
		Command:     command,
	})
	if err != nil {
		err = convertSDKError(err)
		var e *output.Error
		if errors.As(err, &e) && e.HTTPStatus == 403 {
			e.Hint = "An agent signed in as itself can't send chatbot commands: a person has to. " +
				"Anyone else needs to be able to post in this chat"
		}
		return err
	}

	return app.OK(map[string]any{"chatbot": bot, "command": command, "queued": true},
		output.WithSummary(fmt.Sprintf("Sent to !%s: the command and any answer will appear in the chat", bot)),
		output.WithBreadcrumbs(output.Breadcrumb{
			Action:      "messages",
			Cmd:         nav.messages(0),
			Description: "Read the answer",
		}),
	)
}

// chatbotCallNotice says that a message written as a chatbot command was only
// posted, or returns "" for any other message.
func chatbotCallNotice(message string, chatID int64) string {
	call := chatbotCall.FindStringSubmatch(message)
	if call == nil {
		return ""
	}
	return fmt.Sprintf("Posted as text, which no chatbot answers. To send !%s a command: %s",
		call[1], chatCommandLine(fmt.Sprintf("--room %d ", chatID), call[1], call[2]))
}

// chatCommandLine is the `chat command` that sends command. One that begins
// with a dash goes after "--", or it would be read as a flag or as stdin.
func chatCommandLine(flags, bot, command string) string {
	if strings.HasPrefix(command, "-") {
		flags += "-- "
	}
	return fmt.Sprintf("basecamp chat command %s%s %s", flags, bot, shellQuote(command))
}
