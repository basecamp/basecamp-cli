// Package searchwalk reads Basecamp search results a page at a time and ends
// the walk where Basecamp's search pagination ends, which is not always where
// its Link header says.
package searchwalk

import (
	"context"
	"errors"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

// Why a walk stopped before the pages ran out.
const (
	// Refused: Basecamp answered not-found for a page it had advertised.
	Refused = "refused"
	// Repeated: a page's next link pointed at a page already read.
	Repeated = "repeated"
	// Capped: the walk reached maxPages.
	Capped = "capped"
)

// basecampPageCap is the last search page Basecamp serves. The page after it
// answers not-found even when it was advertised after a full page.
const basecampPageCap = 200

// maxPages bounds a walk whose next links never end. Basecamp serves at most
// 200 search pages, so a walk this long is already past anything it serves.
const maxPages = 1000

// Walk is what a walk read.
type Walk struct {
	Results    []basecamp.SearchResult
	TotalCount int
	// StoppedAt is the page number the walk stopped at, and Reason why, when
	// it stopped before Basecamp's pages ran out (or the limit was reached).
	// Zero and "" otherwise.
	StoppedAt int
	Reason    string
}

// Search reads pages through SearchPage until it holds limit results, 0
// meaning every result.
//
// Basecamp's search advertises next pages that it won't serve: once a request
// is past the last page of results, every page up to its 200-page cap is empty
// and still carries Link rel="next", and page 201 answers 404. So a not-found
// that follows an empty page, or that answers the page past the cap, ends the
// walk with what it has. A not-found after
// a page that had results is not that, and fails like any other error, as does
// a not-found on the first page. A next link that repeats a page already read
// also ends the walk, as does reaching maxPages.
func Search(ctx context.Context, svc *basecamp.SearchService, query string, opts *basecamp.SearchOptions, limit int) (*Walk, error) {
	page, err := svc.SearchPage(ctx, query, opts, "")
	if err != nil {
		return nil, err
	}
	walk := &Walk{Results: page.Items}
	if page.TotalCount != nil {
		walk.TotalCount = *page.TotalCount
	}
	seen := map[string]bool{}
	for pageNumber := 2; page.HasNext() && (limit == 0 || len(walk.Results) < limit); pageNumber++ {
		if seen[page.Next] {
			walk.StoppedAt, walk.Reason = pageNumber, Repeated
			break
		}
		if pageNumber > maxPages {
			walk.StoppedAt, walk.Reason = pageNumber, Capped
			break
		}
		seen[page.Next] = true
		next, err := svc.SearchPage(ctx, query, opts, page.Next)
		if err != nil {
			if IsNotFound(err) && (len(page.Items) == 0 || pageNumber > basecampPageCap) {
				walk.StoppedAt, walk.Reason = pageNumber, Refused
				break
			}
			return nil, err
		}
		walk.Results = append(walk.Results, next.Items...)
		page = next
	}
	if limit > 0 && len(walk.Results) > limit {
		walk.Results = walk.Results[:limit]
	}
	return walk, nil
}

// IsNotFound reports whether err is the SDK's typed not-found.
func IsNotFound(err error) bool {
	var sdkErr *basecamp.Error
	return errors.As(err, &sdkErr) && sdkErr.Code == basecamp.CodeNotFound
}
