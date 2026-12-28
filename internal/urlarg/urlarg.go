// Package urlarg reads Basecamp URLs pasted as command arguments.
//
// The resolving is the SDK's: AccountClient.ResolveURL (basecamp-sdk SPEC §25)
// matches a URL against the route table generated from the API spec, offline.
// This package adapts its answer to the Parsed fields the commands branch on,
// and rewrites the few web forms bc3 links to that the route table does not
// carry (see rewrites below).
package urlarg

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

// rewrite is a web form bc3 links to whose path the SDK's route table does not
// carry, rewritten to the path of the item it names.
type rewrite struct {
	re   *regexp.Regexp
	repl string
}

// rewrites run on the path before resolving, in order:
//   - an item's edit page, {item}/edit, and the edit pages under an item
//     ({item}/dates/edit, {item}/compositions/edit), which name the item;
//   - the sidebar form my/sidebar/circles/{ping}, which Basecamp links to for
//     the same Ping;
//   - a child nested under its parent, which bc3 also serves at top level;
//   - an upload's download and preview links, which bc3 links to a version
//     even when it is the latest (a download's filename, which may be all
//     digits, goes with them). Production serves these from its storage and
//     preview hosts, which are not Basecamp's app origins and are refused; a
//     local bc3 serves them on its own host, the configured one;
//   - inbox_replies/{id} (a forward's reply, without its forward),
//     journals/{id}, journal_entries/{id}, boardsets/{id} and card_tables/wormholes/{id}, items bc3 links to
//     that the resolver has no read for, so each is read as the recording;
//   - buckets/{id}, a project's bucket, which is the project;
//   - a recording's subscription_url, comments_url and boosts_url, which bc3
//     gives in every recording's JSON (api/recordings/_recording.json.jbuilder)
//     and which name that recording's subscription, comments and boosts: read
//     as the recording, so the commands that act on them get its ID.
var rewrites = []rewrite{
	{regexp.MustCompile(`(/uploads/\d+)(?:/versions/\d+)?/download/.+$`), "${1}"},
	{regexp.MustCompile(`(/uploads/\d+)/versions/\d+/representations/[^/]+$`), "${1}"},
	{regexp.MustCompile(`(/\d+)(?:/[a-z_]+)?/edit$`), "${1}"},
	{regexp.MustCompile(`^(/\d+)/my/sidebar(/circles/\d+(?:@\d+)?)$`), "${1}${2}"},
	{regexp.MustCompile(`/vaults/\d+(/(?:vaults|documents|google_documents|cloud_files|uploads)/\d+(?:\.json)?)$`), "${1}"},
	{regexp.MustCompile(`/todolists/\d+(/todos/\d+(?:\.json)?)$`), "${1}"},
	{regexp.MustCompile(`/questionnaires/\d+(/questions/\d+(?:\.json)?)$`), "${1}"},
	{regexp.MustCompile(`/(?:inbox_replies|journals|journal_entries|boardsets|card_tables/wormholes)(/\d+(?:\.json)?)$`), "/recordings${1}"},
	{regexp.MustCompile(`^(/\d+)/buckets(/\d+)$`), "${1}/projects${2}"},
	{regexp.MustCompile(`(/recordings/\d+)/(?:subscription|comments|boosts)\.json$`), "${1}"},
}

// circlesAtRe is the Ping-line form circles/{ping}@{line}. The SDK resolves it
// as GetRecording of the line in bucket {ping}, the same answer it gives
// buckets/{ping}/recordings/{line}; the commands need to know it is a Ping's.
var circlesAtRe = regexp.MustCompile(`^/\d+/circles/\d+@\d+$`)

// accountRe is the account slug a path starts with.
var accountRe = regexp.MustCompile(`^/(\d+)(?:/|$)`)

type noToken struct{}

func (noToken) AccessToken(context.Context) (string, error) { return "", nil }

// resolver is an offline client: ResolveURL sends nothing, so it needs no
// token. Its base URL gives the production origin family (3.basecamp.com,
// app.basecamp.com, 3.basecampapi.com, api.basecamp.com).
var resolver = basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, noToken{})

// Parsed represents components extracted from a Basecamp URL.
type Parsed struct {
	AccountID      string // the URL's account slug, as bc3 writes it: at least seven digits, zero-padded
	ProjectID      string // BucketID in Basecamp terminology
	Type           string // e.g., "todos", "messages", "cards"
	RecordingID    string
	CampfireID     string // parent campfire ID for chat-line URLs (chats/{campfireId}/lines/{lineId})
	ForwardID      string // parent forward for nested inbox reply URLs
	PingID         string // the Ping (a Circle bucket) named by circles/{pingId} and circles/{pingId}@{lineId} URLs
	CommentID      string // the recording a #__recording_{id} fragment names
	OccurrenceDate string // YYYYMMDD from schedule_entries/{id}/occurrences/{date} URLs
}

// RefusalError reports a URL that does not name one item: not a Basecamp URL, a
// malformed one, or a Basecamp page the route table has no read for (a list,
// a report, an account's home, an edit page).
type RefusalError struct {
	URL     string
	Outcome basecamp.ResolveOutcome
}

func (e *RefusalError) Error() string {
	switch e.Outcome {
	case basecamp.ResolvedForeign:
		return "refusing a URL on an untrusted host: expected a 3.basecamp.com or app.basecamp.com URL, or one on the configured base URL's host"
	case basecamp.ResolvedInvalid:
		return "not a well-formed Basecamp URL"
	default:
		return "this URL points to a list or a page, not an individual item"
	}
}

// Hint is what to do instead.
func (e *RefusalError) Hint() string {
	if e.Outcome == basecamp.ResolvedUnrecognized {
		return "Paste the URL of a specific item instead, or pass its ID"
	}
	return "Paste a URL from your Basecamp account, or pass the item's ID"
}

// IsURL reports whether the input is an absolute http or https URL. Whether
// it names a Basecamp item is Resolve's question; a URL that does not is
// refused there, not read as an ID or a name.
func IsURL(input string) bool {
	return urlRe.MatchString(strings.TrimSpace(input))
}

// urlRe is an absolute http or https URL, read by its scheme alone, before
// the URL is parsed: one that does not parse (a stray % in its fragment, no
// host) is still a URL, and Resolve refuses it.
var urlRe = regexp.MustCompile(`(?i)^https?://`)

// Resolve reads a URL through the SDK's resolver. It returns nil and no error
// for input that is not a URL, and a *RefusalError for a URL that names no single
// item the route table knows.
//
// The account is the URL's own: Resolve has no client, so a URL from another
// of the user's accounts resolves here, and the commands that act on the
// configured account check AccountID themselves. The slug must be written as
// bc3 writes it (AccountSlug's %07d), so AccountID is the slug as pasted.
//
// The origins are the ones Basecamp writes its URLs on: the production family
// (3.basecamp.com, app.basecamp.com and their API hosts) and the configured
// base URL's origin (TrustBaseURL), given to the SDK as WithOrigins. Any other
// host, localhost included unless it is the configured one, is refused.
func Resolve(input string) (*Parsed, error) {
	return resolve(input, false)
}

// ResolveServerURL resolves a URL Basecamp itself returned (a wormhole's
// destination, an occurrence's url), trusting its own origin whatever it is,
// since only its path is read. Never pass it a URL a person typed.
func ResolveServerURL(input string) (*Parsed, error) {
	return resolve(input, true)
}

// configuredOrigin is the configured base URL's origin as WithOrigins takes
// it, or "" when there is none or the SDK refuses it.
var configuredOrigin atomic.Value // string

// TrustBaseURL makes URLs on the configured base URL's origin (a staging, beta
// or local bc3) resolve as Basecamp's. An origin the SDK will not take (an IPv6
// literal, plain http off localhost) trusts nothing more: URLs on it are
// refused as foreign, and the production family still resolves.
func TrustBaseURL(baseURL string) {
	origin := originOf(baseURL)
	if origin != "" {
		if _, err := resolver.ForAccount("1234567").ResolveURL(standInURL, basecamp.WithOrigins(origin)); err != nil {
			origin = ""
		}
	}
	configuredOrigin.Store(origin)
}

// standInURL is a URL TrustBaseURL resolves only to learn whether the SDK
// takes an origin.
const standInURL = "https://3.basecamp.com/1234567"

// originOf is a URL's scheme and authority (without any userinfo), or "" for
// a string that is not an absolute http or https URL.
func originOf(raw string) string {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(raw), "://")
	if !ok || !urlRe.MatchString(raw) {
		return ""
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i != -1 {
		authority = rest[:i]
	}
	if i := strings.LastIndexByte(authority, '@'); i != -1 {
		authority = authority[i+1:]
	}
	if authority == "" {
		return ""
	}
	return strings.ToLower(scheme) + "://" + authority
}

func resolve(input string, trustOwnOrigin bool) (*Parsed, error) {
	input = strings.TrimSpace(input)
	if !IsURL(input) {
		return nil, nil
	}
	raw, circlesAt := rewritePath(input)
	slug := "0"
	if u, err := url.Parse(raw); err == nil {
		if m := accountRe.FindStringSubmatch(u.EscapedPath()); m != nil {
			slug = m[1]
		}
	}
	var origins []string
	if o, _ := configuredOrigin.Load().(string); o != "" {
		origins = append(origins, o)
	}
	if trustOwnOrigin {
		if o := originOf(input); o != "" {
			origins = append(origins, o)
		}
	}
	res, err := resolver.ForAccount(slug).ResolveURL(raw, basecamp.WithOrigins(origins...))
	if err != nil {
		return nil, &RefusalError{URL: input, Outcome: basecamp.ResolvedForeign}
	}
	if res.Outcome != basecamp.ResolvedResource || res.Resource == nil {
		return nil, &RefusalError{URL: input, Outcome: res.Outcome}
	}
	// bc3 writes an account slug as %07d: an extra leading zero is a spelling
	// it never writes, refused rather than carried beside the canonical one.
	if res.AccountID != slug {
		return nil, &RefusalError{URL: input, Outcome: basecamp.ResolvedInvalid}
	}
	p, ok := fromRef(res, circlesAt)
	if !ok {
		return nil, &RefusalError{URL: input, Outcome: basecamp.ResolvedUnrecognized}
	}
	return p, nil
}

// Parse is Resolve without the refusal's reason: nil for anything that does
// not name one item.
func Parse(input string) *Parsed {
	p, _ := Resolve(input)
	return p
}

// rewritePath applies the rewrites to the URL's path, drops one trailing
// slash (Rails routes /todos/1/ as /todos/1), and reports whether the path is
// the Ping-line form.
func rewritePath(input string) (string, bool) {
	u, err := url.Parse(input)
	if err != nil {
		return input, false
	}
	path := u.EscapedPath()
	rewritten := strings.TrimSuffix(path, "/")
	for _, rw := range rewrites {
		rewritten = rw.re.ReplaceAllString(rewritten, rw.repl)
	}
	// A hill chart's progress updates link to one update as
	// todosets/{id}/hills/versions#__recording_{id}; the fragment names the
	// update, which is read as the recording, as show read it before.
	permalink := false
	if m := recordingFragmentRe.FindStringSubmatch(u.EscapedFragment()); m != nil && hillVersionsRe.MatchString(rewritten) {
		rewritten = hillVersionsRe.ReplaceAllString(rewritten, "/recordings/"+m[1])
		permalink = true
	}
	circlesAt := circlesAtRe.MatchString(rewritten)
	if rewritten == path {
		return input, circlesAt
	}
	// Splice the path back between the authority and the query or fragment.
	authority := strings.Index(input, "://") + len("://")
	start := authority + strings.IndexAny(input[authority:], "/?#")
	if start < authority {
		return input, circlesAt
	}
	end := len(input)
	if i := strings.IndexAny(input[start:], "?#"); i != -1 {
		end = start + i
	}
	rest := input[end:]
	if permalink {
		rest, _, _ = strings.Cut(rest, "#")
	}
	return input[:start] + rewritten + rest, circlesAt
}

// hillVersionsRe is a hill chart's list of progress updates.
var hillVersionsRe = regexp.MustCompile(`/todosets/\d+/hills/versions$`)

// recordingFragmentRe is the fragment bc3 links a recording by.
var recordingFragmentRe = regexp.MustCompile(`^__recording_(\d+)$`)

// kindTypes maps each resource kind to the Type the commands branch on: the
// path segment that names it, as the previous parser reported it.
var kindTypes = map[basecamp.ResourceKind]string{
	basecamp.ResourceKindBoost:                   "boosts",
	basecamp.ResourceKindCalendar:                "calendars",
	basecamp.ResourceKindCampfire:                "chats",
	basecamp.ResourceKindCampfireLine:            "lines",
	basecamp.ResourceKindCard:                    "cards",
	basecamp.ResourceKindCardColumn:              "columns",
	basecamp.ResourceKindCardStep:                "steps",
	basecamp.ResourceKindCardTable:               "card_tables",
	basecamp.ResourceKindChatbot:                 "integrations",
	basecamp.ResourceKindClientApproval:          "approvals",
	basecamp.ResourceKindClientCorrespondence:    "correspondences",
	basecamp.ResourceKindClientReply:             "replies",
	basecamp.ResourceKindCloudFile:               "cloud_files",
	basecamp.ResourceKindComment:                 "comments",
	basecamp.ResourceKindDocument:                "documents",
	basecamp.ResourceKindDoor:                    "doors",
	basecamp.ResourceKindFiling:                  "filings",
	basecamp.ResourceKindFolder:                  "stacks",
	basecamp.ResourceKindGaugeNeedle:             "needles",
	basecamp.ResourceKindGoogleDocument:          "google_documents",
	basecamp.ResourceKindHillChartVersion:        "versions",
	basecamp.ResourceKindInbox:                   "inboxes",
	basecamp.ResourceKindInboxForward:            "inbox_forwards",
	basecamp.ResourceKindInboxForwardReply:       "replies",
	basecamp.ResourceKindMessage:                 "messages",
	basecamp.ResourceKindMessageBoard:            "message_boards",
	basecamp.ResourceKindMessageType:             "categories",
	basecamp.ResourceKindPerson:                  "people",
	basecamp.ResourceKindPing:                    "circles",
	basecamp.ResourceKindProject:                 "project",
	basecamp.ResourceKindProjectConstruction:     "project_constructions",
	basecamp.ResourceKindQuestion:                "questions",
	basecamp.ResourceKindQuestionAnswer:          "question_answers",
	basecamp.ResourceKindQuestionnaire:           "questionnaires",
	basecamp.ResourceKindRecording:               "recordings",
	basecamp.ResourceKindSchedule:                "schedules",
	basecamp.ResourceKindScheduleEntry:           "schedule_entries",
	basecamp.ResourceKindScheduleEntryOccurrence: "schedule_entries",
	basecamp.ResourceKindSubtask:                 "subtasks",
	basecamp.ResourceKindTemplate:                "templates",
	basecamp.ResourceKindTemplateLibraryCopy:     "copies",
	basecamp.ResourceKindTemplatification:        "templatifications",
	basecamp.ResourceKindTimesheetEntry:          "timesheet_entries",
	basecamp.ResourceKindTodo:                    "todos",
	basecamp.ResourceKindTodolistOrGroup:         "todolists",
	basecamp.ResourceKindTodoset:                 "todosets",
	basecamp.ResourceKindTool:                    "tools",
	basecamp.ResourceKindUpload:                  "uploads",
	basecamp.ResourceKindVault:                   "vaults",
	basecamp.ResourceKindWebhook:                 "webhooks",
}

// fromRef adapts a resolved resource to Parsed. A kind with no Type is
// refused rather than guessed: a new route in the SDK must be mapped here
// before the commands act on it.
func fromRef(res basecamp.ResolvedURL, circlesAt bool) (*Parsed, bool) {
	ref := res.Resource
	typ, ok := kindTypes[ref.Kind]
	if !ok {
		return nil, false
	}
	p := &Parsed{AccountID: res.AccountID, Type: typ}
	if ref.BucketID != nil {
		p.ProjectID = id(*ref.BucketID)
	}
	// The item's own id is its last integer label; the date of an occurrence
	// follows its entry's id.
	for _, param := range ref.Params {
		if param.Date == "" {
			p.RecordingID = id(param.ID)
		}
	}
	if d, ok := ref.Date("date"); ok {
		p.OccurrenceDate = strings.ReplaceAll(d, "-", "")
	}
	if v, ok := ref.ID("campfireId"); ok {
		p.CampfireID = id(v)
	}
	if v, ok := ref.ID("forwardId"); ok && ref.Kind == basecamp.ResourceKindInboxForwardReply {
		p.ForwardID = id(v)
	}
	if ref.Anchor != nil {
		p.CommentID = id(*ref.Anchor)
	}
	switch {
	case ref.Kind == basecamp.ResourceKindProject:
		p.ProjectID, p.RecordingID = p.RecordingID, ""
	case ref.Kind == basecamp.ResourceKindPing:
		p.PingID = p.RecordingID
	case circlesAt && ref.Kind == basecamp.ResourceKindRecording:
		// A Ping is its own bucket, so the line's bucket is the Ping; the
		// Campfire is not in the URL.
		p.Type, p.PingID = "lines", p.ProjectID
	}
	return p, true
}

func id(v int64) string { return strconv.FormatInt(v, 10) }

// OccurrenceError reports a URL that names one occurrence of a recurring
// schedule entry. The occurrence is a recording of its own and the API cannot
// change it, so the extractors refuse the URL rather than return the entry's
// ID, which would act on the whole series.
type OccurrenceError struct {
	EntryID string
	Date    string
	URL     string // the occurrence's URL, without any comment fragment
}

func (e *OccurrenceError) Error() string {
	return "the URL names one occurrence of a recurring event"
}

// recording returns the URL's recording ID, or an *OccurrenceError when the
// URL names an occurrence of that recording.
func (p *Parsed) recording(input string) (string, error) {
	if p.OccurrenceDate != "" {
		url, _, _ := strings.Cut(input, "#")
		return "", &OccurrenceError{EntryID: p.RecordingID, Date: p.OccurrenceDate, URL: url}
	}
	return p.RecordingID, nil
}

// ExtractID extracts the primary ID from an argument: a URL's recording.
// Anything that is not a URL is returned as it is (an ID or a name); a URL that
// names no recording, a project's among them, is refused, so a project ID is
// never taken for a recording's.
func ExtractID(arg string) (string, error) {
	parsed, err := Resolve(arg)
	switch {
	case err != nil:
		return "", err
	case parsed == nil:
		return arg, nil
	case parsed.RecordingID != "":
		return parsed.recording(arg)
	default:
		return "", &RefusalError{URL: arg, Outcome: basecamp.ResolvedUnrecognized}
	}
}

// lineupMarkerRe is a Lineup marker's path. Markers are account-level and
// not recordings, so the SDK's resolver carries no route for them; bc3 serves
// them under lineup/markers (edit pages included), and the CLI has always
// taken the my/ form too.
var lineupMarkerRe = regexp.MustCompile(`^/(\d+)/(?:my/)?lineup/markers/(\d+)(?:/edit)?(?:\.json)?/?$`)

// ExtractLineupMarkerID is ExtractID for a Lineup marker: an ID as it is, or
// a marker URL on an origin the resolver accepts, with the account slug as
// bc3 writes it. Any other URL goes to ExtractID and is refused as usual.
func ExtractLineupMarkerID(arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if !IsURL(arg) {
		return ExtractID(arg)
	}
	u, err := url.Parse(arg)
	if err != nil {
		return ExtractID(arg)
	}
	m := lineupMarkerRe.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return ExtractID(arg)
	}
	// The origin and the slug get the resolver's own checks, on a stand-in
	// item in the same URL: only the path changes, so a URL the resolver
	// refuses (a foreign or missing host) is refused here too.
	standIn := *u
	standIn.Path, standIn.RawPath = "/"+m[1]+"/buckets/1/todos/1", ""
	standIn.RawQuery, standIn.Fragment, standIn.RawFragment = "", "", ""
	parsed, err := Resolve(standIn.String())
	if err != nil {
		var refusal *RefusalError
		if errors.As(err, &refusal) {
			return "", &RefusalError{URL: arg, Outcome: refusal.Outcome}
		}
		return "", err
	}
	if parsed == nil {
		return "", &RefusalError{URL: arg, Outcome: basecamp.ResolvedInvalid}
	}
	return m[2], nil
}

// ExtractProjectID extracts the project (bucket) ID from an argument.
// If the argument is a Basecamp URL, extracts the bucket ID.
// Otherwise, returns the argument as-is.
func ExtractProjectID(arg string) string {
	if parsed := Parse(arg); parsed != nil && parsed.ProjectID != "" {
		return parsed.ProjectID
	}
	return arg
}

// ExtractWithProject extracts both the recording ID and project ID from an argument.
// Returns (recordingID, projectID). If projectID is empty, it wasn't in the URL.
func ExtractWithProject(arg string) (recordingID, projectID string, err error) {
	parsed, err := Resolve(arg)
	if err != nil {
		return "", "", err
	}
	if parsed != nil {
		recordingID, err = parsed.recording(arg)
		return recordingID, parsed.ProjectID, err
	}
	return arg, "", nil
}

// ExtractCommentWithProject extracts a comment ID and project ID from an argument.
// For URLs with a fragment (e.g., #__recording_789), returns the comment ID.
// For URLs without a fragment, returns the recording ID (same as ExtractWithProject).
// Returns (commentOrRecordingID, projectID).
func ExtractCommentWithProject(arg string) (id, projectID string, err error) {
	parsed, err := Resolve(arg)
	if err != nil {
		return "", "", err
	}
	if parsed != nil {
		// Prefer comment ID from fragment when present
		if parsed.CommentID != "" {
			return parsed.CommentID, parsed.ProjectID, nil
		}
		id, err = parsed.recording(arg)
		return id, parsed.ProjectID, err
	}
	return arg, "", nil
}

// ExtractIDs extracts IDs from multiple arguments, handling URLs and
// comma-separated values (e.g. "123,456,789"). One occurrence URL or refused
// URL refuses them all, before the caller acts on any.
func ExtractIDs(args []string) ([]string, error) {
	var result []string
	for _, arg := range args {
		for part := range strings.SplitSeq(arg, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := ExtractID(part)
			if err != nil {
				return nil, err
			}
			result = append(result, id)
		}
	}
	return result, nil
}
