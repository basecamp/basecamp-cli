package data

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

var hubNow = time.Now

// Hub is the central data coordinator providing typed, realm-scoped pool access.
//
// Hub manages three realm tiers:
//   - Global: app lifetime (identity, account list)
//   - Account: active account session (projects, people)
//   - Project: active project context (schedule, chat, messages, etc.)
//
// Typed pool accessors return realm-scoped pools whose lifecycle is automatic:
// project pools are torn down on LeaveProject/EnsureProject(different),
// account pools on SwitchAccount, global pools on Shutdown.
type Hub struct {
	mu              sync.RWMutex
	global          *Realm
	account         *Realm // nil when no account selected
	project         *Realm // nil when not in a project
	accountID       string // tracks which account the realm belongs to
	projectID       int64  // tracks which project the realm belongs to
	terminalFocused bool   // persisted so new realms/pools inherit the state
	idle            bool   // persisted so new realms/pools inherit the state
	multi           *MultiStore
	metrics         *PoolMetrics
	roomStore       *RoomStore                     // optional; filters BonfireRooms when non-nil
	recentProjects  func(accountID string) []int64 // optional; returns recent project IDs scoped to one account
	cache           *PoolCache
}

// NewHub creates a Hub with a global realm and the given dependencies.
// cacheDir may be empty to disable persistent caching.
func NewHub(multi *MultiStore, cacheDir string) *Hub {
	var poolCacheDir string
	if cacheDir != "" {
		poolCacheDir = filepath.Join(cacheDir, "pools")
	}
	return &Hub{
		global:          NewRealm("global", context.Background()),
		terminalFocused: true,
		multi:           multi,
		metrics:         NewPoolMetrics(),
		cache:           NewPoolCache(poolCacheDir),
	}
}

// Metrics returns the pool metrics collector.
func (h *Hub) Metrics() *PoolMetrics { return h.metrics }

// SetRoomStore configures the RoomStore used to filter BonfireRooms/BonfireDigest.
func (h *Hub) SetRoomStore(rs *RoomStore) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.roomStore = rs
}

// SetRecentProjects configures a function that returns recently visited project IDs
// scoped to a single account. Used by BonfireRooms as a fallback when an account
// has no bookmarked projects.
func (h *Hub) SetRecentProjects(fn func(accountID string) []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recentProjects = fn
}

// Global returns the app-lifetime realm.
func (h *Hub) Global() *Realm {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.global
}

// Account returns the active account realm, or nil.
func (h *Hub) Account() *Realm {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.account
}

// Project returns the active project realm, or nil.
func (h *Hub) Project() *Realm {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.project
}

// MultiStore returns the cross-account SDK access layer.
func (h *Hub) MultiStore() *MultiStore { return h.multi }

// EnsureAccount returns the account realm, creating one if needed.
// If called with a different accountID than the current realm, the old
// realm is torn down (along with any project realm) and a fresh one created.
func (h *Hub) EnsureAccount(accountID string) *Realm {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.account != nil && h.accountID == accountID {
		return h.account
	}
	// Different ID (or first call) — teardown old realms and create fresh.
	if h.project != nil {
		h.project.Teardown()
		h.project = nil
		h.projectID = 0
	}
	if h.account != nil {
		h.account.Teardown()
	}
	h.accountID = accountID
	h.account = h.newRealm("account:" + accountID)
	return h.account
}

// SwitchAccount tears down the project and account realms, then creates
// a fresh account realm. Replaces the store.Clear() + router.Reset()
// sledgehammer with targeted realm teardown.
func (h *Hub) SwitchAccount(accountID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.project != nil {
		h.project.Teardown()
		h.project = nil
		h.projectID = 0
	}
	if h.account != nil {
		h.account.Teardown()
	}
	h.accountID = accountID
	h.account = h.newRealm("account:" + accountID)
}

// EnsureProject returns the project realm, creating one if needed.
// If called with a different projectID than the current realm, the old
// realm is torn down and a fresh one created.
func (h *Hub) EnsureProject(projectID int64) *Realm {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.project != nil && h.projectID == projectID {
		return h.project
	}
	if h.project != nil {
		h.project.Teardown()
	}
	h.projectID = projectID
	parent := h.global.Context()
	if h.account != nil {
		parent = h.account.Context()
	}
	h.project = h.inheritState(NewRealm(fmt.Sprintf("project:%d", projectID), parent))
	return h.project
}

// LeaveProject tears down the project realm.
func (h *Hub) LeaveProject() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.project != nil {
		h.project.Teardown()
		h.project = nil
		h.projectID = 0
	}
}

// newRealm creates a realm parented to global, inheriting terminal focus
// and idle state. Must be called with h.mu held.
func (h *Hub) newRealm(name string) *Realm {
	return h.inheritState(NewRealm(name, h.global.Context()))
}

// inheritState passes the hub's terminal focus and idle state to a new realm.
// Must be called with h.mu held.
func (h *Hub) inheritState(r *Realm) *Realm {
	if !h.terminalFocused {
		r.SetTerminalFocused(false)
	}
	if h.idle {
		r.SetIdle(true)
	}
	return r
}

// SetTerminalFocused propagates terminal focus state to all active realms.
// When the terminal window loses OS focus, poll intervals are extended
// to reduce unnecessary background network activity.
func (h *Hub) SetTerminalFocused(focused bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.terminalFocused = focused
	h.global.SetTerminalFocused(focused)
	if h.account != nil {
		h.account.SetTerminalFocused(focused)
	}
	if h.project != nil {
		h.project.SetTerminalFocused(focused)
	}
}

// SetIdle propagates idle state to all active realms. While nobody is using
// the TUI, poll intervals stretch to at least IdlePollInterval.
func (h *Hub) SetIdle(idle bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.idle = idle
	h.global.SetIdle(idle)
	if h.account != nil {
		h.account.SetIdle(idle)
	}
	if h.project != nil {
		h.project.SetIdle(idle)
	}
}

// Shutdown tears down all realms. Call on program exit.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.project != nil {
		h.project.Teardown()
		h.project = nil
		h.projectID = 0
	}
	if h.account != nil {
		h.account.Teardown()
		h.account = nil
		h.accountID = ""
	}
	h.global.Teardown()
}

// -- Context helpers

// ProjectContext returns the project realm's context, or the account/global
// context as fallback. Views should pass this to pool Fetch calls for
// project-scoped data so that LeaveProject cancels in-flight fetches.
func (h *Hub) ProjectContext() context.Context {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.project != nil {
		return h.project.Context()
	}
	if h.account != nil {
		return h.account.Context()
	}
	return h.global.Context()
}

// AccountContext returns the account realm's context, or the global context
// as fallback. Views should pass this to pool Fetch calls for account-scoped
// data so that SwitchAccount cancels in-flight fetches.
func (h *Hub) AccountContext() context.Context {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.account != nil {
		return h.account.Context()
	}
	return h.global.Context()
}

// -- Typed pool accessors

// accountClient returns the SDK client for the Hub's current account.
// Safe to call from FetchFunc goroutines.
func (h *Hub) accountClient() *basecamp.AccountClient {
	h.mu.RLock()
	id := h.accountID
	h.mu.RUnlock()
	return h.multi.ClientFor(id)
}

// ScheduleEntries returns a project-scoped pool of schedule entries.
func (h *Hub) ScheduleEntries(projectID, scheduleID int64) *Pool[[]ScheduleEntryInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("schedule-entries:%d:%d", projectID, scheduleID)
	p := RealmPool(realm, key, func() *Pool[[]ScheduleEntryInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]ScheduleEntryInfo, error) {
			client := h.accountClient()
			result, err := client.Schedules().ListEntries(ctx, scheduleID, &basecamp.ScheduleEntryListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]ScheduleEntryInfo, 0, len(result.Entries))
			for _, e := range result.Entries {
				title := e.Summary
				if title == "" {
					title = e.Title
				}
				names := make([]string, 0, len(e.Participants))
				for _, p := range e.Participants {
					names = append(names, p.Name)
				}
				startsAt := e.StartsAt.Format("Jan 2, 2006")
				endsAt := e.EndsAt.Format("Jan 2, 2006")
				if !e.AllDay {
					startsAt = e.StartsAt.Format("Jan 2 3:04pm")
					endsAt = e.EndsAt.Format("Jan 2 3:04pm")
				}
				infos = append(infos, ScheduleEntryInfo{
					ID:           e.ID,
					Summary:      title,
					StartsAt:     startsAt,
					EndsAt:       endsAt,
					AllDay:       e.AllDay,
					Participants: names,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Checkins returns a project-scoped pool of check-in questions.
func (h *Hub) Checkins(projectID, questionnaireID int64) *Pool[[]CheckinQuestionInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("checkins:%d:%d", projectID, questionnaireID)
	p := RealmPool(realm, key, func() *Pool[[]CheckinQuestionInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]CheckinQuestionInfo, error) {
			client := h.accountClient()
			result, err := client.Checkins().ListQuestions(ctx, questionnaireID, &basecamp.QuestionListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]CheckinQuestionInfo, 0, len(result.Questions))
			for _, q := range result.Questions {
				freq := ""
				if q.Schedule != nil {
					freq = q.Schedule.Frequency
				}
				infos = append(infos, CheckinQuestionInfo{
					ID:           q.ID,
					Title:        q.Title,
					Paused:       q.Paused,
					AnswersCount: q.AnswersCount,
					Frequency:    freq,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// CheckinAnswers returns a project-scoped pool of answers for a specific check-in question.
func (h *Hub) CheckinAnswers(projectID, questionID int64) *Pool[[]CheckinAnswerInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("checkin-answers:%d:%d", projectID, questionID)
	p := RealmPool(realm, key, func() *Pool[[]CheckinAnswerInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]CheckinAnswerInfo, error) {
			client := h.accountClient()
			result, err := client.Checkins().ListAnswers(ctx, questionID, nil)
			if err != nil {
				return nil, err
			}
			infos := make([]CheckinAnswerInfo, 0, len(result.Answers))
			for _, a := range result.Answers {
				infos = append(infos, CheckinAnswerInfo{
					ID:            a.ID,
					Creator:       personName(a.Creator),
					CreatedAt:     a.CreatedAt,
					Content:       a.Content,
					GroupOn:       a.GroupOn,
					CommentsCount: a.CommentsCount,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// DocsFiles returns a project-scoped pool of vault items (folders, documents, uploads).
func (h *Hub) DocsFiles(projectID, vaultID int64) *Pool[[]DocsFilesItemInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("docsfiles:%d:%d", projectID, vaultID)
	p := RealmPool(realm, key, func() *Pool[[]DocsFilesItemInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]DocsFilesItemInfo, error) {
			client := h.accountClient()
			var allItems []DocsFilesItemInfo

			// Fetch folders (sub-vaults)
			foldersResult, err := client.Vaults().List(ctx, vaultID, nil)
			if err == nil {
				for _, f := range foldersResult.Vaults {
					creator := personName(f.Creator)
					allItems = append(allItems, DocsFilesItemInfo{
						ID:           f.ID,
						Title:        f.Title,
						Type:         "Folder",
						CreatedAt:    f.CreatedAt.Format("Jan 2, 2006"),
						Creator:      creator,
						VaultsCount:  f.VaultsCount,
						DocsCount:    f.DocumentsCount,
						UploadsCount: f.UploadsCount,
					})
				}
			}

			// Fetch documents
			docsResult, docErr := client.Documents().List(ctx, vaultID, nil)
			if docErr == nil {
				for _, d := range docsResult.Documents {
					creator := personName(d.Creator)
					allItems = append(allItems, DocsFilesItemInfo{
						ID:        d.ID,
						Title:     d.Title,
						Type:      "Document",
						CreatedAt: d.CreatedAt.Format("Jan 2, 2006"),
						Creator:   creator,
					})
				}
			}

			// Fetch uploads
			uploadsResult, uploadErr := client.Uploads().List(ctx, vaultID, nil)
			if uploadErr == nil {
				for _, u := range uploadsResult.Uploads {
					creator := personName(u.Creator)
					title := u.Filename
					if title == "" {
						title = u.Title
					}
					allItems = append(allItems, DocsFilesItemInfo{
						ID:        u.ID,
						Title:     title,
						Type:      "Upload",
						CreatedAt: u.CreatedAt.Format("Jan 2, 2006"),
						Creator:   creator,
					})
				}
			}

			// If all three failed, report the last error encountered
			if len(allItems) == 0 {
				if uploadErr != nil {
					return nil, uploadErr
				}
				if docErr != nil {
					return nil, docErr
				}
				if err != nil {
					return nil, err
				}
			}

			return allItems, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// People returns an account-scoped pool of people in the current account.
// Panics if no account realm is active — callers must EnsureAccount first.
func (h *Hub) People() *Pool[[]PersonInfo] {
	h.mu.RLock()
	realm := h.account
	id := h.accountID
	h.mu.RUnlock()
	if realm == nil {
		panic(fmt.Sprintf("Hub.People() called without active account realm (accountID=%q); call EnsureAccount first", id))
	}
	key := fmt.Sprintf("people:%s", id)
	p := RealmPool(realm, key, func() *Pool[[]PersonInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]PersonInfo, error) {
			client := h.accountClient()
			result, err := client.People().List(ctx, &basecamp.PeopleListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]PersonInfo, 0, len(result.People))
			for _, pp := range result.People {
				var company string
				if pp.Company != nil {
					company = pp.Company.Name
				}
				infos = append(infos, PersonInfo{
					ID:         pp.ID,
					Name:       pp.Name,
					Email:      pp.EmailAddress,
					Title:      pp.Title,
					Admin:      pp.Admin,
					Owner:      pp.Owner,
					Client:     basecamp.Deref(pp.Client),
					PersonType: pp.PersonableType,
					Company:    company,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Todolists returns a project-scoped pool of todolists.
func (h *Hub) Todolists(projectID, todosetID int64) *Pool[[]TodolistInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("todolists:%d:%d", projectID, todosetID)
	p := RealmPool(realm, key, func() *Pool[[]TodolistInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]TodolistInfo, error) {
			client := h.accountClient()
			result, err := client.Todolists().List(ctx, todosetID, &basecamp.TodolistListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]TodolistInfo, 0, len(result.Todolists))
			for _, tl := range result.Todolists {
				infos = append(infos, TodolistInfo{
					ID:             tl.ID,
					Title:          tl.Title,
					CompletedRatio: tl.CompletedRatio,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Todos returns a project-scoped MutatingPool of todos for a specific todolist.
// The MutatingPool supports optimistic todo completion via TodoCompleteMutation.
func (h *Hub) Todos(projectID, todolistID int64) *MutatingPool[[]TodoInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("todos:%d:%d", projectID, todolistID)
	mp := RealmPool(realm, key, func() *MutatingPool[[]TodoInfo] {
		return NewMutatingPool(key, PoolConfig{}, func(ctx context.Context) ([]TodoInfo, error) {
			client := h.accountClient()
			result, err := client.Todos().List(ctx, todolistID, &basecamp.TodoListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]TodoInfo, 0, len(result.Todos))
			for _, t := range result.Todos {
				names := make([]string, 0, len(t.Assignees))
				for _, a := range t.Assignees {
					names = append(names, a.Name)
				}
				infos = append(infos, TodoInfo{
					ID:          t.ID,
					Content:     t.Content,
					Description: t.Description,
					Completed:   t.Completed,
					DueOn:       t.DueOn,
					Assignees:   names,
					Position:    t.Position,
					BoostEmbed: BoostEmbed{
						BoostsSummary: BoostSummary{Count: t.BoostsCount},
					},
				})
			}
			return infos, nil
		})
	})
	mp.SetMetrics(h.metrics)
	mp.SetCache(h.cache)
	return mp
}

// CompletedTodos returns a project-scoped Pool of completed todos for a specific todolist.
// Unlike Todos(), this is a plain Pool (not MutatingPool) since un-completing uses
// invalidate+refetch rather than optimistic mutation.
func (h *Hub) CompletedTodos(projectID, todolistID int64) *Pool[[]TodoInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("todos-completed:%d:%d", projectID, todolistID)
	p := RealmPool(realm, key, func() *Pool[[]TodoInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]TodoInfo, error) {
			client := h.accountClient()
			result, err := client.Todos().List(ctx, todolistID, &basecamp.TodoListOptions{Completed: true})
			if err != nil {
				return nil, err
			}
			infos := make([]TodoInfo, 0, len(result.Todos))
			for _, t := range result.Todos {
				names := make([]string, 0, len(t.Assignees))
				for _, a := range t.Assignees {
					names = append(names, a.Name)
				}
				infos = append(infos, TodoInfo{
					ID:          t.ID,
					Content:     t.Content,
					Description: t.Description,
					Completed:   t.Completed,
					DueOn:       t.DueOn,
					Assignees:   names,
					Position:    t.Position,
					BoostEmbed: BoostEmbed{
						BoostsSummary: BoostSummary{Count: t.BoostsCount},
					},
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Cards returns a project-scoped MutatingPool of card columns with their cards.
// The MutatingPool supports optimistic card moves via CardMoveMutation.
// Done and Not Now columns are deferred: metadata only, no card fetching.
func (h *Hub) Cards(projectID, tableID int64) *MutatingPool[[]CardColumnInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("cards:%d:%d", projectID, tableID)
	mp := RealmPool(realm, key, func() *MutatingPool[[]CardColumnInfo] {
		return NewMutatingPool(key, PoolConfig{}, func(ctx context.Context) ([]CardColumnInfo, error) {
			client := h.accountClient()
			cardTable, err := client.CardTables().Get(ctx, tableID)
			if err != nil {
				return nil, err
			}

			columns, jobs := buildCardColumns(cardTable.Lists)

			// Fetch cards in parallel for non-deferred columns
			type fetchResult struct {
				idx   int
				cards []CardInfo
				err   error
			}
			results := make(chan fetchResult, len(jobs))
			for _, job := range jobs {
				go func(j cardFetchJob) {
					listResult, err := client.Cards().List(ctx, j.colID, &basecamp.CardListOptions{})
					if err != nil {
						results <- fetchResult{idx: j.idx, err: fmt.Errorf("loading cards for %q: %w", j.title, err)}
						return
					}
					cards := make([]CardInfo, 0, len(listResult.Cards))
					for _, c := range listResult.Cards {
						cards = append(cards, mapCardInfo(c))
					}
					results <- fetchResult{idx: j.idx, cards: cards}
				}(job)
			}
			for range jobs {
				r := <-results
				if r.err != nil {
					return nil, r.err
				}
				columns[r.idx].Cards = r.cards
				columns[r.idx].CardsCount = len(r.cards)
			}

			return columns, nil
		})
	})
	mp.SetMetrics(h.metrics)
	mp.SetCache(h.cache)
	return mp
}

// cardFetchJob identifies a column whose cards need fetching.
type cardFetchJob struct {
	idx   int
	colID int64
	title string
}

// isColumnDeferred returns true for column types that should not have
// their cards fetched (Done and Not Now columns, which can contain
// hundreds of cards that are never displayed by default).
func isColumnDeferred(colType string) bool {
	return colType == "Kanban::DoneColumn" || colType == "Kanban::NotNowColumn"
}

// buildCardColumns classifies SDK columns into CardColumnInfo entries and
// returns fetch jobs for non-deferred columns. Pure function, no I/O.
func buildCardColumns(lists []basecamp.CardColumn) ([]CardColumnInfo, []cardFetchJob) {
	columns := make([]CardColumnInfo, len(lists))
	var jobs []cardFetchJob
	for i, col := range lists {
		columns[i] = CardColumnInfo{
			ID:         col.ID,
			Title:      col.Title,
			Color:      col.Color,
			Type:       col.Type,
			CardsCount: col.CardsCount,
		}
		if isColumnDeferred(col.Type) {
			columns[i].Deferred = true
		} else {
			jobs = append(jobs, cardFetchJob{idx: i, colID: col.ID, title: col.Title})
		}
	}
	return columns, jobs
}

// mapCardInfo converts an SDK Card to a CardInfo, enriching with step
// progress, completion status, and comment counts.
func mapCardInfo(c basecamp.Card) CardInfo {
	names := make([]string, 0, len(c.Assignees))
	for _, a := range c.Assignees {
		names = append(names, a.Name)
	}
	stepsTotal := len(c.Steps)
	stepsDone := 0
	for _, s := range c.Steps {
		if s.Completed {
			stepsDone++
		}
	}
	// Steps embeds at most 100; the card's own counts cover the rest.
	if c.SubtasksCount > stepsTotal {
		stepsTotal, stepsDone = c.SubtasksCount, c.SubtasksCompletedCount
	}
	return CardInfo{
		ID:            c.ID,
		Title:         c.Title,
		Assignees:     names,
		DueOn:         c.DueOn,
		Position:      c.Position,
		Completed:     c.Completed,
		StepsTotal:    stepsTotal,
		StepsDone:     stepsDone,
		CommentsCount: c.CommentsCount,
		BoostEmbed: BoostEmbed{
			BoostsSummary: BoostSummary{Count: c.BoostsCount},
		},
	}
}

// ChatLines returns a project-scoped pool of chat lines with polling config.
// The pool stores ChatLinesResult (lines, TotalCount and the continuation to
// older lines). A poll reads the first page and merges it (chatLinesPoller),
// and a refresh rereads the whole window (RereadChatWindow); reading older lines (fetchOlderLines) and writes (sendLine) remain
// view-owned.
func (h *Hub) ChatLines(projectID, chatID int64) *Pool[ChatLinesResult] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("chat-lines:%d:%d", projectID, chatID)
	p := RealmPool(realm, key, func() *Pool[ChatLinesResult] {
		poller := &chatLinesPoller{}
		return NewPool(key, PoolConfig{
			FreshTTL: 4 * time.Second, // expire before PollBase fires
			StaleTTL: 5 * time.Minute, // serve stale during re-fetch
			PollBase: 5 * time.Second,
			PollBg:   30 * time.Second,
			PollMax:  2 * time.Minute,
		}, func(ctx context.Context) (ChatLinesResult, error) {
			return poller.poll(ctx, h.accountClient().Campfires(), chatID)
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Messages returns a project-scoped pool of message board posts.
func (h *Hub) Messages(projectID, boardID int64) *Pool[[]MessageInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("messages:%d:%d", projectID, boardID)
	p := RealmPool(realm, key, func() *Pool[[]MessageInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]MessageInfo, error) {
			client := h.accountClient()
			result, err := client.Messages().List(ctx, boardID, &basecamp.MessageListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]MessageInfo, 0, len(result.Messages))
			for _, m := range result.Messages {
				creator := personName(m.Creator)
				category := ""
				if m.Category != nil {
					category = m.Category.Name
				}
				infos = append(infos, MessageInfo{
					ID:        m.ID,
					Subject:   m.Subject,
					Creator:   creator,
					CreatedAt: m.CreatedAt.Format("Jan 2, 2006"),
					Category:  category,
					BoostEmbed: BoostEmbed{
						BoostsSummary: BoostSummary{Count: m.BoostsCount},
					},
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Forwards returns a project-scoped pool of email forwards.
func (h *Hub) Forwards(projectID, inboxID int64) *Pool[[]ForwardInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("forwards:%d:%d", projectID, inboxID)
	p := RealmPool(realm, key, func() *Pool[[]ForwardInfo] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) ([]ForwardInfo, error) {
			client := h.accountClient()
			result, err := client.Forwards().List(ctx, inboxID, &basecamp.ForwardListOptions{})
			if err != nil {
				return nil, err
			}
			infos := make([]ForwardInfo, 0, len(result.Forwards))
			for _, f := range result.Forwards {
				infos = append(infos, ForwardInfo{
					ID:      f.ID,
					Subject: f.Subject,
					From:    f.From,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// ProjectTimeline returns a project-scoped pool of timeline events.
func (h *Hub) ProjectTimeline(projectID int64) *Pool[[]TimelineEventInfo] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("project-timeline:%d", projectID)
	p := RealmPool(realm, key, func() *Pool[[]TimelineEventInfo] {
		return NewPool(key, PoolConfig{
			FreshTTL: 30 * time.Second,
			StaleTTL: 5 * time.Minute,
		}, func(ctx context.Context) ([]TimelineEventInfo, error) {
			client := h.accountClient()
			acct := h.currentAccountInfo()
			result, err := client.Timeline().ProjectTimeline(ctx, projectID, nil)
			if err != nil {
				return nil, err
			}
			infos := make([]TimelineEventInfo, 0, len(result.Events))
			for _, e := range result.Events {
				project := ""
				var pID int64
				if e.Bucket != nil {
					project = e.Bucket.Name
					pID = e.Bucket.ID
				}
				excerpt := e.SummaryExcerpt
				if r := []rune(excerpt); len(r) > 100 {
					excerpt = string(r[:97]) + "…"
				}
				createdAt, createdAtTS := "", int64(0)
				if e.CreatedAt != nil {
					createdAt = e.CreatedAt.Format("Jan 2 3:04pm")
					createdAtTS = e.CreatedAt.Unix()
				}
				infos = append(infos, TimelineEventInfo{
					ID:             e.ID,
					RecordingID:    e.ParentRecordingID,
					CreatedAt:      createdAt,
					CreatedAtTS:    createdAtTS,
					Kind:           e.Kind,
					Action:         e.Action,
					Target:         e.Target,
					Title:          e.Title,
					SummaryExcerpt: excerpt,
					Creator:        personName(e.Creator),
					Project:        project,
					ProjectID:      pID,
					Account:        acct.Name,
					AccountID:      acct.ID,
				})
			}
			return infos, nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// Boosts returns a project-scoped pool of boosts for a recording.
// The pool stores BoostSummary (count + preview) for list item display.
func (h *Hub) Boosts(projectID, recordingID int64) *Pool[BoostSummary] {
	realm := h.EnsureProject(projectID)
	key := fmt.Sprintf("boosts:%d:%d", projectID, recordingID)
	p := RealmPool(realm, key, func() *Pool[BoostSummary] {
		return NewPool(key, PoolConfig{}, func(ctx context.Context) (BoostSummary, error) {
			client := h.accountClient()
			result, err := client.Boosts().ListRecording(ctx, recordingID, nil)
			if err != nil {
				return BoostSummary{}, err
			}
			return mapBoostSummary(result.Boosts), nil
		})
	})
	p.SetMetrics(h.metrics)
	p.SetCache(h.cache)
	return p
}

// CreateBoost creates a new boost on a recording.
// accountID selects which account's client to use; empty means the Hub's current account.
// Returns the created BoostInfo or an error.
func (h *Hub) CreateBoost(ctx context.Context, accountID string, projectID, recordingID int64, content string) (BoostInfo, error) {
	var client *basecamp.AccountClient
	if accountID != "" {
		client = h.multi.ClientFor(accountID)
		if client == nil {
			return BoostInfo{}, fmt.Errorf("no client for account %s", accountID)
		}
	} else {
		client = h.accountClient()
	}
	boost, err := client.Boosts().CreateRecording(ctx, recordingID, content)
	if err != nil {
		return BoostInfo{}, err
	}
	return mapBoostInfo(*boost), nil
}

// DeleteBoost deletes a boost by ID.
func (h *Hub) DeleteBoost(ctx context.Context, projectID, boostID int64) error {
	client := h.accountClient()
	return client.Boosts().Delete(ctx, boostID)
}

// mapBoostSummary converts SDK boosts to a BoostSummary for list display.
func mapBoostSummary(boosts []basecamp.Boost) BoostSummary {
	summary := BoostSummary{
		Count:   len(boosts),
		Preview: make([]BoostPreview, 0, min(len(boosts), 3)), // max 3 preview items
	}
	// Take up to 3 most recent boosts for preview
	start := 0
	if len(boosts) > 3 {
		start = len(boosts) - 3
	}
	for i := start; i < len(boosts); i++ {
		b := boosts[i]
		boosterID := int64(0)
		if b.Booster != nil {
			boosterID = b.Booster.ID
		}
		summary.Preview = append(summary.Preview, BoostPreview{
			Content:   b.Content,
			BoosterID: boosterID,
		})
	}
	return summary
}

// CompleteTodo marks a todo as completed. Uses explicit accountID for
// cross-account mutations from aggregate views (Assignments, Hey).
func (h *Hub) CompleteTodo(ctx context.Context, accountID string, projectID, todoID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Todos().Complete(ctx, todoID)
}

// UncompleteTodo reopens a completed todo.
func (h *Hub) UncompleteTodo(ctx context.Context, accountID string, projectID, todoID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Todos().Uncomplete(ctx, todoID)
}

// TrashRecording moves a recording to the trash. It is for views whose items
// are of a known type that is never a Campfire line; a view that can hold any
// recording uses RemoveRecording.
func (h *Hub) TrashRecording(ctx context.Context, accountID string, projectID, recordingID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Recordings().Trash(ctx, recordingID)
}

// IsCampfireLine reports whether a recording type, as the API gives it, is a
// line in a Campfire, in a project or a Ping: one of bc3's Chat::Lines::*.
func IsCampfireLine(recordingType string) bool {
	return strings.HasPrefix(recordingType, "Chat::Lines::")
}

// RemoveRecording takes a recording away the way its type allows, and says
// whether it deleted it rather than trashing it. A Campfire line is deleted
// through its Campfire, which is how Basecamp removes one: bc3 refuses the
// generic trash route for anything in a Ping (bc3#14171), and on a line in a
// project it would skip the line endpoint's checks on who may delete a line
// and until when. Anything else is trashed.
//
// recordingType is the API's type for the recording, never a view's label
// ("Todo", "Campfire::Line"): a caller with only a label reads the type with
// RecordingKind first. Without one nothing is written, since the confirmation
// the caller showed can't have said which of the two would happen. campfireID
// is a line's Campfire, read from the line in projectID, its bucket, when the
// caller passes 0.
func (h *Hub) RemoveRecording(ctx context.Context, accountID string, projectID, recordingID int64, recordingType string, campfireID int64) (deleted bool, err error) {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return false, fmt.Errorf("no client for account %s", accountID)
	}
	if recordingType == "" {
		return false, fmt.Errorf("can't tell what recording %d is, so it was left alone", recordingID)
	}
	if !IsCampfireLine(recordingType) {
		return false, client.Recordings().Trash(ctx, recordingID)
	}
	if campfireID == 0 {
		if _, campfireID, err = readRecordingKind(ctx, client, projectID, recordingID); err != nil {
			return false, err
		}
	}
	if campfireID == 0 {
		return false, fmt.Errorf("line %d names no Campfire to delete it from", recordingID)
	}
	return true, client.Campfires().DeleteLine(ctx, campfireID, recordingID)
}

// RecordingKind reads a recording's API type and its parent's ID, which for a
// Campfire line is its Campfire, for a caller that knows the recording only by
// a view's label.
func (h *Hub) RecordingKind(ctx context.Context, accountID string, projectID, recordingID int64) (recordingType string, parentID int64, err error) {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return "", 0, fmt.Errorf("no client for account %s", accountID)
	}
	return readRecordingKind(ctx, client, projectID, recordingID)
}

// readRecordingKind reads a recording's API type and its parent's ID, through
// its bucket: bc3 answers the bucket-less /recordings/<id>.json with a 404 for
// some types, such as Kanban::Card.
func readRecordingKind(ctx context.Context, client *basecamp.AccountClient, projectID, recordingID int64) (recordingType string, parentID int64, err error) {
	resp, err := client.Get(ctx, fmt.Sprintf("/buckets/%d/recordings/%d.json", projectID, recordingID))
	if err != nil {
		return "", 0, err
	}
	var recording struct {
		Type   string `json:"type"`
		Parent *struct {
			ID int64 `json:"id"`
		} `json:"parent"`
	}
	if err := resp.UnmarshalData(&recording); err != nil {
		return "", 0, fmt.Errorf("reading recording %d: %w", recordingID, err)
	}
	if recording.Type == "" {
		return "", 0, fmt.Errorf("recording %d has no type", recordingID)
	}
	if recording.Parent != nil {
		parentID = recording.Parent.ID
	}
	return recording.Type, parentID, nil
}

// CreateDocument creates a new document in a vault.
func (h *Hub) CreateDocument(ctx context.Context, accountID string, projectID, vaultID int64, title string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Documents().Create(ctx, vaultID, &basecamp.CreateDocumentRequest{Title: title})
	return err
}

// CreateVault creates a new sub-folder in a vault.
func (h *Hub) CreateVault(ctx context.Context, accountID string, projectID, parentVaultID int64, title string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Vaults().Create(ctx, parentVaultID, &basecamp.CreateVaultRequest{Title: title})
	return err
}

// UpdateTodo updates a todo's fields.
func (h *Hub) UpdateTodo(ctx context.Context, accountID string, projectID, todoID int64, req *basecamp.UpdateTodoRequest) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Todos().Update(ctx, todoID, req)
	return err
}

// ClearTodoDueOn clears the due date on a todo through the SDK's Edit, which
// sends only the dates it clears, as "": Basecamp keeps every field a to-do
// PUT leaves out (bc3#15113). Update can't carry the clear, since "" is its
// unset marker.
func (h *Hub) ClearTodoDueOn(ctx context.Context, accountID string, projectID, todoID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Todos().Edit(ctx, todoID, func(f *basecamp.TodoFields) error {
		// Clearing due also clears starts, as todos update does: Basecamp
		// takes a lone start date as the due date.
		f.SetDueOn("")
		f.SetStartsOn("")
		return nil
	})
	return err
}

// ClearTodoAssignees clears all assignees on a todo, merge-safely as
// ClearTodoDueOn does: a non-nil empty AssigneeIDs clears them.
func (h *Hub) ClearTodoAssignees(ctx context.Context, accountID string, projectID, todoID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Todos().Update(ctx, todoID, &basecamp.UpdateTodoRequest{AssigneeIDs: []int64{}})
	return err
}

// ClearCardDueOn clears the due date on a card: a pointer to "" is the SDK's
// spelling of a clear.
func (h *Hub) ClearCardDueOn(ctx context.Context, accountID string, projectID, cardID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	cleared := ""
	_, err := client.Cards().Update(ctx, cardID, &basecamp.UpdateCardRequest{DueOn: &cleared})
	return err
}

// ClearCardAssignees clears all assignees on a card: a non-nil empty
// AssigneeIDs clears them.
func (h *Hub) ClearCardAssignees(ctx context.Context, accountID string, projectID, cardID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Cards().Update(ctx, cardID, &basecamp.UpdateCardRequest{AssigneeIDs: []int64{}})
	return err
}

// UpdateCard updates a card's fields.
func (h *Hub) UpdateCard(ctx context.Context, accountID string, projectID, cardID int64, req *basecamp.UpdateCardRequest) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Cards().Update(ctx, cardID, req)
	return err
}

// UpdateMessage updates a message's fields.
func (h *Hub) UpdateMessage(ctx context.Context, accountID string, projectID, messageID int64, req *basecamp.UpdateMessageRequest) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Messages().Update(ctx, messageID, req)
	return err
}

// PinMessage pins a message to the top of its board.
func (h *Hub) PinMessage(ctx context.Context, accountID string, projectID, messageID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Messages().Pin(ctx, messageID)
}

// UnpinMessage unpins a message from the board.
func (h *Hub) UnpinMessage(ctx context.Context, accountID string, projectID, messageID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Messages().Unpin(ctx, messageID)
}

// Subscribe subscribes the current user to a recording.
func (h *Hub) Subscribe(ctx context.Context, accountID string, projectID, recordingID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Subscriptions().Subscribe(ctx, recordingID)
	return err
}

// Unsubscribe unsubscribes the current user from a recording.
func (h *Hub) Unsubscribe(ctx context.Context, accountID string, projectID, recordingID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Subscriptions().Unsubscribe(ctx, recordingID)
}

// UpdateComment updates a comment's content.
func (h *Hub) UpdateComment(ctx context.Context, accountID string, projectID, commentID int64, content string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Comments().Update(ctx, commentID, &basecamp.UpdateCommentRequest{Content: content})
	return err
}

// TrashComment moves a comment to the trash.
func (h *Hub) TrashComment(ctx context.Context, accountID string, projectID, commentID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Comments().Trash(ctx, commentID)
}

// CreateTodolist creates a new todolist in a todoset.
func (h *Hub) CreateTodolist(ctx context.Context, accountID string, projectID, todosetID int64, name string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Todolists().Create(ctx, todosetID, &basecamp.CreateTodolistRequest{Name: name})
	return err
}

// UpdateTodolist renames a todolist.
func (h *Hub) UpdateTodolist(ctx context.Context, accountID string, projectID, todolistID int64, name string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Todolists().Update(ctx, todolistID, &basecamp.UpdateTodolistRequest{Name: name})
	return err
}

// TrashTodolist moves a todolist to the trash.
func (h *Hub) TrashTodolist(ctx context.Context, accountID string, projectID, todolistID int64) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	return client.Recordings().Trash(ctx, todolistID)
}

// CreateScheduleEntry creates a new schedule entry.
func (h *Hub) CreateScheduleEntry(ctx context.Context, accountID string, projectID, scheduleID int64, req *basecamp.CreateScheduleEntryRequest) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Schedules().CreateEntry(ctx, scheduleID, req)
	return err
}

// CreateCheckinAnswer posts a new answer to a check-in question.
func (h *Hub) CreateCheckinAnswer(ctx context.Context, accountID string, projectID, questionID int64, content string) error {
	client := h.multi.ClientFor(accountID)
	if client == nil {
		return fmt.Errorf("no client for account %s", accountID)
	}
	_, err := client.Checkins().CreateAnswer(ctx, questionID, &basecamp.CreateAnswerRequest{
		Content: content,
		GroupOn: hubNow().Format("2006-01-02"),
	})
	return err
}

// mapChatLines converts SDK chat lines to ChatLineInfo.
// Shared by ChatLines (project-scoped) and BonfireLines (global-scoped).
func mapChatLines(lines []basecamp.CampfireLine) []ChatLineInfo {
	infos := make([]ChatLineInfo, 0, len(lines))
	for _, line := range lines {
		creator := personName(line.Creator)
		infos = append(infos, ChatLineInfo{
			ID:          line.ID,
			Body:        line.Content,
			Creator:     creator,
			CreatedAt:   line.CreatedAt.Format("3:04pm"),
			CreatedAtTS: line.CreatedAt,
			BoostEmbed: BoostEmbed{
				BoostsSummary: BoostSummary{Count: line.BoostsCount},
			},
		})
	}
	return infos
}

// mapBoostInfo converts an SDK Boost to BoostInfo.
func mapBoostInfo(b basecamp.Boost) BoostInfo {
	booster := ""
	boosterID := int64(0)
	if b.Booster != nil {
		booster = b.Booster.Name
		boosterID = b.Booster.ID
	}
	return BoostInfo{
		ID:        b.ID,
		Content:   b.Content,
		Booster:   booster,
		BoosterID: boosterID,
		CreatedAt: b.CreatedAt.Format("Jan 2 3:04pm"),
	}
}
