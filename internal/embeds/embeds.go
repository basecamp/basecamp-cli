// Package embeds asks Basecamp to embed the URLs that stand alone on a line of
// Markdown, for the commands and `basecamp mcp` alike.
package embeds

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// Client is the part of the SDK's embeds service this package calls.
type Client interface {
	Create(ctx context.Context, url string) (*basecamp.Embed, error)
	Get(ctx context.Context, sgid string) (*basecamp.Embed, error)
}

var (
	PollInterval = time.Second
	Wait         = 10 * time.Second
)

// Resolve creates an embed for each URL and waits, up to Wait in all, until
// Basecamp has them from their providers. It returns the ones that are ready. A
// URL it leaves out stays a link: silently where Basecamp can't embed it, and
// with a line on warnings where something went wrong.
func Resolve(ctx context.Context, client Client, urls []string, warnings io.Writer) map[string]richtext.EmbedRef {
	ctx, cancel := context.WithTimeout(ctx, Wait)
	defer cancel()

	var created []string
	var failure error
	embeds := map[string]*basecamp.Embed{}
creating:
	for i, url := range urls {
		embed, err := client.Create(ctx, url)
		if err != nil {
			switch httpStatus(err) {
			case http.StatusUnprocessableEntity:
				continue
			case http.StatusNotFound:
				break creating
			}
			failure = err
			warn(warnings, "Warning: couldn't embed %s, so it stays a link: %v", url, err)
			switch rest := len(urls) - i - 1; rest {
			case 0:
			case 1:
				warn(warnings, "Warning: the URL after it stays a link too.")
			default:
				warn(warnings, "Warning: the %d URLs after it stay links too.", rest)
			}
			break creating
		}
		created = append(created, url)
		embeds[url] = embed
	}

	for failure == nil && anyPending(created, embeds) && Pause(ctx) {
		for _, url := range created {
			if embeds[url].Status != "pending" {
				continue
			}
			refreshed, err := client.Get(ctx, embeds[url].SGID)
			if err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				break
			}
			embeds[url] = refreshed
		}
	}

	refs := map[string]richtext.EmbedRef{}
	for _, url := range created {
		switch embed := embeds[url]; {
		case embed.Status == "active":
			refs[url] = richtext.EmbedRef{SGID: embed.SGID, ContentType: embed.ContentType}
		case embed.Status == "pending" && failure != nil:
			warn(warnings, "Warning: couldn't embed %s, so it stays a link: %v", url, failure)
		case embed.Status == "pending":
			warn(warnings, "Warning: %s took too long to answer, so it stays a link.", url)
		default:
			warn(warnings, "Warning: Basecamp found nothing to embed at %s, so it stays a link.", url)
		}
	}
	return refs
}

func warn(warnings io.Writer, format string, args ...any) {
	fmt.Fprintln(warnings, richtext.SanitizeSingleLine(fmt.Sprintf(format, args...)))
}

func anyPending(urls []string, embeds map[string]*basecamp.Embed) bool {
	for _, url := range urls {
		if embeds[url].Status == "pending" {
			return true
		}
	}
	return false
}

// Pause waits PollInterval, or reports false when ctx ends first.
func Pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(PollInterval):
		return true
	}
}

func httpStatus(err error) int {
	var apiErr *basecamp.Error
	if errors.As(err, &apiErr) {
		return apiErr.HTTPStatus
	}
	return 0
}
