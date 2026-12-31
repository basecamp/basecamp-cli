package mcpserver

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/basecamp/mcp/catalog"

	"github.com/basecamp/basecamp-cli/internal/embeds"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// Agents write Markdown, and Basecamp stores HTML. The commands convert one to
// the other unless --format html says the input is HTML already; the actions
// here do the same, with a synthetic format parameter in place of the flag.
const (
	formatParam    = "format"
	formatMarkdown = "markdown"
	formatHTML     = "html"
)

// richTextFields names the request field that holds rich text on each operation
// that writes some, with a dot into a nested object. The model doesn't mark
// these fields, so the list is kept by hand from Basecamp's own rich text
// attributes. TestEveryTextFieldIsDecidedAbout fails when the model grows a
// content or description that is neither here nor on its list of plain ones.
//
// CreateCampfireLine is left out: a chat line is plain text unless its
// content_type says otherwise, as with basecamp chat post.
var richTextFields = map[string]string{
	"CreateAnswer":                   "content",
	"CreateCard":                     "content",
	"CreateCloudFile":                "description",
	"CreateComment":                  "content",
	"CreateDocument":                 "content",
	"CreateDoor":                     "door.description",
	"CreateGaugeNeedle":              "gauge_needle.description",
	"CreateGoogleDocument":           "description",
	"CreateHillChartVersion":         "description",
	"CreateMessage":                  "content",
	"CreateScheduleEntry":            "description",
	"CreateTemplateLibraryTodolist":  "description",
	"CreateTodo":                     "description",
	"CreateTodolist":                 "description",
	"CreateTodosetTodo":              "description",
	"CreateUpload":                   "description",
	"CreateUploadVersion":            "description",
	"ReplaceDocument":                "content",
	"ReplaceScheduleEntry":           "description",
	"ReplaceScheduleEntryOccurrence": "description",
	"ReplaceTodo":                    "description",
	"UpdateAnswer":                   "content",
	"UpdateCampfireLine":             "content",
	"UpdateCard":                     "content",
	"UpdateCloudFile":                "description",
	"UpdateComment":                  "content",
	"UpdateDoor":                     "door.description",
	"UpdateGaugeNeedle":              "gauge_needle.description",
	"UpdateGoogleDocument":           "description",
	"UpdateMessage":                  "content",
	"UpdateMyNote":                   "note.content",
	"UpdateTodolistOrGroup":          "description",
	"UpdateUpload":                   "description",
}

// installRichTextFormat declares the format parameter on every operation in
// richTextFields and says on the field itself that it takes Markdown. An
// operation or field the model no longer has stops the load: its text would
// otherwise go back to being stored as typed, unnoticed.
func installRichTextFormat(cat *catalog.Catalog) error {
	installed := map[string]bool{}
	for _, d := range cat.Domains {
		for _, op := range d.Operations {
			if op.ID == "CreateCampfireLine" {
				body, err := describeField(op.Body, "content",
					"Plain text, sent as typed: Markdown shows its symbols. For formatting, write HTML and set content_type to text/html.")
				if err != nil {
					return fmt.Errorf("operation %q: %w", op.ID, err)
				}
				op.Body = body
			}
			field, ok := richTextFields[op.ID]
			if !ok {
				continue
			}
			if err := declareRichText(op, field); err != nil {
				return err
			}
			installed[op.ID] = true
		}
	}
	for id := range richTextFields {
		if !installed[id] {
			return fmt.Errorf("the model serves no %q operation to convert rich text for", id)
		}
	}
	return nil
}

func declareRichText(op *catalog.Operation, field string) error {
	body, err := describeField(op.Body, field,
		"Rich text, written as Markdown unless format is html.")
	if err != nil {
		return fmt.Errorf("operation %q field %q: %w", op.ID, field, err)
	}
	properties, _ := body["properties"].(map[string]any)
	if _, taken := properties[formatParam]; taken {
		return fmt.Errorf("operation %q already declares %q", op.ID, formatParam)
	}

	description := syntheticSummaryTag + "how " + field + " is written. markdown is converted to HTML before it is sent"
	if embedsURLs(op) {
		description += ", and a URL alone on its line becomes an embed"
	}
	properties[formatParam] = map[string]any{
		"type":        "string",
		"enum":        []any{formatMarkdown, formatHTML},
		"default":     formatMarkdown,
		"description": description + ". html is sent without conversion: use it to send back HTML that Basecamp returned.",
	}
	op.Body = body
	return nil
}

// describeField returns a copy of an object schema with note added to the
// description of the field at path, dotted into nested objects. It copies each
// level it changes, since operations can share a schema.
func describeField(schema map[string]any, path, note string) (map[string]any, error) {
	name, rest, isNested := strings.Cut(path, ".")
	properties, _ := schema["properties"].(map[string]any)
	field, ok := properties[name].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the model has no property %q", name)
	}

	if isNested {
		nested, err := describeField(field, rest, note)
		if err != nil {
			return nil, err
		}
		field = nested
	} else {
		field = maps.Clone(field)
		existing, _ := field["description"].(string)
		field["description"] = strings.TrimSpace(note + " " + existing)
	}

	schema, properties = maps.Clone(schema), maps.Clone(properties)
	properties[name] = field
	schema["properties"] = properties
	return schema, nil
}

// embedsURLs reports whether a URL alone on its line becomes an embed. In a
// chat line it stays a link, as with basecamp chat update.
func embedsURLs(op *catalog.Operation) bool {
	return op.ID != "UpdateCampfireLine"
}

// convertRichText consumes the synthetic format parameter and turns the
// operation's rich text into the HTML Basecamp stores, as richTextToHTML does
// for the commands. The notes it returns are for the caller to read beside the
// result: what the commands print as warnings.
func convertRichText(ctx context.Context, api API, op *catalog.Operation, params map[string]any) ([]string, error) {
	if op.ID == "CreateCampfireLine" {
		return nil, checkChatLine(params)
	}
	field, ok := richTextFields[op.ID]
	if !ok {
		return nil, nil
	}
	format, stated, err := richTextFormat(params)
	if err != nil {
		return nil, err
	}

	path := strings.Split(field, ".")
	holder := params
	for _, name := range path[:len(path)-1] {
		if holder, ok = holder[name].(map[string]any); !ok {
			return nil, nil
		}
	}
	name := path[len(path)-1]
	content, ok := holder[name].(string)
	if !ok {
		// Absent, or a null that clears it, or a type for Basecamp to refuse.
		return nil, nil
	}

	if format == formatHTML {
		if err := richtext.CheckAttachments(content); err != nil {
			return nil, unusableSGID(err)
		}
		holder[name] = richtext.CollapseAttachments(content)
		return nil, nil
	}

	if err := richtext.CheckAttachmentsInMarkdown(content); err != nil {
		return nil, unusableSGID(err)
	}
	var notes []string
	content = richtext.CollapseAttachmentsInMarkdown(content)
	if !stated && richtext.HasRichTextHTML(content) {
		notes = append(notes, fmt.Sprintf("Warning: %s contains HTML tags and was read as Markdown, the default. "+
			"Supported tags are kept and the Markdown around them is converted. "+
			"To send HTML without Markdown conversion, pass format html.", field))
	}
	var embed richtext.EmbedFunc
	var warnings bytes.Buffer
	if embedsURLs(op) {
		embed = func(urls []string) map[string]richtext.EmbedRef {
			return embeds.Resolve(ctx, api.Embeds(), urls, &warnings)
		}
	}
	holder[name] = richtext.MarkdownToHTMLWithEmbeds(content, embed)
	if warnings.Len() > 0 {
		notes = append(notes, strings.TrimSpace(warnings.String()))
	}
	return notes, nil
}

// checkChatLine refuses a chat line sent as HTML with an attachment tag whose
// sgid was never filled in: Basecamp would drop the tag without a word.
func checkChatLine(params map[string]any) error {
	content, _ := params["content"].(string)
	contentType, _ := params["content_type"].(string)
	if contentType != "text/html" {
		return nil
	}
	if err := richtext.CheckAttachments(content); err != nil {
		return unusableSGID(err)
	}
	return nil
}

// unusableSGID says where the sgid an attachment tag needs comes from.
func unusableSGID(err error) error {
	return fmt.Errorf("%w. Use the attachable_sgid Basecamp gives for the person or file", err)
}

// richTextFormat takes format out of params, and reports whether the caller
// stated one. An explicit null is how many clients spell an unset parameter.
func richTextFormat(params map[string]any) (format string, stated bool, err error) {
	raw, present := params[formatParam]
	delete(params, formatParam)
	if !present || raw == nil {
		return formatMarkdown, false, nil
	}
	value, _ := raw.(string)
	switch format := strings.ToLower(value); format {
	case formatMarkdown, formatHTML:
		return format, true, nil
	default:
		return "", false, fmt.Errorf("parameter %q must be %q or %q, got %v", formatParam, formatMarkdown, formatHTML, raw)
	}
}

// withNotes adds notes to a result as content of their own, so the first
// content stays the JSON Basecamp answered with.
func withNotes(result *mcp.CallToolResult, notes []string) *mcp.CallToolResult {
	for _, note := range notes {
		result.Content = append(result.Content, &mcp.TextContent{Text: note})
	}
	return result
}
