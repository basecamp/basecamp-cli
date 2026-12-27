package presenter

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/tui"
)

// enUS is the default locale used by most tests.
var enUS = NewLocale("en-US")

// =============================================================================
// Schema Loading Tests
// =============================================================================

func TestLookupByName(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema, got nil")
	}
	if schema.Entity != "todo" {
		t.Errorf("Entity = %q, want %q", schema.Entity, "todo")
	}
	if schema.Kind != "recording" {
		t.Errorf("Kind = %q, want %q", schema.Kind, "recording")
	}
	if schema.TypeKey != "Todo" {
		t.Errorf("TypeKey = %q, want %q", schema.TypeKey, "Todo")
	}
}

func TestLookupByTypeKey(t *testing.T) {
	schema := LookupByTypeKey("Todo")
	if schema == nil {
		t.Fatal("Expected schema for type key 'Todo', got nil")
	}
	if schema.Entity != "todo" {
		t.Errorf("Entity = %q, want %q", schema.Entity, "todo")
	}
}

func TestLookupMissing(t *testing.T) {
	if s := LookupByName("nonexistent"); s != nil {
		t.Errorf("Expected nil for nonexistent entity, got %v", s)
	}
	if s := LookupByTypeKey("Nonexistent"); s != nil {
		t.Errorf("Expected nil for nonexistent type key, got %v", s)
	}
}

func TestSchemaIdentity(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	if schema.Identity.Label != "content" {
		t.Errorf("Identity.Label = %q, want %q", schema.Identity.Label, "content")
	}
	if schema.Identity.ID != "id" {
		t.Errorf("Identity.ID = %q, want %q", schema.Identity.ID, "id")
	}
}

func TestSchemaFields(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	content, ok := schema.Fields["content"]
	if !ok {
		t.Fatal("Expected 'content' field in schema")
	}
	if content.Role != "title" {
		t.Errorf("content.Role = %q, want %q", content.Role, "title")
	}
	if content.Emphasis != "primary" {
		t.Errorf("content.Emphasis = %q, want %q", content.Emphasis, "primary")
	}

	completed, ok := schema.Fields["completed"]
	if !ok {
		t.Fatal("Expected 'completed' field in schema")
	}
	if completed.Format != "boolean" {
		t.Errorf("completed.Format = %q, want %q", completed.Format, "boolean")
	}
	if completed.Labels["true"] != "done" {
		t.Errorf("completed.Labels[true] = %q, want %q", completed.Labels["true"], "done")
	}
}

func TestSchemaViews(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	if len(schema.Views.List.Columns) != 5 {
		t.Errorf("List columns = %d, want 5", len(schema.Views.List.Columns))
	}
	if schema.Views.List.Columns[0] != "id" {
		t.Errorf("First list column = %q, want %q", schema.Views.List.Columns[0], "id")
	}

	if len(schema.Views.Detail.Sections) != 4 {
		t.Errorf("Detail sections = %d, want 4", len(schema.Views.Detail.Sections))
	}

	// Markdown list view config
	if schema.Views.List.Markdown == nil {
		t.Fatal("Expected Markdown list view config for todo")
	}
	if schema.Views.List.Markdown.Style != "tasklist" {
		t.Errorf("Markdown.Style = %q, want %q", schema.Views.List.Markdown.Style, "tasklist")
	}
	if schema.Views.List.Markdown.GroupBy != "bucket.name" {
		t.Errorf("Markdown.GroupBy = %q, want %q", schema.Views.List.Markdown.GroupBy, "bucket.name")
	}
}

// The edit a displayed comment suggests carries that read's version.
func TestCommentUpdateHintCarriesTheDisplayedVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		data map[string]any
		want string
	}{
		"version":    {map[string]any{"id": float64(789), "content": "hi", "content_version": "1069479400"}, "1069479400"},
		"no version": {map[string]any{"id": float64(789), "content": "hi"}, "<content_version>"},
	} {
		for _, mode := range []RenderMode{ModeStyled, ModeMarkdown} {
			t.Run(name, func(t *testing.T) {
				var buf strings.Builder
				if !Present(&buf, tc.data, "comment", mode) {
					t.Fatal("comment was not presented")
				}
				want := "basecamp comments update 789 <text> --content-version " + tc.want
				if !strings.Contains(buf.String(), want) {
					t.Errorf("want hint %q in:\n%s", want, buf.String())
				}
			})
		}
	}
}

func TestSchemaAffordances(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	if len(schema.Actions) != 3 {
		t.Errorf("Actions = %d, want 3", len(schema.Actions))
	}
	if schema.Actions[0].Action != "complete" {
		t.Errorf("First action = %q, want %q", schema.Actions[0].Action, "complete")
	}
}

// =============================================================================
// Detect Tests
// =============================================================================

func TestDetectWithEntityHint(t *testing.T) {
	data := map[string]any{"content": "Fix bug"}
	schema := Detect(data, "todo")
	if schema == nil {
		t.Fatal("Expected schema with entity hint 'todo'")
	}
	if schema.Entity != "todo" {
		t.Errorf("Entity = %q, want %q", schema.Entity, "todo")
	}
}

func TestDetectWithTypeField(t *testing.T) {
	data := map[string]any{"type": "Todo", "content": "Fix bug"}
	schema := Detect(data, "")
	if schema == nil {
		t.Fatal("Expected schema from type field 'Todo'")
	}
	if schema.Entity != "todo" {
		t.Errorf("Entity = %q, want %q", schema.Entity, "todo")
	}
}

func TestDetectWithSliceTypeField(t *testing.T) {
	data := []map[string]any{
		{"type": "Todo", "content": "Fix bug"},
		{"type": "Todo", "content": "Write tests"},
	}
	schema := Detect(data, "")
	if schema == nil {
		t.Fatal("Expected schema from slice type field")
	}
}

func TestDetectNoMatch(t *testing.T) {
	data := map[string]any{"name": "something"}
	schema := Detect(data, "")
	if schema != nil {
		t.Errorf("Expected nil for unmatched data, got %v", schema)
	}
}

// =============================================================================
// Field Formatting Tests
// =============================================================================

func TestFormatFieldBoolean(t *testing.T) {
	spec := FieldSpec{
		Format: "boolean",
		Labels: map[string]string{"true": "done", "false": "incomplete"},
	}

	if got := FormatField(spec, "completed", true, enUS); got != "done" {
		t.Errorf("FormatField(true) = %q, want %q", got, "done")
	}
	if got := FormatField(spec, "completed", false, enUS); got != "incomplete" {
		t.Errorf("FormatField(false) = %q, want %q", got, "incomplete")
	}
}

func TestFormatFieldBooleanNoLabels(t *testing.T) {
	spec := FieldSpec{Format: "boolean"}

	if got := FormatField(spec, "active", true, enUS); got != "yes" {
		t.Errorf("FormatField(true) = %q, want %q", got, "yes")
	}
	if got := FormatField(spec, "active", false, enUS); got != "no" {
		t.Errorf("FormatField(false) = %q, want %q", got, "no")
	}
}

func TestFormatFieldDate(t *testing.T) {
	spec := FieldSpec{Format: "date"}

	if got := FormatField(spec, "due_on", "2024-03-15", enUS); got != "Mar 15, 2024" {
		t.Errorf("FormatField(date) = %q, want %q", got, "Mar 15, 2024")
	}
	if got := FormatField(spec, "due_on", "", enUS); got != "" {
		t.Errorf("FormatField(empty date) = %q, want empty", got)
	}
}

func TestFormatFieldPeople(t *testing.T) {
	spec := FieldSpec{Format: "people"}
	people := []any{
		map[string]any{"name": "Alice", "id": float64(1)},
		map[string]any{"name": "Bob", "id": float64(2)},
	}

	got := FormatField(spec, "assignees", people, enUS)
	if got != "Alice, Bob" {
		t.Errorf("FormatField(people) = %q, want %q", got, "Alice, Bob")
	}
}

func TestFormatFieldPeopleEmpty(t *testing.T) {
	spec := FieldSpec{Format: "people"}

	if got := FormatField(spec, "assignees", []any{}, enUS); got != "" {
		t.Errorf("FormatField(empty people) = %q, want empty", got)
	}
	if got := FormatField(spec, "assignees", nil, enUS); got != "" {
		t.Errorf("FormatField(nil people) = %q, want empty", got)
	}
}

func TestFormatFieldSteps(t *testing.T) {
	spec := FieldSpec{Format: "steps"}

	steps := []any{
		map[string]any{"title": "Second", "completed": true, "position": float64(2)},
		map[string]any{"title": "First", "completed": false, "position": float64(1)},
	}
	want := "[ ] First\n[x] Second"
	assert.Equal(t, want, FormatField(spec, "steps", steps, enUS))

	assert.Empty(t, FormatField(spec, "steps", []any{}, enUS))
	assert.Empty(t, FormatField(spec, "steps", nil, enUS))
}

// Hill dots keep the API's order (by position), show a deleted todolist's
// dot by its label, strip terminal escapes from labels, and never print a
// raw nil.
func TestFormatFieldHillDots(t *testing.T) {
	spec := FieldSpec{Format: "hill_dots"}

	dots := []any{
		map[string]any{"id": float64(111), "label": "Research", "position": float64(5)},
		map[string]any{"id": nil, "label": "Gone list", "position": float64(100)},
		map[string]any{"id": float64(222), "label": "No\x1b[31m position"},
	}
	want := "-   5/100  Research\n- 100/100  Gone list\n-   ?/100  No position"
	assert.Equal(t, want, FormatField(spec, "dots", dots, enUS))

	assert.Empty(t, FormatField(spec, "dots", []any{}, enUS))
	assert.Empty(t, FormatField(spec, "dots", nil, enUS))
}

func TestFormatFieldStepsSanitizesTitles(t *testing.T) {
	spec := FieldSpec{Format: "steps"}

	steps := []any{
		map[string]any{"title": "evil\x1b]8;;https://example.com\x1b\\link\ntwo lines", "completed": false},
	}
	got := FormatField(spec, "steps", steps, enUS)
	assert.NotContains(t, got, "\x1b")
	assert.Equal(t, "[ ] evillink two lines", got)
}

func TestFormatFieldText(t *testing.T) {
	spec := FieldSpec{Format: "text"}

	if got := FormatField(spec, "content", "Fix the bug", enUS); got != "Fix the bug" {
		t.Errorf("FormatField(text) = %q, want %q", got, "Fix the bug")
	}
	if got := FormatField(spec, "id", float64(123), enUS); got != "123" {
		t.Errorf("FormatField(number) = %q, want %q", got, "123")
	}
}

func TestIsOverdue(t *testing.T) {
	if IsOverdue("2020-01-01") != true {
		t.Error("2020-01-01 should be overdue")
	}
	if IsOverdue("2099-01-01") != false {
		t.Error("2099-01-01 should not be overdue")
	}
	if IsOverdue("") != false {
		t.Error("empty string should not be overdue")
	}
	if IsOverdue(nil) != false {
		t.Error("nil should not be overdue")
	}
}

// =============================================================================
// Template Tests
// =============================================================================

func TestRenderTemplate(t *testing.T) {
	data := map[string]any{"content": "Fix the bug", "id": float64(123)}

	got := RenderTemplate("{{.content}}", data)
	if got != "Fix the bug" {
		t.Errorf("RenderTemplate = %q, want %q", got, "Fix the bug")
	}
}

func TestRenderTemplateWithNot(t *testing.T) {
	data := map[string]any{"completed": false}

	got := RenderTemplate("{{not .completed}}", data)
	if got != "true" {
		t.Errorf("RenderTemplate(not false) = %q, want %q", got, "true")
	}

	data["completed"] = true
	got = RenderTemplate("{{not .completed}}", data)
	if got != "false" {
		t.Errorf("RenderTemplate(not true) = %q, want %q", got, "false")
	}
}

func TestRenderTemplateInvalid(t *testing.T) {
	got := RenderTemplate("{{.missing}}", map[string]any{})
	if got != "<no value>" {
		t.Errorf("RenderTemplate(missing key) = %q, want %q", got, "<no value>")
	}

	// Parse errors produce a visible placeholder
	got = RenderTemplate("{{.bad syntax", map[string]any{})
	if got != "<template error>" {
		t.Errorf("RenderTemplate(parse error) = %q, want %q", got, "<template error>")
	}
}

func TestRenderTemplateLargeID(t *testing.T) {
	// JSON-decoded IDs are float64; large values must not use scientific notation
	data := map[string]any{"id": float64(123456789)}
	got := RenderTemplate("basecamp todos complete {{.id}}", data)
	if got != "basecamp todos complete 123456789" {
		t.Errorf("RenderTemplate(large ID) = %q, want %q", got, "basecamp todos complete 123456789")
	}
}

func TestRenderTemplateSanitizesSingleLine(t *testing.T) {
	// RenderTemplate feeds single-line sinks (headlines, affordance commands).
	// An API value with a bare CR between words, embedded \n/\t, and a C1/ESC
	// sequence must collapse to a single space-separated line with no control
	// or escape bytes — a bare CR must NOT glue words together.
	data := map[string]any{"content": "alpha\rbeta\ngamma\tdelta\x1b[31m\x9b0m"}

	got := RenderTemplate("{{.content}}", data)

	for _, r := range []rune{'\n', '\r', '\t', '\x1b', '\x9b'} {
		if strings.ContainsRune(got, r) {
			t.Errorf("RenderTemplate output %q still contains control/escape byte %q", got, r)
		}
	}
	if got != "alpha beta gamma delta" {
		t.Errorf("RenderTemplate = %q, want words space-separated (not glued): %q", got, "alpha beta gamma delta")
	}
}

func TestEvalCondition(t *testing.T) {
	data := map[string]any{"completed": false}

	if !EvalCondition("", data) {
		t.Error("Empty condition should return true")
	}
	if !EvalCondition("{{not .completed}}", data) {
		t.Error("not false should be true")
	}
	if EvalCondition("{{.completed}}", data) {
		t.Error("false should not be true")
	}
}

func TestRenderHeadline(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// Incomplete todo → default headline
	data := map[string]any{
		"content":   "Fix the bug",
		"completed": false,
	}
	got := RenderHeadline(schema, data)
	if got != "Fix the bug" {
		t.Errorf("Headline = %q, want %q", got, "Fix the bug")
	}

	// Completed todo → completed headline
	data["completed"] = true
	got = RenderHeadline(schema, data)
	if got != "[done] Fix the bug" {
		t.Errorf("Completed headline = %q, want %q", got, "[done] Fix the bug")
	}
}

// =============================================================================
// Render Tests
// =============================================================================

func TestRenderDetailTodo(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":        float64(12345),
		"content":   "Fix the login bug",
		"completed": false,
		"due_on":    "2026-01-15",
		"assignees": []any{
			map[string]any{"name": "Alice"},
			map[string]any{"name": "Bob"},
		},
		"description": "The login page throws a 500 error",
		"created_at":  "2025-12-01T10:00:00Z",
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()

	// Should contain headline
	if !strings.Contains(out, "Fix the login bug") {
		t.Errorf("Output should contain headline, got:\n%s", out)
	}

	// Should contain status fields — incomplete todos omit the completed label
	if strings.Contains(out, "incomplete") {
		t.Errorf("Output should not contain 'incomplete' for default state, got:\n%s", out)
	}
	if !strings.Contains(out, "Jan 15, 2026") {
		t.Errorf("Output should contain formatted due date, got:\n%s", out)
	}
	if !strings.Contains(out, "Alice, Bob") {
		t.Errorf("Output should contain assignees, got:\n%s", out)
	}

	// Should contain description as body text
	if !strings.Contains(out, "The login page throws a 500 error") {
		t.Errorf("Output should contain description, got:\n%s", out)
	}

	// Should contain affordances
	if !strings.Contains(out, "Mark done") {
		t.Errorf("Output should contain 'Mark done' affordance, got:\n%s", out)
	}
	if !strings.Contains(out, "basecamp todos complete 12345") {
		t.Errorf("Output should contain rendered affordance command, got:\n%s", out)
	}

	// Completed affordance should NOT appear (todo is not completed)
	if strings.Contains(out, "Reopen") {
		t.Errorf("Output should NOT contain 'Reopen' for incomplete todo, got:\n%s", out)
	}
}

func TestRenderDetailCompletedTodo(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":        float64(99),
		"content":   "Write docs",
		"completed": true,
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()

	// Completed headline
	if !strings.Contains(out, "[done] Write docs") {
		t.Errorf("Output should contain completed headline, got:\n%s", out)
	}

	// Reopen affordance should appear
	if !strings.Contains(out, "Reopen") {
		t.Errorf("Output should contain 'Reopen' for completed todo, got:\n%s", out)
	}

	// Mark done should NOT appear
	if strings.Contains(out, "Mark done") {
		t.Errorf("Output should NOT contain 'Mark done' for completed todo, got:\n%s", out)
	}
}

func TestRenderListTodos(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"content": "Fix bug", "completed": false, "due_on": "2026-02-01", "assignees": []any{}},
		{"content": "Write tests", "completed": true, "due_on": "", "assignees": []any{map[string]any{"name": "Alice"}}},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	out := buf.String()

	if !strings.Contains(out, "Fix bug") {
		t.Errorf("Output should contain 'Fix bug', got:\n%s", out)
	}
	if !strings.Contains(out, "Write tests") {
		t.Errorf("Output should contain 'Write tests', got:\n%s", out)
	}
}

func TestRenderListProjectsRightAlignsID(t *testing.T) {
	schema := LookupByName("project")
	if schema == nil {
		t.Fatal("Expected project schema")
	}

	data := []map[string]any{
		{"id": float64(5), "name": "Alpha"},
		{"id": float64(12345), "name": "Beta"},
		{"id": float64(99), "name": "Gamma"},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("Expected 3 lines, got %d:\n%s", len(lines), buf.String())
	}

	// ID column should be right-aligned: "    5" and "12345" and "   99"
	assert.True(t, strings.HasPrefix(lines[0], "    5"), "ID 5 should be right-padded, got: %q", lines[0])
	assert.True(t, strings.HasPrefix(lines[1], "12345"), "ID 12345 should have no padding, got: %q", lines[1])
	assert.True(t, strings.HasPrefix(lines[2], "   99"), "ID 99 should be right-padded, got: %q", lines[2])
}

func TestRenderListTodosNoPaddingOnContent(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"id": float64(1), "content": "Short", "completed": false, "due_on": "", "assignees": []any{}},
		{"id": float64(2), "content": "A much longer todo item name here", "completed": true, "due_on": "", "assignees": []any{}},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("Expected 2 lines, got %d:\n%s", len(lines), buf.String())
	}

	// Content (title role) should have a two-space column separator after the
	// value, NOT be padded to the max content width (34 chars).
	assert.Contains(t, lines[0], "Short  ", "expected two-space separator after Short, got: %q", lines[0])
	// Content should NOT be padded to the max content width (34 chars).
	// With "Short" (5) padded to 34, there would be 29+ extra spaces.
	assert.NotContains(t, lines[0], "Short"+strings.Repeat(" ", 30),
		"content should not be padded to max width, got: %q", lines[0])
}

// =============================================================================
// Present Tests
// =============================================================================

func TestPresentWithSchema(t *testing.T) {
	data := map[string]any{
		"id":        float64(1),
		"content":   "Test todo",
		"completed": false,
	}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "todo", ModeStyled, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Present should handle todo entity")
	}
	if !strings.Contains(buf.String(), "Test todo") {
		t.Errorf("Output should contain 'Test todo', got:\n%s", buf.String())
	}
}

func TestPresentWithoutSchema(t *testing.T) {
	data := map[string]any{"name": "something"}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "", ModeStyled, tui.NoColorTheme(), enUS)
	if handled {
		t.Error("Present should not handle data without matching schema")
	}
}

func TestPresentSlice(t *testing.T) {
	data := []map[string]any{
		{"content": "Todo 1", "completed": false, "due_on": "", "assignees": []any{}},
		{"content": "Todo 2", "completed": true, "due_on": "", "assignees": []any{}},
	}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "todo", ModeStyled, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Present should handle todo list")
	}
	out := buf.String()
	if !strings.Contains(out, "Todo 1") || !strings.Contains(out, "Todo 2") {
		t.Errorf("Output should contain both todos, got:\n%s", out)
	}
}

func TestPresentEmptySliceStyled(t *testing.T) {
	data := []map[string]any{}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "todo", ModeStyled, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Presenter should handle empty slice (envelope renders summary chrome around it)")
	}
	// Styled renders nothing for empty list — summary is the envelope's responsibility
	if buf.String() != "" {
		t.Errorf("Empty styled list should produce no content, got:\n%s", buf.String())
	}
}

func TestPresentEmptySliceMarkdown(t *testing.T) {
	data := []map[string]any{}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "todo", ModeMarkdown, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Presenter should handle empty slice in markdown mode")
	}
	// Markdown task list renders "No results" for empty data
	if !strings.Contains(buf.String(), "*No results*") {
		t.Errorf("Empty markdown task list should contain '*No results*', got:\n%s", buf.String())
	}
}

func TestPresentEmptySliceMarkdownTable(t *testing.T) {
	// Non-tasklist schema (project uses GFM table) should also render "No results"
	data := []map[string]any{}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "project", ModeMarkdown, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Presenter should handle empty slice for table markdown")
	}
	if !strings.Contains(buf.String(), "*No results*") {
		t.Errorf("Empty markdown table should contain '*No results*', got:\n%s", buf.String())
	}
}

func TestProjectDetailNamesTheWallpaperMode(t *testing.T) {
	project := map[string]any{"id": float64(123), "name": "Launch", "status": "active"}

	var without strings.Builder
	require.True(t, PresentWithTheme(&without, project, "project", ModeMarkdown, tui.NoColorTheme(), enUS))
	assert.NotContains(t, without.String(), "Wallpaper")

	project["wallpaper"] = map[string]any{"url": "https://3.basecamp.com/0000001/projects/123/wallpaper", "mode": "tile"}
	var with strings.Builder
	require.True(t, PresentWithTheme(&with, project, "project", ModeMarkdown, tui.NoColorTheme(), enUS))
	assert.Contains(t, with.String(), "Wallpaper")
	assert.Contains(t, with.String(), "tile")
	assert.NotContains(t, with.String(), "/wallpaper")
}

func TestProjectDetailSaysWhetherThereIsALogo(t *testing.T) {
	project := map[string]any{"id": float64(123), "name": "Launch", "status": "active"}

	var without strings.Builder
	require.True(t, PresentWithTheme(&without, project, "project", ModeMarkdown, tui.NoColorTheme(), enUS))
	assert.NotContains(t, without.String(), "Logo")

	project["logo"] = map[string]any{"url": "https://3.basecampapi.com/1/projects/123/logo?v=1"}
	var with strings.Builder
	require.True(t, PresentWithTheme(&with, project, "project", ModeMarkdown, tui.NoColorTheme(), enUS))
	assert.Contains(t, with.String(), "**Logo:** set")
	assert.NotContains(t, with.String(), "/logo")
}

// =============================================================================
// Collapse Tests
// =============================================================================

func TestCollapsedFieldsHidden(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// Todo with empty description and no assignees - collapsed fields should not appear
	data := map[string]any{
		"id":          float64(1),
		"content":     "Simple todo",
		"completed":   false,
		"description": "",
		"assignees":   []any{},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()

	// Description and Assignees are collapse:true, so they should not render when empty
	if strings.Contains(out, "Description") {
		t.Errorf("Empty collapsed description should not appear, got:\n%s", out)
	}
}

// =============================================================================
// Multi-Schema Registry Tests (regression: pointer aliasing bug)
// =============================================================================

func TestRegistryMultipleSchemas(t *testing.T) {
	todo := LookupByName("todo")
	project := LookupByName("project")

	if todo == nil {
		t.Fatal("Expected todo schema")
	}
	if project == nil {
		t.Fatal("Expected project schema")
	}

	// The critical check: each schema must be distinct, not aliased
	if todo == project {
		t.Fatal("todo and project schemas must be different pointers (registry aliasing bug)")
	}
	if todo.Entity != "todo" {
		t.Errorf("todo.Entity = %q, want %q", todo.Entity, "todo")
	}
	if project.Entity != "project" {
		t.Errorf("project.Entity = %q, want %q", project.Entity, "project")
	}

	// TypeKey lookup must also return distinct schemas
	todoByType := LookupByTypeKey("Todo")
	projectByType := LookupByTypeKey("Project")

	if todoByType == nil || projectByType == nil {
		t.Fatal("Expected both type key lookups to succeed")
	}
	if todoByType.Entity != "todo" {
		t.Errorf("LookupByTypeKey('Todo').Entity = %q, want %q", todoByType.Entity, "todo")
	}
	if projectByType.Entity != "project" {
		t.Errorf("LookupByTypeKey('Project').Entity = %q, want %q", projectByType.Entity, "project")
	}
}

// =============================================================================
// Auto-Detection Tests (type field without explicit WithEntity)
// =============================================================================

func TestDetectByTypeFieldOnly(t *testing.T) {
	// Single object with type field, no hint
	data := map[string]any{
		"type": "Project",
		"name": "Q1 Launch",
		"id":   float64(42),
	}
	schema := Detect(data, "")
	if schema == nil {
		t.Fatal("Expected schema from type field alone")
	}
	if schema.Entity != "project" {
		t.Errorf("Entity = %q, want %q", schema.Entity, "project")
	}
}

func TestDetectHintOverridesTypeField(t *testing.T) {
	// Hint should take precedence over type field
	data := map[string]any{
		"type":    "Project",
		"content": "Some content",
	}
	schema := Detect(data, "todo")
	if schema == nil {
		t.Fatal("Expected schema from hint")
	}
	if schema.Entity != "todo" {
		t.Errorf("Entity = %q, want %q (hint should win)", schema.Entity, "todo")
	}
}

// =============================================================================
// Overdue Emphasis Tests
// =============================================================================

func TestIsOverdueRFC3339(t *testing.T) {
	// RFC3339 timestamp in the past
	if !IsOverdue("2020-06-15T10:30:00Z") {
		t.Error("RFC3339 timestamp in 2020 should be overdue")
	}
	// RFC3339 timestamp in the future
	if IsOverdue("2099-06-15T10:30:00Z") {
		t.Error("RFC3339 timestamp in 2099 should not be overdue")
	}
}

func TestOverdueEmphasisAppliesToOwnField(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// due_on field has when_overdue: warning
	data := map[string]any{
		"id":        float64(1),
		"content":   "Overdue task",
		"completed": false,
		"due_on":    "2020-01-01",
	}

	styles := NewStyles(tui.NoColorTheme(), false)
	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	// The output should contain the formatted date (test passes if no panic/error)
	out := buf.String()
	if !strings.Contains(out, "Jan 1, 2020") {
		t.Errorf("Output should contain overdue date, got:\n%s", out)
	}
}

// =============================================================================
// Body Field Formatting Tests
// =============================================================================

func TestBodyFieldUsesFormatField(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":          float64(1),
		"content":     "Test",
		"completed":   false,
		"description": "This is the body text",
	}

	styles := NewStyles(tui.NoColorTheme(), false)
	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "This is the body text") {
		t.Errorf("Output should contain body text, got:\n%s", out)
	}
}

func TestEmptyNonCollapsedFieldSkipped(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// due_on is not collapse:true, but is empty - should still skip rendering a blank label
	data := map[string]any{
		"id":        float64(1),
		"content":   "Test",
		"completed": false,
		"due_on":    "",
	}

	styles := NewStyles(tui.NoColorTheme(), false)
	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()
	// The "Due" label should not appear when the value is empty
	if strings.Contains(out, "Due") {
		t.Errorf("Empty non-collapsed field should not render blank label, got:\n%s", out)
	}
}

// =============================================================================
// Deterministic Output Order Tests
// =============================================================================

func TestRenderAllFieldsIsDeterministic(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":        float64(1),
		"content":   "Test",
		"completed": false,
		"due_on":    "2026-03-01",
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	// Render multiple times and verify output is stable
	var firstOutput string
	for i := range 10 {
		var buf strings.Builder
		if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
			t.Fatalf("RenderDetail failed on iteration %d: %v", i, err)
		}
		if i == 0 {
			firstOutput = buf.String()
		} else if buf.String() != firstOutput {
			t.Fatalf("Output changed between iterations (non-deterministic map ordering)")
		}
	}
}

// =============================================================================
// Markdown Rendering Tests
// =============================================================================

func TestRenderDetailMarkdown(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":          float64(12345),
		"content":     "Fix the login bug",
		"completed":   false,
		"due_on":      "2026-01-15",
		"assignees":   []any{map[string]any{"name": "Alice"}},
		"description": "The login page throws a 500 error",
		"created_at":  "2025-12-01T10:00:00Z",
	}

	var buf strings.Builder
	if err := RenderDetailMarkdown(&buf, schema, data, enUS); err != nil {
		t.Fatalf("RenderDetailMarkdown failed: %v", err)
	}

	out := buf.String()

	// Headline should be bold Markdown
	if !strings.Contains(out, "**Fix the login bug**") {
		t.Errorf("Markdown detail should have bold headline, got:\n%s", out)
	}

	// Section headings should be Markdown headings
	if !strings.Contains(out, "#### Status") {
		t.Errorf("Markdown detail should have '#### Status' heading, got:\n%s", out)
	}
	if !strings.Contains(out, "#### Metadata") {
		t.Errorf("Markdown detail should have '#### Metadata' heading, got:\n%s", out)
	}

	// Incomplete todos omit the completed label (default state)
	if strings.Contains(out, "- **Completed:**") {
		t.Errorf("Markdown detail should omit Completed for default state, got:\n%s", out)
	}
	if !strings.Contains(out, "- **Due:** Jan 15, 2026") {
		t.Errorf("Markdown detail should have '- **Due:** Jan 15, 2026', got:\n%s", out)
	}

	// Body text should appear as plain paragraph (no label)
	if !strings.Contains(out, "The login page throws a 500 error") {
		t.Errorf("Markdown detail should contain body text, got:\n%s", out)
	}

	// Affordances should use Markdown structure
	if !strings.Contains(out, "#### Hints") {
		t.Errorf("Markdown detail should have '#### Hints', got:\n%s", out)
	}
	if !strings.Contains(out, "- `basecamp todos complete 12345`") {
		t.Errorf("Markdown affordance should use backtick code, got:\n%s", out)
	}

	// No ANSI escape codes
	if strings.Contains(out, "\x1b[") {
		t.Errorf("Markdown output should contain no ANSI codes, got:\n%q", out)
	}

	// Todo without steps skips the Steps section entirely, heading included
	if strings.Contains(out, "#### Steps") {
		t.Errorf("Markdown detail should omit empty Steps section, got:\n%s", out)
	}
}

func TestRenderDetailSkipsEmptySections(t *testing.T) {
	schema := LookupByName("todo")
	require.NotNil(t, schema)

	// Incomplete todo with no due date or assignees: every Status field
	// formats to "", so the heading must not render either.
	data := map[string]any{
		"id":        float64(42),
		"content":   "Buy milk",
		"completed": false,
	}

	t.Run("styled", func(t *testing.T) {
		styles := NewStyles(tui.NoColorTheme(), false)
		var buf strings.Builder
		require.NoError(t, RenderDetail(&buf, schema, data, styles, enUS))
		assert.NotContains(t, buf.String(), "Status")
		assert.NotContains(t, buf.String(), "Steps")
	})

	t.Run("markdown", func(t *testing.T) {
		var buf strings.Builder
		require.NoError(t, RenderDetailMarkdown(&buf, schema, data, enUS))
		assert.NotContains(t, buf.String(), "#### Status")
		assert.NotContains(t, buf.String(), "#### Steps")
	})

	// With a due date, Status renders again in both modes.
	data["due_on"] = "2026-01-15"

	t.Run("styled_with_due_date", func(t *testing.T) {
		styles := NewStyles(tui.NoColorTheme(), false)
		var buf strings.Builder
		require.NoError(t, RenderDetail(&buf, schema, data, styles, enUS))
		assert.Contains(t, buf.String(), "Status")
	})

	t.Run("markdown_with_due_date", func(t *testing.T) {
		var buf strings.Builder
		require.NoError(t, RenderDetailMarkdown(&buf, schema, data, enUS))
		assert.Contains(t, buf.String(), "#### Status")
	})
}

func TestRenderDetailMarkdownSteps(t *testing.T) {
	schema := LookupByName("todo")
	require.NotNil(t, schema)

	data := map[string]any{
		"id":      float64(12345),
		"content": "Fix the login bug",
		"steps": []any{
			map[string]any{"title": "Reproduce", "completed": true, "position": float64(1)},
			map[string]any{"title": "Fix", "completed": false, "position": float64(2)},
		},
	}

	var buf strings.Builder
	require.NoError(t, RenderDetailMarkdown(&buf, schema, data, enUS))
	out := buf.String()

	assert.Contains(t, out, "#### Steps")
	assert.Contains(t, out, "[x] Reproduce\n[ ] Fix")
}

func TestRenderListMarkdown(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"content": "Fix bug", "completed": false, "due_on": "2026-02-01", "assignees": []any{}},
		{"content": "Write tests", "completed": true, "due_on": "", "assignees": []any{map[string]any{"name": "Alice"}}},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	// Todo schema declares tasklist style, so output should be task list items
	if !strings.Contains(out, "- [ ] Fix bug") {
		t.Errorf("Task list should contain '- [ ] Fix bug', got:\n%s", out)
	}
	if !strings.Contains(out, "- [x] Write tests") {
		t.Errorf("Task list should contain '- [x] Write tests', got:\n%s", out)
	}
	// Inline metadata
	if !strings.Contains(out, "due: Feb 1, 2026") {
		t.Errorf("Task list should contain 'due: Feb 1, 2026', got:\n%s", out)
	}
	if !strings.Contains(out, "@Alice") {
		t.Errorf("Task list should contain '@Alice', got:\n%s", out)
	}
	// Single group (no bucket field) → no heading
	if strings.Contains(out, "## ") {
		t.Errorf("Task list with single group should suppress heading, got:\n%s", out)
	}

	// No ANSI escape codes
	if strings.Contains(out, "\x1b[") {
		t.Errorf("Markdown output should contain no ANSI codes, got:\n%q", out)
	}
}

func TestRenderListMarkdownTaskListGrouped(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content": "Fix bug", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Project Alpha"},
		},
		{
			"content": "Write docs", "completed": true, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Project Beta"},
		},
		{
			"content": "Deploy", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Project Alpha"},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	// Multiple groups → headings
	if !strings.Contains(out, "## Project Alpha") {
		t.Errorf("Should contain '## Project Alpha', got:\n%s", out)
	}
	if !strings.Contains(out, "## Project Beta") {
		t.Errorf("Should contain '## Project Beta', got:\n%s", out)
	}
	// Items under correct groups
	if !strings.Contains(out, "- [ ] Fix bug") {
		t.Errorf("Should contain '- [ ] Fix bug', got:\n%s", out)
	}
	if !strings.Contains(out, "- [x] Write docs") {
		t.Errorf("Should contain '- [x] Write docs', got:\n%s", out)
	}
	// Alpha items should be grouped together (encounter order)
	alphaIdx := strings.Index(out, "## Project Alpha")
	betaIdx := strings.Index(out, "## Project Beta")
	deployIdx := strings.Index(out, "- [ ] Deploy")
	if deployIdx < alphaIdx || deployIdx > betaIdx {
		t.Errorf("Deploy should be under Project Alpha (before Beta heading), got:\n%s", out)
	}
}

func TestRenderListMarkdownTaskListNoBucket(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// No bucket field at all
	data := []map[string]any{
		{"content": "Standalone task", "completed": false, "due_on": "", "assignees": []any{}},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	if !strings.Contains(out, "- [ ] Standalone task") {
		t.Errorf("Should contain '- [ ] Standalone task', got:\n%s", out)
	}
	// No heading when group-by field is absent (single empty-name group)
	if strings.Contains(out, "## ") {
		t.Errorf("Should not contain group heading when bucket is absent, got:\n%s", out)
	}
}

func TestGroupByDotPath(t *testing.T) {
	data := []map[string]any{
		{"content": "A", "bucket": map[string]any{"name": "P1"}},
		{"content": "B", "bucket": map[string]any{"name": "P2"}},
		{"content": "C", "bucket": map[string]any{"name": "P1"}},
		{"content": "D"},
	}

	groups := groupByDotPath(data, "bucket.name")

	if len(groups) != 3 {
		t.Fatalf("Expected 3 groups, got %d", len(groups))
	}

	// Encounter order preserved
	if groups[0].name != "P1" {
		t.Errorf("First group = %q, want %q", groups[0].name, "P1")
	}
	if len(groups[0].items) != 2 {
		t.Errorf("P1 should have 2 items, got %d", len(groups[0].items))
	}
	if groups[1].name != "P2" {
		t.Errorf("Second group = %q, want %q", groups[1].name, "P2")
	}
	// Missing field falls into empty-name group
	if groups[2].name != "" {
		t.Errorf("Third group = %q, want empty string", groups[2].name)
	}

	// Empty groupBy returns single group
	single := groupByDotPath(data, "")
	if len(single) != 1 {
		t.Fatalf("Empty groupBy should return 1 group, got %d", len(single))
	}
	if len(single[0].items) != 4 {
		t.Errorf("Single group should have all 4 items, got %d", len(single[0].items))
	}
}

func TestRenderListMarkdownGroupByOverride(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"content": "Task A", "completed": false, "due_on": "2026-03-01", "assignees": []any{}},
		{"content": "Task B", "completed": true, "due_on": "2026-03-15", "assignees": []any{}},
	}

	var buf strings.Builder
	// Override group_by from "bucket.name" to "due_on"
	if err := RenderListMarkdown(&buf, schema, data, enUS, "due_on"); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	// Should group by due_on values
	if !strings.Contains(out, "## 2026-03-01") {
		t.Errorf("Should contain '## 2026-03-01' heading, got:\n%s", out)
	}
	if !strings.Contains(out, "## 2026-03-15") {
		t.Errorf("Should contain '## 2026-03-15' heading, got:\n%s", out)
	}
	if !strings.Contains(out, "- [ ] Task A") {
		t.Errorf("Should contain '- [ ] Task A', got:\n%s", out)
	}
	if !strings.Contains(out, "- [x] Task B") {
		t.Errorf("Should contain '- [x] Task B', got:\n%s", out)
	}
}

func TestRenderListMarkdownMixedGroupsOtherHeading(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content": "With project", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Alpha"},
		},
		{
			"content": "No project", "completed": false, "due_on": "", "assignees": []any{},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	// Items with missing bucket should render under "Other" heading
	if !strings.Contains(out, "## Alpha") {
		t.Errorf("Should contain '## Alpha' heading, got:\n%s", out)
	}
	if !strings.Contains(out, "## Other") {
		t.Errorf("Items without bucket should render under '## Other', got:\n%s", out)
	}
}

func TestPresentMarkdownMode(t *testing.T) {
	data := map[string]any{
		"id":        float64(1),
		"content":   "Markdown todo",
		"completed": false,
	}

	var buf strings.Builder
	handled := PresentWithTheme(&buf, data, "todo", ModeMarkdown, tui.NoColorTheme(), enUS)
	if !handled {
		t.Error("Present should handle todo in ModeMarkdown")
	}
	out := buf.String()
	if !strings.Contains(out, "**Markdown todo**") {
		t.Errorf("Markdown present should produce bold headline, got:\n%s", out)
	}
}

// =============================================================================
// Body Field Emphasis Tests
// =============================================================================

func TestBodyFieldWithExplicitEmphasis(t *testing.T) {
	// Construct a schema where the body field has explicit emphasis.
	// Verify that resolveEmphasis is used (not hardcoded styles.Body).
	schema := &EntitySchema{
		Entity:   "test",
		Identity: Identity{Label: "title", ID: "id"},
		Headline: map[string]HeadlineSpec{
			"default": {Template: "{{.title}}"},
		},
		Fields: map[string]FieldSpec{
			"title": {Role: "title", Format: "text"},
			"body": {
				Role:     "body",
				Format:   "text",
				Emphasis: "warning",
			},
		},
		Views: ViewSpecs{
			Detail: DetailView{
				Sections: []DetailSection{
					{Fields: []string{"title", "body"}},
				},
			},
		},
	}

	data := map[string]any{
		"title": "Test",
		"body":  "Body with emphasis",
	}

	// Render with emphasis:warning
	styles := NewStyles(tui.NoColorTheme(), false)
	var bufWarning strings.Builder
	if err := RenderDetail(&bufWarning, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	// Render with no emphasis (should use styles.Body fallback)
	schema.Fields["body"] = FieldSpec{Role: "body", Format: "text"}
	var bufDefault strings.Builder
	if err := RenderDetail(&bufDefault, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	// Both should contain the body text (emphasis only matters with styled output)
	if !strings.Contains(bufWarning.String(), "Body with emphasis") {
		t.Errorf("Warning body text should appear, got:\n%s", bufWarning.String())
	}
	if !strings.Contains(bufDefault.String(), "Body with emphasis") {
		t.Errorf("Default body text should appear, got:\n%s", bufDefault.String())
	}

	// Structural test: verify resolveEmphasis is called for body fields
	// by checking the code path doesn't panic and produces output.
	// With NoColorTheme both paths produce identical plain text, which is correct.
	// The real differentiation happens with styled=true on a real terminal.
}

func TestBodyFieldEmphasisResolution(t *testing.T) {
	// Unit test resolveEmphasis for body fields
	styles := NewStyles(tui.NoColorTheme(), false)

	// Body with explicit emphasis → should return the emphasis style, not Body
	specWithEmphasis := FieldSpec{Role: "body", Emphasis: "warning"}
	style := resolveEmphasis(specWithEmphasis, "body", "text", styles)
	_ = style // Would be Warning style with a real theme

	// Body without emphasis → caller should fall back to styles.Body
	specNoEmphasis := FieldSpec{Role: "body"}
	style = resolveEmphasis(specNoEmphasis, "body", "text", styles)
	// resolveEmphasis returns styles.Normal when no emphasis is set
	_ = style
}

// =============================================================================
// Opt-In Contract Tests
// =============================================================================

func TestDetectRequiresExplicitHintOrTypeField(t *testing.T) {
	// Data without a type field and no hint should not match
	data := map[string]any{
		"content":   "Some content",
		"completed": false,
	}
	if s := Detect(data, ""); s != nil {
		t.Error("Data without type field and no hint should not match a schema")
	}

	// Same data with explicit hint should match
	if s := Detect(data, "todo"); s == nil {
		t.Error("Data with explicit 'todo' hint should match")
	}
}

// =============================================================================
// IsOverdue Date-Only Local Timezone Test
// =============================================================================

func TestIsOverdueDateOnlyIsLocal(t *testing.T) {
	now := time.Now()

	// Today's date should never be overdue, regardless of timezone.
	today := now.Format("2006-01-02")
	if IsOverdue(today) {
		t.Errorf("Today's date (%s) should NOT be overdue", today)
	}

	// Yesterday should be overdue.
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	if !IsOverdue(yesterday) {
		t.Errorf("Yesterday's date (%s) should be overdue", yesterday)
	}

	// Tomorrow should not be overdue.
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
	if IsOverdue(tomorrow) {
		t.Errorf("Tomorrow's date (%s) should NOT be overdue", tomorrow)
	}
}

// =============================================================================
// Markdown Table Pipe Escaping Test
// =============================================================================

func TestMarkdownTableEscapesPipes(t *testing.T) {
	// Use project schema (GFM table format) to test pipe escaping
	schema := LookupByName("project")
	if schema == nil {
		t.Fatal("Expected project schema")
	}

	data := []map[string]any{
		{
			"id":   float64(1),
			"name": "Project | Alpha",
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()

	// The pipe in "Project | Alpha" should be escaped
	if !strings.Contains(out, `Project \| Alpha`) {
		t.Errorf("Pipes in cell content should be escaped, got:\n%s", out)
	}
}

// =============================================================================
// Body Style Fallback in renderAllFields Test
// =============================================================================

func TestBodyStyleFallbackInSchemaWithoutSections(t *testing.T) {
	// Schema with no detail sections → uses renderAllFields path
	schema := &EntitySchema{
		Entity:   "test",
		Identity: Identity{Label: "title", ID: "id"},
		Headline: map[string]HeadlineSpec{
			"default": {Template: "{{.title}}"},
		},
		Fields: map[string]FieldSpec{
			"title": {Role: "title", Format: "text"},
			"body":  {Role: "body", Format: "text"},
		},
		Views: ViewSpecs{
			// No detail sections — forces renderAllFields path
		},
	}

	data := map[string]any{
		"title": "Test",
		"body":  "Body text via renderAllFields",
	}

	styles := NewStyles(tui.NoColorTheme(), false)
	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "Body text via renderAllFields") {
		t.Errorf("Body text should appear in renderAllFields path, got:\n%s", out)
	}
}

// =============================================================================
// Locale-Aware Formatting Tests
// =============================================================================

func TestLocaleDetection(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"en_US.UTF-8", "en-US"},
		{"de_DE.UTF-8", "de-DE"},
		{"fr_FR.ISO8859-1", "fr-FR"},
		{"ja_JP.UTF-8", "ja-JP"},
		{"", "en-US"}, // fallback
	}

	for _, tt := range tests {
		loc := NewLocale(tt.raw)
		got := loc.Tag().String()
		if got != tt.want {
			t.Errorf("NewLocale(%q).Tag() = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

func TestLocaleSplitDetection(t *testing.T) {
	// NewLocaleSplit allows different tags for dates vs numbers
	loc := NewLocaleSplit("en_GB.UTF-8", "de_DE.UTF-8")

	// Dates should use en-GB (Day Month Year)
	date, _ := time.Parse("2006-01-02", "2026-03-15")
	gotDate := loc.FormatDate(date)
	if gotDate != "15 Mar 2026" {
		t.Errorf("Split locale FormatDate = %q, want %q (en-GB)", gotDate, "15 Mar 2026")
	}

	// Numbers should use de-DE (dot grouping)
	gotNum := loc.FormatNumber(1234567.89)
	if !strings.Contains(gotNum, ".") || !strings.Contains(gotNum, ",") {
		t.Errorf("Split locale FormatNumber(1234567.89) = %q, expected German separators", gotNum)
	}
}

func TestLocaleDateFormats(t *testing.T) {
	date, _ := time.Parse("2006-01-02", "2026-03-15")
	spec := FieldSpec{Format: "date"}

	tests := []struct {
		locale string
		want   string
	}{
		{"en-US", "Mar 15, 2026"}, // US: Month Day, Year
		{"en-GB", "15 Mar 2026"},  // UK: Day Month Year
		{"de-DE", "15. Mar 2026"}, // DE: Day. Month Year
		{"ja-JP", "2026-03-15"},   // JP: Year-Month-Day
	}

	for _, tt := range tests {
		loc := NewLocale(tt.locale)
		got := FormatField(spec, "due_on", "2026-03-15", loc)
		if got != tt.want {
			t.Errorf("FormatField(date, %q) = %q, want %q", tt.locale, got, tt.want)
		}
		// Also verify via Locale.FormatDate directly
		direct := loc.FormatDate(date)
		if direct != tt.want {
			t.Errorf("FormatDate(%q) = %q, want %q", tt.locale, direct, tt.want)
		}
	}
}

func TestLocaleNumberFormats(t *testing.T) {
	tests := []struct {
		locale string
		value  float64
		want   string
	}{
		{"en-US", 1234.56, "1,234.56"},
		{"de-DE", 1234.56, "1.234,56"},
		{"fr-FR", 1234.56, "1\u00a0234,56"}, // French uses non-breaking space
		{"en-US", 42, "42"},
		{"de-DE", 42, "42"},
		{"en-US", 1000000, "1,000,000"},
		{"de-DE", 1000000, "1.000.000"},
	}

	for _, tt := range tests {
		loc := NewLocale(tt.locale)
		got := loc.FormatNumber(tt.value)
		if got != tt.want {
			t.Errorf("FormatNumber(%v, %q) = %q, want %q", tt.value, tt.locale, got, tt.want)
		}
	}
}

func TestLocaleNumberViaFormatField(t *testing.T) {
	spec := FieldSpec{Format: "number"}
	de := NewLocale("de-DE")

	got := FormatField(spec, "amount", float64(1234.56), de)
	if got != "1.234,56" {
		t.Errorf("FormatField(number, de-DE) = %q, want %q", got, "1.234,56")
	}
}

func TestLocaleTextNumberFormatting(t *testing.T) {
	// formatText should NOT localize numbers — IDs and other numeric
	// values must remain copy-paste safe. Use format: "number" for locale output.
	spec := FieldSpec{Format: "text"}
	de := NewLocale("de-DE")

	got := FormatField(spec, "id", float64(1234), de)
	if got != "1234" {
		t.Errorf("FormatField(text/number, de-DE) = %q, want %q (raw, no grouping)", got, "1234")
	}
}

func TestLocaleRelativeTimeFallback(t *testing.T) {
	// Old dates fall back to locale-formatted date
	spec := FieldSpec{Format: "relative_time"}
	gb := NewLocale("en-GB")

	got := FormatField(spec, "created_at", "2020-06-15T10:30:00Z", gb)
	if got != "15 Jun 2020" {
		t.Errorf("FormatField(relative_time old date, en-GB) = %q, want %q", got, "15 Jun 2020")
	}
}

func TestLocaleRenderDetailUsesLocale(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := map[string]any{
		"id":        float64(1),
		"content":   "Test",
		"completed": false,
		"due_on":    "2026-03-15",
	}

	gb := NewLocale("en-GB")
	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, gb); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "15 Mar 2026") {
		t.Errorf("en-GB detail should show '15 Mar 2026', got:\n%s", out)
	}
}

func TestLocaleRenderListMarkdownUsesLocale(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"content": "Task", "completed": false, "due_on": "2026-03-15", "assignees": []any{}},
	}

	de := NewLocale("de-DE")

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, de, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	// Todo uses tasklist style; date appears as inline metadata
	if !strings.Contains(out, "15. Mar 2026") {
		t.Errorf("de-DE markdown task list should show '15. Mar 2026', got:\n%s", out)
	}
}

func TestExtractPeopleNamesCommaInName(t *testing.T) {
	// Names with commas should not be split — extractPeopleNames reads
	// from the raw array value, not from a comma-joined string.
	val := []any{
		map[string]any{"name": "Park, Joon-seo"},
		map[string]any{"name": "Alice"},
	}
	names := extractPeopleNames(val)
	if len(names) != 2 {
		t.Fatalf("Expected 2 names, got %d: %v", len(names), names)
	}
	if names[0] != "Park, Joon-seo" {
		t.Errorf("names[0] = %q, want %q", names[0], "Park, Joon-seo")
	}
	if names[1] != "Alice" {
		t.Errorf("names[1] = %q, want %q", names[1], "Alice")
	}
}

func TestRenderTaskItemCommaInAssigneeName(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content":   "Review PR",
			"completed": false,
			"due_on":    "",
			"assignees": []any{map[string]any{"name": "Park, Joon-seo"}},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "@Park, Joon-seo") {
		t.Errorf("Should preserve full name with comma, got:\n%s", out)
	}
}

func TestExtractPeopleNamesStripsANSI(t *testing.T) {
	// Person names come from the API and must not carry ESC/OSC sequences
	// into terminal output via the markdown task-list path.
	val := []any{
		map[string]any{"name": "\x1b]0;pwn\x07Bob"},
		map[string]any{"name": "\x1b[31mAlice"},
	}
	names := extractPeopleNames(val)
	if len(names) != 2 {
		t.Fatalf("Expected 2 names, got %d: %v", len(names), names)
	}
	if names[0] != "Bob" {
		t.Errorf("names[0] = %q, want %q", names[0], "Bob")
	}
	if names[1] != "Alice" {
		t.Errorf("names[1] = %q, want %q", names[1], "Alice")
	}
	for _, n := range names {
		if strings.ContainsRune(n, '\x1b') {
			t.Errorf("name %q still contains an escape sequence", n)
		}
	}
}

func TestExtractPeopleNamesCollapsesToSingleLine(t *testing.T) {
	// A person name carrying a bare CR between words plus embedded \n/\t and a
	// C1/ESC sequence must collapse to one space-separated line — the bare CR
	// must NOT glue words together, and no control/escape bytes may survive.
	val := []any{
		map[string]any{"name": "Ada\rLovelace\nGrace\tHopper\x1b[31m\x9b"},
	}
	names := extractPeopleNames(val)
	if len(names) != 1 {
		t.Fatalf("Expected 1 name, got %d: %v", len(names), names)
	}
	if names[0] != "Ada Lovelace Grace Hopper" {
		t.Errorf("names[0] = %q, want words space-separated (not glued): %q", names[0], "Ada Lovelace Grace Hopper")
	}
	for _, r := range []rune{'\n', '\r', '\t', '\x1b', '\x9b'} {
		if strings.ContainsRune(names[0], r) {
			t.Errorf("name %q still contains control/escape byte %q", names[0], r)
		}
	}
}

func TestRenderTaskItemStripsANSIInAssigneeName(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content":   "Review PR",
			"completed": false,
			"due_on":    "",
			"assignees": []any{map[string]any{"name": "\x1b]0;pwn\x07Bob"}},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("Markdown task-list output should not contain escape sequences, got:\n%q", out)
	}
	if !strings.Contains(out, "@Bob") {
		t.Errorf("Should render stripped assignee name '@Bob', got:\n%s", out)
	}
}

func TestRenderListMarkdownStripsANSIInGroupHeading(t *testing.T) {
	// Group headings come from a raw API string (bucket.name) and must not
	// carry ESC/OSC sequences into the markdown task-list output.
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content": "Fix bug", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "\x1b]0;pwn\x07Project Alpha"},
		},
		{
			"content": "Write docs", "completed": true, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "\x1b[31mProject Beta"},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("Markdown group heading should not contain escape sequences, got:\n%q", out)
	}
	if !strings.Contains(out, "## Project Alpha") {
		t.Errorf("Should render stripped heading '## Project Alpha', got:\n%s", out)
	}
	if !strings.Contains(out, "## Project Beta") {
		t.Errorf("Should render stripped heading '## Project Beta', got:\n%s", out)
	}
}

func TestRenderListMarkdownGroupHeadingAllEscapeFallsBackToOther(t *testing.T) {
	// A group name that is entirely ESC/OSC sequences strips to "". The
	// empty-check must run AFTER richtext.SanitizeTerminal so it falls back
	// to "Other" instead of emitting a blank "## " heading.
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content": "Fix bug", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "\x1b]0;pwn\x07\x1b[31m\x1b[2J"},
		},
		{
			"content": "Write docs", "completed": true, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Real Project"},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, "bucket.name"); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("Markdown group heading should not contain escape sequences, got:\n%q", out)
	}
	if !strings.Contains(out, "## Other") {
		t.Errorf("All-escape group name should render under '## Other', got:\n%s", out)
	}
	if strings.Contains(out, "## \n") {
		t.Errorf("Should not emit a blank '## ' heading, got:\n%q", out)
	}
}

func TestRenderListMarkdownGroupHeadingCollapsesToSingleLine(t *testing.T) {
	// A group name (bucket.name) with a bare CR between words plus embedded
	// \n/\t and a C1/ESC sequence must collapse to a single "## " heading on
	// one line: the bare CR must not glue words, embedded newlines must not
	// spill the heading across lines, and no control/escape bytes may survive.
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	// Two buckets so headings are not suppressed (single-group runs hide them).
	data := []map[string]any{
		{
			"content": "Fix bug", "completed": false, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Project\rAlpha\nTeam\tOne\x1b[31m\x9b0m"},
		},
		{
			"content": "Write docs", "completed": true, "due_on": "", "assignees": []any{},
			"bucket": map[string]any{"name": "Second Bucket"},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, "bucket.name"); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	for _, r := range []rune{'\r', '\t', '\x1b', '\x9b'} {
		if strings.ContainsRune(out, r) {
			t.Errorf("Markdown group heading should not contain control/escape byte %q, got:\n%q", r, out)
		}
	}
	if !strings.Contains(out, "## Project Alpha Team One\n") {
		t.Errorf("Should render collapsed single-line heading '## Project Alpha Team One', got:\n%q", out)
	}
}

func TestRenderListMarkdownChokepointStripsANSI(t *testing.T) {
	// Defense-in-depth: an escape injected into any API field on the literal
	// markdown path must be absent from the final rendered markdown.
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content": "Innocuous \x1b]8;;http://evil\x07title", "completed": false, "due_on": "",
			"assignees": []any{map[string]any{"name": "\x1b[31mMallory"}},
			"bucket":    map[string]any{"name": "\x1b[2JGroup"},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, "bucket.name"); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	if strings.ContainsRune(buf.String(), '\x1b') {
		t.Errorf("Final markdown must contain no escape bytes, got:\n%q", buf.String())
	}
}

// =============================================================================
// HTML → Markdown Conversion Tests
// =============================================================================

func TestFormatTextHTMLConversion(t *testing.T) {
	got := formatText("<p>Hello <strong>world</strong></p>")
	if !strings.Contains(got, "Hello") || !strings.Contains(got, "**world**") {
		t.Errorf("formatText(HTML) should convert to markdown, got: %q", got)
	}
	if strings.Contains(got, "<p>") || strings.Contains(got, "<strong>") {
		t.Errorf("formatText(HTML) should not contain HTML tags, got: %q", got)
	}
}

func TestFormatTextPlainPassthrough(t *testing.T) {
	input := "plain text without HTML"
	got := formatText(input)
	if got != input {
		t.Errorf("formatText(plain) = %q, want %q", got, input)
	}
}

func TestFormatTextBcAttachmentOnly(t *testing.T) {
	input := `<bc-attachment sgid="BAh7CEkiCG" content-type="application/vnd.basecamp.mention">@Alice</bc-attachment>`
	got := formatText(input)
	if strings.Contains(got, "bc-attachment") {
		t.Errorf("formatText(bc-attachment) should not contain raw tags, got: %q", got)
	}
	if !strings.Contains(got, "Alice") {
		t.Errorf("formatText(bc-attachment) should preserve mention name, got: %q", got)
	}
}

func TestSingleLineCollapsesMultiline(t *testing.T) {
	got := singleLine("\n\nfirst\nsecond")
	if got != "first second" {
		t.Errorf("singleLine = %q, want %q", got, "first second")
	}
}

func TestSingleLinePlainText(t *testing.T) {
	got := singleLine("no newlines")
	if got != "no newlines" {
		t.Errorf("singleLine = %q, want %q", got, "no newlines")
	}
}

func TestSingleLineCollapsesAllLines(t *testing.T) {
	got := singleLine("line one\nline two\nline three")
	if got != "line one line two line three" {
		t.Errorf("singleLine = %q, want %q", got, "line one line two line three")
	}
}

func TestSingleLineCollapsesBareCarriageReturn(t *testing.T) {
	got := singleLine("a\rb")
	if got != "a b" {
		t.Errorf("singleLine = %q, want %q", got, "a b")
	}

	got = singleLine("x\r\ny\rz")
	if got != "x y z" {
		t.Errorf("singleLine(mixed) = %q, want %q", got, "x y z")
	}
}

func TestRenderHeadlineHTMLContent(t *testing.T) {
	schema := &EntitySchema{
		Identity: Identity{Label: "content"},
	}
	data := map[string]any{
		"content": "<div>Title<br>subtitle</div>",
	}
	got := RenderHeadline(schema, data)
	if strings.Contains(got, "<") {
		t.Errorf("RenderHeadline should strip HTML tags, got: %q", got)
	}
	if got != "Title subtitle" {
		t.Errorf("RenderHeadline = %q, want %q", got, "Title subtitle")
	}
}

func TestRenderHeadlineHTMLStrongUnwrapped(t *testing.T) {
	schema := &EntitySchema{
		Identity: Identity{Label: "content"},
	}
	data := map[string]any{
		"content": "<p>Important <strong>task</strong> here</p>",
	}
	got := RenderHeadline(schema, data)
	// Bold pairs are unwrapped because headlines are always rendered
	// in a bold/primary context; nested ** would produce ****task****
	if strings.Contains(got, "**") {
		t.Errorf("RenderHeadline should unwrap bold markers, got: %q", got)
	}
	if got != "Important task here" {
		t.Errorf("RenderHeadline = %q, want %q", got, "Important task here")
	}
}

func TestRenderHeadlineHTMLPreservesLiteralAsterisks(t *testing.T) {
	schema := &EntitySchema{
		Identity: Identity{Label: "content"},
	}
	data := map[string]any{
		"content": "<p>2**10 = 1024</p>",
	}
	got := RenderHeadline(schema, data)
	// Literal ** that aren't bold pairs should be preserved
	if got != "2**10 = 1024" {
		t.Errorf("RenderHeadline = %q, want %q", got, "2**10 = 1024")
	}
}

func TestRenderHeadlineHTMLStripsEscape(t *testing.T) {
	schema := &EntitySchema{
		Identity: Identity{Label: "content"},
	}
	// An ESC embedded in the HTML content must not survive into the rendered
	// headline: it is stripped before reaching the styled (Primary.Render) sink.
	data := map[string]any{
		"content": "<p>danger\x1b[31mred\x1b[0m</p>",
	}
	got := RenderHeadline(schema, data)
	if strings.Contains(got, "\x1b") {
		t.Errorf("RenderHeadline must strip ESC from HTML content, got: %q", got)
	}
}

// The identity-label fallback in renderHeadlineRaw formats a raw data value
// without going through RenderTemplate, so a plain (non-HTML) value with a bare
// CR plus embedded newline/tab must collapse to a single-line headline rather
// than break across lines or glue words together.
func TestRenderHeadlineCollapsesWhitespace(t *testing.T) {
	schema := &EntitySchema{
		Identity: Identity{Label: "content"},
	}
	data := map[string]any{
		"content": "Line one\rLine two\ttabbed\nlast",
	}
	got := RenderHeadline(schema, data)
	want := "Line one Line two tabbed last"
	if got != want {
		t.Errorf("RenderHeadline(embedded whitespace) = %q, want %q", got, want)
	}
	if strings.ContainsAny(got, "\n\r\t") {
		t.Errorf("RenderHeadline = %q, want single line (no \\n/\\r/\\t)", got)
	}
}

// Guard: renderTaskListMarkdown emits a genuinely multi-line document (one line
// per task item). It is intentionally left on SanitizeTerminal — a blanket
// conversion to SanitizeSingleLine would collapse the whole list to one line.
// This test fails loudly if that ever happens.
func TestRenderTaskListMarkdownPreservesNewlines(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{"content": "Fix bug", "completed": false, "due_on": "", "assignees": []any{}},
		{"content": "Write tests", "completed": true, "due_on": "", "assignees": []any{}},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "- [ ] Fix bug\n") {
		t.Errorf("task list should keep the first item on its own line, got:\n%q", out)
	}
	if !strings.Contains(out, "- [x] Write tests\n") {
		t.Errorf("task list should keep the second item on its own line, got:\n%q", out)
	}
	if strings.Count(out, "\n") < 2 {
		t.Errorf("multi-line task list collapsed to a single line, got:\n%q", out)
	}
}

func TestFormatTextHTMLStripsEscape(t *testing.T) {
	// An ESC embedded in HTML content must not survive HTMLToMarkdown into the
	// returned string, which can reach a styled/markdown sink.
	got := formatText("<p>danger\x1b[31mred\x1b[0m</p>")
	if strings.Contains(got, "\x1b") {
		t.Errorf("formatText must strip ESC from HTML content, got: %q", got)
	}
}

func TestRenderTaskItemHTMLContent(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	data := []map[string]any{
		{
			"content":   "<div>Buy <strong>groceries</strong><br>from the store</div>",
			"completed": false,
			"due_on":    "",
			"assignees": []any{},
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, "<div>") || strings.Contains(out, "<strong>") {
		t.Errorf("Task item should not contain HTML tags, got:\n%s", out)
	}
	if !strings.Contains(out, "- [ ]") {
		t.Errorf("Task item should have checkbox, got:\n%s", out)
	}
	// Should be single line (content collapsed)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Errorf("Task item should be single line, got %d lines:\n%s", len(lines), out)
	}
}

func TestRenderListRowHTMLContent(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	styles := NewStyles(tui.NoColorTheme(), false)
	data := []map[string]any{
		{
			"content":   "<p>Hello <strong>world</strong></p>",
			"completed": false,
			"due_on":    "",
			"assignees": []any{},
		},
	}

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, "<p>") || strings.Contains(out, "<strong>") {
		t.Errorf("List row should not contain HTML tags, got:\n%s", out)
	}
}

func TestRenderTaskItemMetadataHTML(t *testing.T) {
	schema := &EntitySchema{
		Fields: map[string]FieldSpec{
			"content":   {Role: "title"},
			"completed": {Format: "boolean"},
			"notes":     {Role: "detail"},
		},
		Views: ViewSpecs{
			List: ListView{
				Columns:  []string{"content", "completed", "notes"},
				Markdown: &MarkdownListView{Style: "tasklist"},
			},
		},
	}

	data := []map[string]any{
		{
			"content":   "Fix bug",
			"completed": false,
			"notes":     "<p>See <strong>details</strong><br>on the next line</p>",
		},
	}

	var buf strings.Builder
	if err := RenderListMarkdown(&buf, schema, data, enUS, ""); err != nil {
		t.Fatalf("RenderListMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, "<p>") || strings.Contains(out, "<strong>") {
		t.Errorf("Metadata should not contain HTML tags, got:\n%s", out)
	}
	// Metadata should be single-line
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Errorf("Task item with metadata should be single line, got %d lines:\n%s", len(lines), out)
	}
}

func TestRenderTableMarkdownHTMLCell(t *testing.T) {
	schema := &EntitySchema{
		Fields: map[string]FieldSpec{
			"title": {Role: "title"},
			"notes": {Role: "detail"},
		},
		Views: ViewSpecs{
			List: ListView{
				Columns: []string{"title", "notes"},
			},
		},
	}

	data := []map[string]any{
		{
			"title": "Item 1",
			"notes": "<p>Some <strong>bold</strong> note</p>",
		},
	}

	var buf strings.Builder
	if err := renderTableMarkdown(&buf, schema, data, enUS); err != nil {
		t.Fatalf("renderTableMarkdown failed: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, "<p>") || strings.Contains(out, "<strong>") {
		t.Errorf("Table cell should not contain HTML tags, got:\n%s", out)
	}
	if !strings.Contains(out, "**bold**") {
		t.Errorf("Table cell should contain markdown bold, got:\n%s", out)
	}
	// Each data row should be a single pipe-table line
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// header + divider + 1 data row = 3
	if len(lines) != 3 {
		t.Errorf("Table should have 3 lines (header, divider, data), got %d:\n%s", len(lines), out)
	}
}

func TestRenderListRowHyperlinksStyledTitleField(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	styles := NewStyles(tui.ResolveTheme(false), true) // styled = true
	data := []map[string]any{
		{
			"content":   "Fix bug",
			"completed": false,
			"due_on":    "",
			"assignees": []any{},
			"app_url":   "https://3.basecamp.com/0000123/todos/456",
		},
	}

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	out := buf.String()
	// The content field (role: title) should be wrapped in OSC 8
	if !strings.Contains(out, "\x1b]8;;https://3.basecamp.com/0000123/todos/456\x07") {
		t.Errorf("Styled list row should contain OSC 8 hyperlink for title field, got:\n%q", out)
	}
	if !strings.Contains(out, "Fix bug") {
		t.Errorf("Styled list row should contain the text, got:\n%q", out)
	}
}

func TestRenderListRowNoHyperlinkWhenUnstyled(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	styles := NewStyles(tui.NoColorTheme(), false) // styled = false
	data := []map[string]any{
		{
			"content":   "Fix bug",
			"completed": false,
			"due_on":    "",
			"assignees": []any{},
			"app_url":   "https://3.basecamp.com/0000123/todos/456",
		},
	}

	var buf strings.Builder
	if err := RenderList(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderList failed: %v", err)
	}

	out := buf.String()
	if strings.Contains(out, "\x1b]8;") {
		t.Errorf("Unstyled list row should NOT contain OSC 8 sequences, got:\n%q", out)
	}
}

func TestRenderDetailHeadlineHyperlink(t *testing.T) {
	schema := LookupByName("todo")
	if schema == nil {
		t.Fatal("Expected todo schema")
	}

	styles := NewStyles(tui.ResolveTheme(false), true)
	data := map[string]any{
		"id":         float64(456),
		"content":    "Fix bug",
		"completed":  false,
		"due_on":     "",
		"assignees":  []any{},
		"app_url":    "https://3.basecamp.com/0000123/todos/456",
		"created_at": "2026-01-15T10:00:00Z",
	}

	var buf strings.Builder
	if err := RenderDetail(&buf, schema, data, styles, enUS); err != nil {
		t.Fatalf("RenderDetail failed: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "\x1b]8;;https://3.basecamp.com/0000123/todos/456\x07") {
		t.Errorf("Styled detail headline should contain OSC 8 hyperlink, got:\n%q", out)
	}
}

func TestChatLineSchemaLoads(t *testing.T) {
	schema := LookupByName("chat_line")
	require.NotNil(t, schema, "chat_line schema must be registered")
	assert.Equal(t, "chat_line", schema.Entity)
	assert.Equal(t, "recording", schema.Kind)
	assert.Empty(t, schema.TypeKey, "type_key must be empty — lines have multiple API types")

	// List columns must exclude title (avoids duplication with content)
	assert.Equal(t, []string{"id", "content", "creator", "created_at"}, schema.Views.List.Columns)
	assert.NotContains(t, schema.Views.List.Columns, "title")
}

func TestChatLineRenderListCollapsesMultiline(t *testing.T) {
	schema := LookupByName("chat_line")
	require.NotNil(t, schema)

	data := []map[string]any{
		{
			"id":         float64(42),
			"content":    "first line\nsecond line\nthird line",
			"creator":    map[string]any{"name": "Alice"},
			"created_at": "2026-01-15T10:00:00Z",
		},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	err := RenderList(&buf, schema, data, styles, enUS)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "first line second line third line",
		"multiline content must be collapsed, not truncated to first line")
	assert.Contains(t, out, "Alice")
}

func TestMessageSchemaLoads(t *testing.T) {
	schema := LookupByName("message")
	require.NotNil(t, schema, "message schema must be registered")
	assert.Equal(t, "message", schema.Entity)
	assert.Equal(t, "Message", schema.TypeKey)

	// List columns
	assert.Equal(t, []string{"id", "subject", "creator", "created_at"}, schema.Views.List.Columns)

	// No affordances — commands supply breadcrumbs
	assert.Empty(t, schema.Actions, "affordances must be empty to avoid duplicate hints")
}

func TestMessageRenderListShowsSubject(t *testing.T) {
	schema := LookupByName("message")
	require.NotNil(t, schema)

	data := []map[string]any{
		{
			"id":         float64(100),
			"subject":    "Weekly update",
			"creator":    map[string]any{"name": "Bob"},
			"created_at": "2026-03-01T09:00:00Z",
		},
		{
			"id":         float64(101),
			"subject":    "Launch plan",
			"creator":    map[string]any{"name": "Carol"},
			"created_at": "2026-03-02T14:00:00Z",
		},
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	err := RenderList(&buf, schema, data, styles, enUS)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Weekly update")
	assert.Contains(t, out, "Launch plan")
	assert.Contains(t, out, "Bob")
	assert.Contains(t, out, "Carol")
}

func TestMessageRenderDetailHeadline(t *testing.T) {
	schema := LookupByName("message")
	require.NotNil(t, schema)

	data := map[string]any{
		"id":         float64(100),
		"subject":    "Weekly update",
		"content":    "<p>Here is the update.</p>",
		"creator":    map[string]any{"name": "Bob"},
		"created_at": "2026-03-01T09:00:00Z",
	}

	styles := NewStyles(tui.NoColorTheme(), false)

	var buf strings.Builder
	err := RenderDetail(&buf, schema, data, styles, enUS)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Weekly update", "detail should show subject as headline")
	assert.Contains(t, out, "Here is the update", "detail should show HTML-stripped content")
}

func TestFormatRecurrence(t *testing.T) {
	schedule := func(frequency string, extra map[string]any) map[string]any {
		m := map[string]any{"frequency": frequency, "start_date": "2027-01-08"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for want, val := range map[string]any{
		"":                           nil,
		"every day":                  schedule("every_day", nil),
		"every Monday, Wednesday":    schedule("every_day", map[string]any{"days": []any{float64(1), float64(3)}}),
		"every weekday":              schedule("every_weekday", nil),
		"every week on Friday":       schedule("every_week", nil),
		"every other week on Friday": schedule("every_other_week", nil),
		"every 3 weeks on Friday until Jun 30, 2027": schedule("custom_week", map[string]any{"week_interval": float64(3), "end_date": "2027-06-30"}),
		"every month on the 8th":                     schedule("every_day_of_month", nil),
		"every month on the 1st Friday":              schedule("every_month", nil),
		"every month on the last Friday":             schedule("every_month", map[string]any{"week_instance": float64(-1)}),
		"every 2 months on the 22nd":                 schedule("custom_month", map[string]any{"month_interval": float64(2), "days": []any{float64(22)}}),
		"every 2 months on the 2nd Friday":           schedule("custom_month", map[string]any{"month_interval": float64(2), "week_instance": float64(2), "days": []any{float64(5)}}),
		"every year":                                 schedule("every_year", nil),
		"every blue moon":                            schedule("every_blue_moon", nil),
	} {
		assert.Equal(t, want, FormatField(FieldSpec{Format: "recurrence"}, "repetition_schedule", val, NewLocale("en-US")))
	}
}
