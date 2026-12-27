package commands

import (
	"fmt"
	"math"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newNotificationsSettingsCmd() *cobra.Command {
	var pingsFirst bool

	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Show or change your notification settings",
		Long: `Show your notification settings: whether notifications are on, and if not,
why, and whether Pings come first.

The state is one of:

  on               notifications are on
  snoozed          off until refresh_at ('notifications snooze')
  off_by_choice    off until you turn them on ('notifications off')
  off_by_schedule  off outside your scheduled hours, until refresh_at
  off_de_facto     email, push and web notifications are each turned off

--pings-first is the one setting you can change here: whether Pings sort
above your other notifications.

  basecamp notifications settings
  basecamp notifications settings --pings-first
  basecamp notifications settings --pings-first=false`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			var settings *basecamp.NotificationSettings
			var err error
			if cmd.Flags().Changed("pings-first") {
				settings, err = app.Account().MyNotifications().UpdateSettings(cmd.Context(), pingsFirst)
			} else {
				settings, err = app.Account().MyNotifications().Settings(cmd.Context())
			}
			if err != nil {
				return convertSDKError(err)
			}

			return notificationSettingsOK(app, scope, settings)
		},
	}

	cmd.Flags().BoolVar(&pingsFirst, "pings-first", false, "Sort Pings above your other notifications (--pings-first=false to stop)")

	return cmd
}

func newNotificationsOnCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "on",
		Short: "Turn your notifications on",
		Long: `Turn your notifications on, ending a snooze or an off you chose.

It changes nothing else, so the state it answers is not always "on": outside
your scheduled hours it is off_by_schedule, and with email, push and web
notifications each turned off it is off_de_facto. Repeating it is harmless.

  basecamp notifications on`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			settings, err := app.Account().MyNotifications().Enable(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			return notificationSettingsOK(app, scope, settings)
		},
	}
}

func newNotificationsOffCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "off",
		Short: "Turn your notifications off",
		Long: `Turn your notifications off until you turn them on again with
'basecamp notifications on'. A snooze in progress ends with it. Repeating it is
harmless.

  basecamp notifications off`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			settings, err := app.Account().MyNotifications().Disable(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			return notificationSettingsOK(app, scope, settings)
		},
	}
}

func newNotificationsSnoozeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "snooze <duration>",
		Short: "Snooze your notifications",
		Long: `Turn your notifications off for a while: a duration such as 30m, 2h or
1h30m. They come back on by themselves when it ends, at the settings'
refresh_at.

A snooze replaces an earlier one, or an off you chose, and snoozing again
restarts it. To end one early, use 'basecamp notifications on'.

  basecamp notifications snooze 1h
  basecamp notifications snooze 90m`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			seconds, err := snoozeSeconds(args[0])
			if err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			settings, err := app.Account().MyNotifications().Snooze(cmd.Context(), seconds)
			if err != nil {
				return convertSDKError(err)
			}

			return notificationSettingsOK(app, scope, settings)
		},
	}
}

// snoozeSeconds reads a snooze length. Zero or less would end a snooze rather
// than start one, so it is refused here: 'notifications on' says that plainly.
func snoozeSeconds(arg string) (int32, error) {
	d, err := time.ParseDuration(arg)
	if err != nil {
		return 0, output.ErrUsageHint(
			fmt.Sprintf("%q is not a duration", arg),
			"Pass a duration such as 30m, 2h or 1h30m",
		)
	}
	if d <= 0 {
		return 0, output.ErrUsageHint(
			fmt.Sprintf("snooze must be longer than zero, got %s", arg),
			"To end a snooze, run: basecamp notifications on",
		)
	}
	seconds := math.Ceil(d.Seconds())
	if seconds > math.MaxInt32 {
		return 0, output.ErrUsageHint(
			fmt.Sprintf("%s is too long to snooze for", arg),
			"To turn notifications off until you turn them on, run: basecamp notifications off",
		)
	}
	return int32(seconds), nil
}

func notificationSettingsOK(app *appctx.App, scope followUpScope, settings *basecamp.NotificationSettings) error {
	summary := "Notifications are " + notificationStateLabel(settings.State)
	if settings.RefreshAt != nil {
		summary += " until " + settings.RefreshAt.Format(time.RFC3339)
	}
	if settings.SortPingsFirst {
		summary += "; Pings come first"
	}

	breadcrumb := output.Breadcrumb{
		Action:      "snooze",
		Cmd:         "basecamp notifications snooze 1h",
		Description: "Snooze notifications for an hour",
	}
	if settings.State == basecamp.NotificationSettingsStateSnoozed || settings.State == basecamp.NotificationSettingsStateOffByChoice {
		breadcrumb = output.Breadcrumb{
			Action:      "on",
			Cmd:         "basecamp notifications on",
			Description: "Turn notifications back on",
		}
	}

	return app.OK(settings,
		output.WithSummary(summary),
		output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, breadcrumb)...),
	)
}

func notificationStateLabel(state basecamp.NotificationSettingsState) string {
	switch state {
	case basecamp.NotificationSettingsStateOn:
		return "on"
	case basecamp.NotificationSettingsStateSnoozed:
		return "snoozed"
	case basecamp.NotificationSettingsStateOffByChoice:
		return "off"
	case basecamp.NotificationSettingsStateOffBySchedule:
		return "off outside your scheduled hours"
	case basecamp.NotificationSettingsStateOffDeFacto:
		return "off: email, push and web are each turned off"
	default:
		return string(state)
	}
}
