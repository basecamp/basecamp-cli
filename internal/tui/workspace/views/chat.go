package views

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/tui"
	"github.com/basecamp/basecamp-cli/internal/tui/recents"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace/data"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace/widget"
)

// chatMode tracks whether the user is typing or scrolling.
type chatMode int

const (
	chatModeInput chatMode = iota
	chatModeScroll
)

// chatKeyMap defines chat-specific keybindings.
type chatKeyMap struct {
	EnterInput   key.Binding
	ScrollMode   key.Binding
	ScrollUp     key.Binding
	ScrollDown   key.Binding
	ScrollTop    key.Binding
	ScrollBottom key.Binding
}

func defaultChatKeyMap() chatKeyMap {
	return chatKeyMap{
		EnterInput: key.NewBinding(
			key.WithKeys("i"),
			key.WithHelp("i", "input"),
		),
		ScrollMode: key.NewBinding(
			key.WithKeys("esc"),
			key.WithHelp("esc", "scroll"),
		),
		ScrollUp: key.NewBinding(
			key.WithKeys("k", "up"),
		),
		ScrollDown: key.NewBinding(
			key.WithKeys("j", "down"),
		),
		ScrollTop: key.NewBinding(
			key.WithKeys("g"),
		),
		ScrollBottom: key.NewBinding(
			key.WithKeys("G"),
		),
	}
}

// pendingLine is a locally-appended message awaiting API confirmation.
type pendingLine struct {
	content string
	isHTML  bool
	sentAt  time.Time
}

// Chat is the chat stream view for a project chat.
type Chat struct {
	session *workspace.Session
	pool    *data.Pool[data.ChatLinesResult]
	styles  *tui.Styles
	keys    chatKeyMap

	// IDs
	projectID int64
	chatID    int64

	// Layout
	width, height     int
	lastRenderedWidth int // track width for re-render on resize
	viewport          viewport.Model
	composer          *widget.Composer
	mode              chatMode

	// Data
	lines          []workspace.ChatLineInfo
	pending        []pendingLine
	lastID         int64 // highest line ID seen, for detecting new lines
	selectedLineID int64 // the line currently selected for boost/action

	// Pagination
	older       string // continuation to the lines before v.lines, empty at the chat's first
	hasMore     bool   // whether older messages exist
	loadingMore bool   // currently fetching older page

	// rereadPending holds a refresh that found a poll already reading, to
	// reread the window once that poll lands.
	rereadPending bool

	// Loading
	spinner spinner.Model
	loading bool

	pollGen uint64
}

// NewChat creates the chat view.
func NewChat(session *workspace.Session) *Chat {
	styles := session.Styles()
	scope := session.Scope()

	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(styles.Theme().Primary)

	vp := viewport.New()
	vp.MouseWheelEnabled = true

	pool := session.Hub().ChatLines(scope.ProjectID, scope.ToolID)

	comp := widget.NewComposer(styles,
		widget.WithMode(widget.ComposerQuick),
		widget.WithAutoExpand(true),
		widget.WithAttachmentsDisabled(),
		widget.WithPlaceholder("Type a message..."),
	)

	return &Chat{
		session:   session,
		pool:      pool,
		styles:    styles,
		keys:      defaultChatKeyMap(),
		projectID: scope.ProjectID,
		chatID:    scope.ToolID,
		viewport:  vp,
		composer:  comp,
		mode:      chatModeInput,
		spinner:   s,
		loading:   true,
	}
}

// Title implements View.
func (v *Chat) Title() string {
	return "Chat"
}

// InputActive implements workspace.InputCapturer.
func (v *Chat) InputActive() bool {
	return v.mode == chatModeInput
}

// ShortHelp implements View.
func (v *Chat) ShortHelp() []key.Binding {
	if v.mode == chatModeScroll {
		return []key.Binding{
			v.keys.EnterInput,
			key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "scroll")),
			key.NewBinding(key.WithKeys("b", "B"), key.WithHelp("b", "boost")),
		}
	}
	// Input mode
	composerHelp := v.composer.ShortHelp()
	bindings := make([]key.Binding, 0, 1+len(composerHelp))
	bindings = append(bindings, v.keys.ScrollMode)
	bindings = append(bindings, composerHelp...)
	return bindings
}

// FullHelp implements View.
func (v *Chat) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{
			key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "scroll")),
			key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "compose")),
		},
		{
			key.NewBinding(key.WithKeys("b", "B"), key.WithHelp("b", "boost")),
		},
	}
}

// SetSize implements View.
func (v *Chat) SetSize(w, h int) {
	widthChanged := w != v.width
	v.width = w
	v.height = h
	v.resizeViewport()
	if widthChanged && len(v.lines) > 0 {
		v.renderMessages()
	}
}

// Init implements tea.Model.
func (v *Chat) Init() tea.Cmd {
	// Record chat visit in recents
	if r := v.session.Recents(); r != nil {
		r.Add(recents.Item{
			ID:          fmt.Sprintf("%d", v.chatID),
			Title:       "Chat",
			Description: "Chat",
			Type:        recents.TypeRecording,
			AccountID:   v.session.Scope().AccountID,
			ProjectID:   fmt.Sprintf("%d", v.projectID),
		})
	}

	cmds := []tea.Cmd{v.spinner.Tick, v.composer.Focus()}

	snap := v.pool.Get()
	if snap.Usable() {
		v.overlayPoolLines(snap.Data)
		v.updateLastID()
		// Default to most recent line for boost targeting
		if len(v.lines) > 0 {
			v.updateSelectedToLatest()
		}
		v.renderMessages()
		v.loading = false
	}
	if !snap.Fresh() {
		cmds = append(cmds, v.pool.FetchIfStale(v.session.Hub().ProjectContext()))
	}
	cmds = append(cmds, v.schedulePoll())
	return tea.Batch(cmds...)
}

// Update implements tea.Model.
func (v *Chat) Update(msg tea.Msg) (workspace.View, tea.Cmd) {
	switch msg := msg.(type) {
	case data.PoolUpdatedMsg:
		if msg.Key == v.pool.Key() {
			snap := v.pool.Get()
			if snap.Usable() {
				// Detect new lines for hit/miss
				newHighest := v.lastID
				for _, line := range snap.Data.Lines {
					if line.ID > newHighest {
						newHighest = line.ID
					}
				}
				if newHighest > v.lastID {
					v.pool.RecordHit()
				} else if v.lastID > 0 {
					v.pool.RecordMiss()
				}
				v.lastID = newHighest

				v.overlayPoolLines(snap.Data)
				v.reconcilePending()
				// Update boost target to latest line when new lines arrive
				if len(v.lines) > 0 {
					v.updateSelectedToLatest()
				}
				v.renderMessages()
				v.loading = false
			}
			var reread tea.Cmd
			if v.rereadPending {
				reread = v.rereadWindow()
			}
			if snap.State == data.StateError {
				v.loading = false
				return v, tea.Batch(reread, workspace.ReportError(snap.Err, "loading chat"))
			}
			return v, reread
		}
		return v, nil

	case workspace.ChatLinesLoadedMsg:
		// Only prepend case remains (from fetchOlderLines)
		if msg.Prepend {
			return v, v.handleOlderLinesLoaded(msg)
		}
		return v, nil

	case workspace.ChatLineSentMsg:
		if msg.Err != nil {
			// Remove the last pending line on error
			if len(v.pending) > 0 {
				v.pending = v.pending[:len(v.pending)-1]
				v.renderMessages()
			}
			return v, workspace.ReportError(msg.Err, "sending message")
		}
		return v, nil

	case widget.ComposerSubmitMsg:
		return v, v.handleComposerSubmit(msg)

	case widget.EditorReturnMsg:
		return v, v.composer.HandleEditorReturn(msg)

	case widget.AttachFileRequestMsg:
		return v, workspace.SetStatus("Paste a file path or drag a file into the terminal", false)

	case workspace.RefreshMsg:
		v.pool.Invalidate()
		v.loading = true
		return v, tea.Batch(v.spinner.Tick, v.rereadWindow())

	case workspace.BoostCreatedMsg:
		// Optimistically update the boost count in the lines
		if msg.Target.RecordingID != 0 {
			for i, line := range v.lines {
				if line.ID == msg.Target.RecordingID {
					v.lines[i].BoostsSummary.Count++
					break
				}
			}
			v.renderMessages()
		}
		return v, nil

	case data.PollMsg:
		if msg.Tag == v.pool.Key() && msg.Gen == v.pollGen {
			return v, tea.Batch(
				v.pool.FetchIfStale(v.session.Hub().ProjectContext()),
				v.schedulePoll(),
			)
		}

	case workspace.FocusMsg:
		v.pool.SetFocused(true)
		if v.mode == chatModeInput {
			return v, v.composer.Focus()
		}
		return v, nil

	case workspace.BlurMsg:
		v.pool.SetFocused(false)
		v.composer.Blur()

	case workspace.TerminalFocusMsg:
		return v, v.schedulePoll()

	case spinner.TickMsg:
		if v.loading || v.loadingMore {
			var cmd tea.Cmd
			v.spinner, cmd = v.spinner.Update(msg)
			return v, cmd
		}

	case tea.KeyPressMsg:
		return v, v.handleKey(msg)

	case tea.PasteMsg:
		text, cmd := v.composer.ProcessPaste(msg.Content)
		v.composer.InsertPaste(text)
		if v.composer.Mode() != widget.ComposerQuick {
			v.resizeViewport()
			v.renderMessages()
		}
		return v, cmd
	}

	// Forward other messages to composer (upload results, etc.)
	if cmd := v.composer.Update(msg); cmd != nil {
		return v, cmd
	}

	return v, nil
}

func (v *Chat) handleComposerSubmit(msg widget.ComposerSubmitMsg) tea.Cmd {
	if msg.Err != nil {
		return workspace.ReportError(msg.Err, "composing message")
	}

	content := msg.Content
	v.composer.Reset()
	// Restore focus after reset and recalculate layout (mode may have changed)
	v.composer.Focus()
	v.resizeViewport()

	if content.IsPlain {
		return v.sendLine(content.Markdown, false)
	}

	// Rich content: convert markdown to HTML (attachments are disabled for chat —
	// the BC3 API only supports file uploads via the web-only Chats::UploadsController).
	html := richtext.MarkdownToHTML(content.Markdown)
	return v.sendLine(html, true)
}

// overlayPoolLines takes the pool's lines, the chat's newest. Scrolled up,
// it lays them over the lines the view holds, keeping the older ones while
// the pool's lines reach back to them. At the bottom, it follows the pool's
// window, which stays the same size, and lets the older ones go.
func (v *Chat) overlayPoolLines(result data.ChatLinesResult) {
	if v.viewport.AtBottom() {
		v.lines, v.older = result.Lines, result.Older
	} else {
		held := data.ChatLinesResult{Lines: v.lines, Older: v.older}
		merged, _ := data.OverlayChatLines(held, result)
		v.lines, v.older = merged.Lines, merged.Older
	}
	v.hasMore = v.older != ""
}

func (v *Chat) handleOlderLinesLoaded(msg workspace.ChatLinesLoadedMsg) tea.Cmd {
	v.loadingMore = false
	if msg.Err != nil {
		return workspace.ReportError(msg.Err, "loading older messages")
	}

	// The lines read lead on from the oldest shown when the read began. A poll
	// that started over or let older lines go since then moved that line, and
	// prepending them would leave a gap.
	if msg.From != v.older || msg.Before != v.oldestLineID() {
		v.renderMessages()
		return nil
	}

	v.older = msg.Older
	v.hasMore = v.older != ""
	if len(msg.Lines) == 0 {
		v.renderMessages()
		return nil
	}

	// Prepend older lines (oldest first, like our existing lines), moving the
	// view down by as much as they add so the reader keeps their place.
	v.lines = append(msg.Lines, v.lines...)
	offset, total := v.viewport.YOffset(), v.viewport.TotalLineCount()
	v.renderMessages()
	v.viewport.SetYOffset(offset + v.viewport.TotalLineCount() - total)
	return nil
}

func (v *Chat) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if v.mode == chatModeInput {
		return v.handleInputKey(msg)
	}
	return v.handleScrollKey(msg)
}

func (v *Chat) handleInputKey(msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case key.Matches(msg, v.keys.ScrollMode):
		v.mode = chatModeScroll
		v.composer.Blur()
		return nil

	default:
		// Forward to composer — it handles Enter (send), ctrl+enter, ctrl+e, etc.
		prevMode := v.composer.Mode()
		cmd := v.composer.Update(msg)
		// Recalculate layout if composer mode changed (e.g., auto-expand to rich)
		if v.composer.Mode() != prevMode {
			v.resizeViewport()
			v.renderMessages()
		}
		return cmd
	}
}

func (v *Chat) handleScrollKey(msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case key.Matches(msg, v.keys.EnterInput):
		v.mode = chatModeInput
		return v.composer.Focus()

	case key.Matches(msg, v.keys.ScrollUp):
		v.viewport.ScrollUp(1)
		// After scrolling, target the most recent visible message for boost
		v.updateSelectedToLatest()
		return v.maybeLoadMore()

	case key.Matches(msg, v.keys.ScrollDown):
		v.viewport.ScrollDown(1)
		v.updateSelectedToLatest()

	case key.Matches(msg, v.keys.ScrollTop):
		v.viewport.GotoTop()
		v.updateSelectedToLatest()
		return v.maybeLoadMore()

	case key.Matches(msg, v.keys.ScrollBottom):
		v.viewport.GotoBottom()
		v.updateSelectedToLatest()

	case msg.String() == "b" || msg.String() == "B":
		return v.boostSelectedLine()
	}
	return nil
}

func (v *Chat) maybeLoadMore() tea.Cmd {
	if v.viewport.YOffset() == 0 && v.hasMore && !v.loadingMore {
		v.loadingMore = true
		v.renderMessages() // re-render to show "loading older..." indicator
		return tea.Batch(v.spinner.Tick, v.fetchOlderLines())
	}
	return nil
}

// updateSelectedToLatest sets selectedLineID to the most recent line.
// This is called after scroll navigation so that boost always targets
// the latest message in the stream (most common use case).
func (v *Chat) updateSelectedToLatest() {
	if len(v.lines) > 0 {
		v.selectedLineID = v.lines[len(v.lines)-1].ID
	}
}

func (v *Chat) boostSelectedLine() tea.Cmd {
	if len(v.lines) == 0 {
		return nil
	}
	// Use selectedLineID if set, otherwise default to the most recent line
	targetID := v.selectedLineID
	if targetID == 0 {
		targetID = v.lines[len(v.lines)-1].ID
	}
	return func() tea.Msg {
		return workspace.OpenBoostPickerMsg{
			Target: workspace.BoostTarget{
				ProjectID:   v.session.Scope().ProjectID,
				RecordingID: targetID,
				Title:       "Chat line",
			},
		}
	}
}

func (v *Chat) sendLine(content string, isHTML bool) tea.Cmd {
	// Optimistic: append a pending line immediately
	displayContent := content
	if isHTML {
		displayContent = richtext.HTMLToMarkdown(content)
	}
	v.pending = append(v.pending, pendingLine{
		content: displayContent,
		isHTML:  isHTML,
		sentAt:  time.Now(),
	})
	v.viewport.GotoBottom()
	v.renderMessages()

	chatID := v.chatID
	ctx := v.session.Hub().ProjectContext()
	client := v.session.AccountClient()
	return func() tea.Msg {
		var opts *basecamp.CreateLineOptions
		if isHTML {
			opts = &basecamp.CreateLineOptions{ContentType: "text/html"}
		}
		_, err := client.Campfires().CreateLine(ctx, chatID, content, opts)
		return workspace.ChatLineSentMsg{Err: err}
	}
}

// reconcilePending removes pending lines whose content now appears in the
// server-returned lines. This is a best-effort match by content string.
func (v *Chat) reconcilePending() {
	if len(v.pending) == 0 {
		return
	}

	serverContent := make(map[string]bool, len(v.lines))
	for _, line := range v.lines {
		serverContent[line.Body] = true
		// Also index the markdown-converted version for matching
		serverContent[richtext.HTMLToMarkdown(line.Body)] = true
	}

	remaining := v.pending[:0]
	for _, p := range v.pending {
		if !serverContent[p.content] && !serverContent["<div>"+p.content+"</div>"] {
			remaining = append(remaining, p)
		}
	}
	v.pending = remaining
}

func (v *Chat) renderMessages() {
	theme := v.styles.Theme()
	nameStyle := lipgloss.NewStyle().Bold(true).Foreground(theme.Primary)
	timeStyle := lipgloss.NewStyle().Foreground(theme.Muted)
	pendingStyle := lipgloss.NewStyle().Foreground(theme.Muted).Italic(true)
	bodyWidth := v.viewport.Width() - 2
	if bodyWidth < 20 {
		bodyWidth = 20
	}

	if len(v.lines) == 0 && len(v.pending) == 0 {
		v.viewport.SetContent(lipgloss.NewStyle().
			Foreground(theme.Muted).
			Render("No messages yet. Start the conversation!"))
		return
	}

	var b strings.Builder

	// Show loading indicator at top when fetching older messages
	if v.loadingMore {
		b.WriteString(lipgloss.NewStyle().Foreground(theme.Muted).Render("Loading older messages..."))
		b.WriteString("\n\n")
	} else if v.hasMore {
		b.WriteString(lipgloss.NewStyle().Foreground(theme.Muted).Render("↑ scroll up for older messages"))
		b.WriteString("\n\n")
	}

	dateStyle := lipgloss.NewStyle().Foreground(theme.Muted).Align(lipgloss.Center).Width(bodyWidth)

	for i, line := range v.lines {
		// Date separator when the day changes
		dayChanged := false
		if i == 0 || !sameDay(v.lines[i-1].CreatedAtTS, line.CreatedAtTS) {
			if !line.CreatedAtTS.IsZero() {
				dayChanged = true
				if i > 0 {
					b.WriteString("\n")
				}
				b.WriteString(dateStyle.Render("── " + formatMessageDate(line.CreatedAtTS) + " ──"))
				b.WriteString("\n")
			}
		}

		// Group consecutive messages from same sender within 5 minutes,
		// but always show header after a date boundary.
		showHeader := true
		if i > 0 && !dayChanged {
			prev := v.lines[i-1]
			if prev.Creator == line.Creator && sameTimeGroup(prev.CreatedAtTS, line.CreatedAtTS) {
				showHeader = false
			}
		}

		if showHeader {
			// Add spacing before header, unless a date separator was just written
			if i > 0 && !dayChanged {
				b.WriteString("\n")
			}
			b.WriteString(nameStyle.Render(line.Creator))
			b.WriteString("  ")
			b.WriteString(timeStyle.Render(line.CreatedAt))
			if line.GetBoosts().Count > 0 {
				b.WriteString(lipgloss.NewStyle().Foreground(theme.Muted).Render("  " + widget.BoostLabel(line.GetBoosts().Count)))
			}
			b.WriteString("\n")
		}

		body := richtext.LinkifyURLs(richtext.LinkifyMarkdownLinks(richtext.HTMLToMarkdown(line.Body)))
		rendered := wrapText(body, bodyWidth)
		b.WriteString(rendered)
		// Show boosts inline for grouped (non-header) messages
		if !showHeader && line.GetBoosts().Count > 0 {
			b.WriteString(lipgloss.NewStyle().Foreground(theme.Muted).Render("  " + widget.BoostLabel(line.GetBoosts().Count)))
		}
		b.WriteString("\n")
	}

	// Render pending lines
	for _, p := range v.pending {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(nameStyle.Render("You"))
		b.WriteString("  ")
		b.WriteString(pendingStyle.Render("sending..."))
		b.WriteString("\n")
		b.WriteString(wrapText(p.content, bodyWidth))
		b.WriteString("\n")
	}

	// A reader at the bottom follows the newest lines; one scrolled back
	// keeps their place.
	following := v.viewport.AtBottom()
	v.viewport.SetContent(b.String())
	if following {
		v.viewport.GotoBottom()
	}
	v.lastRenderedWidth = v.width
}

// sameTimeGroup returns true when b is within 5 minutes after a (both non-zero).
func sameTimeGroup(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	delta := b.Sub(a)
	return delta >= 0 && delta <= 5*time.Minute
}

// sameDay returns true when two timestamps fall on the same local calendar day.
func sameDay(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && b.IsZero()
	}
	ya, ma, da := a.Local().Date()
	yb, mb, db := b.Local().Date()
	return ya == yb && ma == mb && da == db
}

// formatMessageDate formats a timestamp for the chat date separator.
func formatMessageDate(t time.Time) string {
	now := time.Now()
	local := t.In(now.Location())
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch {
	case sameDay(local, now):
		return "Today"
	case sameDay(local, today.AddDate(0, 0, -1)):
		return "Yesterday"
	default:
		return local.Format("Mon, Jan 2")
	}
}

// wrapText soft-wraps text to fit within the given width.
func wrapText(text string, width int) string {
	if width <= 0 {
		return text
	}
	var result strings.Builder
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			result.WriteString("\n")
		}
		result.WriteString(wrapLine(line, width))
	}
	return result.String()
}

// wrapLine wraps a single line at word boundaries using ANSI-aware terminal
// display widths so wide glyphs like emoji and CJK occupy the correct
// number of terminal cells, and escape sequences (including OSC 8 hyperlinks)
// are treated as zero-width.
func wrapLine(line string, width int) string {
	if ansi.StringWidth(line) <= width {
		return line
	}
	var result strings.Builder
	col := 0
	words := strings.Fields(line)
	for i, word := range words {
		wlen := ansi.StringWidth(word)
		if i > 0 && col+1+wlen > width {
			result.WriteString("\n")
			col = 0
		} else if i > 0 {
			result.WriteString(" ")
			col++
		}
		// Handle words wider than the available width
		if wlen > width && col == 0 {
			// If the word contains escape sequences (e.g. OSC 8 hyperlinks),
			// truncate using ANSI-aware truncation to avoid splitting inside
			// the sequence or overflowing the viewport.
			if strings.ContainsAny(word, "\x1b\x07") {
				result.WriteString(ansi.Truncate(word, width, ""))
				col = width
			} else {
				runes := []rune(word)
				lineWidth := 0
				for j, r := range runes {
					rw := ansi.StringWidth(string(r))
					if lineWidth+rw > width && lineWidth > 0 {
						result.WriteString("\n")
						lineWidth = 0
					}
					if j == 0 || lineWidth > 0 || rw > 0 {
						result.WriteRune(r)
						lineWidth += rw
					}
				}
				col = lineWidth
			}
		} else {
			result.WriteString(word)
			col += wlen
		}
	}
	return result.String()
}

func (v *Chat) resizeViewport() {
	// Reserve lines for the composer input area
	inputHeight := 2
	if v.composer.Mode() == widget.ComposerRich {
		inputHeight = 5
	}
	if len(v.composer.Attachments()) > 0 {
		inputHeight++
	}

	vpHeight := v.height - inputHeight
	if vpHeight < 1 {
		vpHeight = 1
	}
	following := v.viewport.AtBottom()
	v.viewport.SetWidth(v.width)
	v.viewport.SetHeight(vpHeight)
	if following {
		v.viewport.GotoBottom()
	}
	v.composer.SetSize(v.width, inputHeight)
}

// View implements tea.Model.
func (v *Chat) View() string {
	if v.width == 0 || v.height == 0 {
		return ""
	}

	if v.loading && len(v.lines) == 0 {
		return lipgloss.NewStyle().
			Width(v.width).
			Height(v.height).
			Padding(1, 2).
			Render(v.spinner.View() + " Loading chat…")
	}

	theme := v.styles.Theme()

	// Message stream
	stream := v.viewport.View()

	// Mode indicator
	var modeIndicator string
	if v.mode == chatModeScroll {
		modeIndicator = lipgloss.NewStyle().
			Foreground(theme.Muted).
			Render("scroll mode ")
	}

	separator := lipgloss.NewStyle().
		Width(v.width).
		Foreground(theme.Border).
		Render(strings.Repeat("─", v.width))

	inputLine := modeIndicator + v.composer.View()

	return lipgloss.JoinVertical(lipgloss.Left,
		stream,
		separator,
		inputLine,
	)
}

// FocusedItem implements workspace.FocusedRecording.
func (v *Chat) FocusedItem() workspace.FocusedItemScope {
	return workspace.FocusedItemScope{} // no single-item URL for chat stream
}

func (v *Chat) updateLastID() {
	for _, line := range v.lines {
		if line.ID > v.lastID {
			v.lastID = line.ID
		}
	}
}

func (v *Chat) schedulePoll() tea.Cmd {
	interval := v.pool.PollInterval()
	if interval == 0 {
		return nil
	}
	v.pollGen++
	key := v.pool.Key()
	gen := v.pollGen
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return data.PollMsg{Tag: key, Gen: gen}
	})
}

// -- Commands

func (v *Chat) oldestLineID() int64 {
	if len(v.lines) == 0 {
		return 0
	}
	return v.lines[0].ID
}

// rereadWindow fetches the chat's whole window again, not just its first
// page, so edits, deletions and boosts further back show. A poll already
// reading holds it until that poll lands.
func (v *Chat) rereadWindow() tea.Cmd {
	cmd := v.pool.Fetch(data.RereadChatWindow(v.session.Hub().ProjectContext()))
	v.rereadPending = cmd == nil
	return cmd
}

func (v *Chat) fetchOlderLines() tea.Cmd {
	chatID := v.chatID
	from := v.older
	before := v.oldestLineID()
	ctx := v.session.Hub().ProjectContext()
	client := v.session.AccountClient()
	return func() tea.Msg {
		lines, older, err := data.ReadOlderChatLines(ctx, client.Campfires(), chatID, from, before)
		if err != nil {
			return workspace.ChatLinesLoadedMsg{Err: err, From: from, Before: before, Prepend: true}
		}
		return workspace.ChatLinesLoadedMsg{
			Lines:   lines,
			From:    from,
			Before:  before,
			Older:   older,
			Prepend: true,
		}
	}
}
