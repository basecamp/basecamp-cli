package richtext

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCollapseAttachmentsReducesAnExpandedMention(t *testing.T) {
	input := `<p>Hi <bc-attachment sgid="BAh7" content-type="application/vnd.basecamp.mention" content="&lt;bc-mention&gt;
  &lt;span&gt;Jo&lt;/span&gt;&lt;/bc-mention&gt;"><figure>
  <img class="avatar" alt="Jo" src="https://example.com/a">
  <figcaption>Jo</figcaption>
</figure></bc-attachment> there.</p>`

	assert.Equal(t,
		`<p>Hi <bc-attachment sgid="BAh7" content-type="application/vnd.basecamp.mention"></bc-attachment> there.</p>`,
		CollapseAttachments(input))
}

func TestCollapseAttachmentsKeepsAFileAttachmentsOwnAttributes(t *testing.T) {
	input := `<bc-attachment sgid="BAh8" content-type="image/png" filename="shot.png" caption="The bug" presentation="gallery"><figure><img src="https://example.com/shot.png"><figcaption>The bug</figcaption></figure></bc-attachment>`

	assert.Equal(t,
		`<bc-attachment sgid="BAh8" content-type="image/png" filename="shot.png" caption="The bug" presentation="gallery"></bc-attachment>`,
		CollapseAttachments(input))
}

func TestCollapseAttachmentsLeavesWhatNamesNoRecord(t *testing.T) {
	for _, input := range []string{
		`<bc-attachment content-type="vnd.basecamp.horizontal-rule.html" content="&lt;hr&gt;"><figure><hr></figure></bc-attachment>`,
		`<bc-attachment sgid="BAh9" content-type="application/pdf"/>`,
		`<bc-attachment sgid="BAh9" content-type="application/vnd.basecamp.mention"></bc-attachment>`,
		`<p>no attachments</p>`,
	} {
		assert.Equal(t, input, CollapseAttachments(input))
	}
}

func TestCollapseAttachmentsInMarkdownLeavesCode(t *testing.T) {
	expanded := `<bc-attachment sgid="BAh7" content-type="application/vnd.basecamp.mention"><figure><img alt="Jo"></figure></bc-attachment>`
	bare := `<bc-attachment sgid="BAh7" content-type="application/vnd.basecamp.mention"></bc-attachment>`
	input := "Hi " + expanded + " there.\n\n" +
		"`" + expanded + "`\n\n" +
		"```html\n" + expanded + "\n```\n\n" +
		"    " + expanded + "\n"

	assert.Equal(t,
		"Hi "+bare+" there.\n\n"+
			"`"+expanded+"`\n\n"+
			"```html\n"+expanded+"\n```\n\n"+
			"    "+expanded+"\n",
		CollapseAttachmentsInMarkdown(input))
}

// A self-closing attachment is not the opening tag of the next one: reading it
// that way dropped everything up to the next closing tag.
func TestCollapseAttachmentsSkipsASelfClosingAttachment(t *testing.T) {
	input := `<bc-attachment sgid="file"/>KEEP THIS TEXT<bc-attachment sgid="person"><figure>Jo</figure></bc-attachment>`

	assert.Equal(t,
		`<bc-attachment sgid="file"/>KEEP THIS TEXT<bc-attachment sgid="person"></bc-attachment>`,
		CollapseAttachments(input))
	assert.Equal(t,
		`<bc-attachment sgid="file"/>KEEP THIS TEXT<bc-attachment sgid="person"></bc-attachment>`,
		CollapseAttachmentsInMarkdown(input))
}

func TestCollapseAttachmentsReadsAQuotedGreaterThan(t *testing.T) {
	input := `<bc-attachment sgid="x" caption="a > b" title='c > d'><figure>a > b</figure></bc-attachment>`

	assert.Equal(t,
		`<bc-attachment sgid="x" caption="a > b" title='c > d'></bc-attachment>`,
		CollapseAttachments(input))
}

func TestCollapseAttachmentsLeavesAnUnclosedAttachment(t *testing.T) {
	for _, input := range []string{
		`<p>Hi <bc-attachment sgid="x"><figure>Jo</figure></p>`,
		`<p>Hi <bc-attachment sgid="x" caption="never closed`,
		`<bc-attachment-like sgid="x"><figure>Jo</figure></bc-attachment-like>`,
	} {
		assert.Equal(t, input, CollapseAttachments(input))
	}

	assert.Equal(t,
		`<bc-attachment sgid="a">KEEP <bc-attachment sgid="b"></bc-attachment>`,
		CollapseAttachments(`<bc-attachment sgid="a">KEEP <bc-attachment sgid="b"><figure>Jo</figure></bc-attachment>`))
}

// Lowering a string for a case-blind search must not move its bytes: 'İ'
// lowers to three bytes from two.
func TestCollapseAttachmentsAfterTextThatLowersLonger(t *testing.T) {
	input := `<p>İİ <BC-ATTACHMENT sgid="x"><figure>Jo</figure></BC-ATTACHMENT> ok</p>`

	assert.Equal(t, `<p>İİ <bc-attachment sgid="x"></bc-attachment> ok</p>`, CollapseAttachments(input))
}

// A backslash makes a tag literal Markdown text, so neither an escaped
// opening tag nor an escaped closing tag is markup.
func TestCollapseAttachmentsInMarkdownLeavesEscapedTags(t *testing.T) {
	for _, input := range []string{
		`Example: \<bc-attachment sgid="x">KEEP THIS TEXT\</bc-attachment>`,
		`Example: <bc-attachment sgid="x">KEEP THIS TEXT\</bc-attachment>`,
	} {
		assert.Equal(t, input, CollapseAttachmentsInMarkdown(input))
	}

	assert.Equal(t,
		`Example: \\<bc-attachment sgid="x"></bc-attachment>`,
		CollapseAttachmentsInMarkdown(`Example: \\<bc-attachment sgid="x"><figure>Jo</figure></bc-attachment>`))
}

// Markup inside an HTML comment is not markup: reading it as an attachment
// deleted the visible content between two comments.
func TestCollapseAttachmentsLeavesTagsInComments(t *testing.T) {
	input := `<!-- <bc-attachment sgid="x"> --><p>KEEP THIS TEXT</p><!-- </bc-attachment> -->`

	assert.Equal(t, input, CollapseAttachments(input))
	assert.Equal(t, input, CollapseAttachmentsInMarkdown(input))

	assert.Equal(t,
		`<!-- note --><bc-attachment sgid="x"></bc-attachment><!-- unterminated <bc-attachment sgid="y"><figure>Jo</figure></bc-attachment>`,
		CollapseAttachments(`<!-- note --><bc-attachment sgid="x"><figure>Jo</figure></bc-attachment><!-- unterminated <bc-attachment sgid="y"><figure>Jo</figure></bc-attachment>`))
}

// Attachment markup inside another tag's attribute value is the value's text,
// whether it would open an element or close a real one too early.
func TestCollapseAttachmentsIgnoresTagsInAttributeValues(t *testing.T) {
	quoted := `<span title='<bc-attachment sgid="x">'>KEEP THIS TEXT</span><span title='</bc-attachment>'>after</span>`
	assert.Equal(t, quoted, CollapseAttachments(quoted))
	assert.Equal(t, quoted, CollapseAttachmentsInMarkdown(quoted))

	alt := `<bc-attachment sgid="x"><figure><img alt="</bc-attachment>" src="a.png"><figcaption>Jo</figcaption></figure></bc-attachment>`
	assert.Equal(t, `<bc-attachment sgid="x"></bc-attachment>`, CollapseAttachments(alt))
	assert.Equal(t, `<bc-attachment sgid="x"></bc-attachment>`, CollapseAttachmentsInMarkdown(alt))
}

// The Markdown renderer shows an HTML block it does not support as escaped
// text, so an attachment written in one is text too.
func TestCollapseAttachmentsInMarkdownLeavesEscapedHTMLBlocks(t *testing.T) {
	input := `<section><bc-attachment sgid="x">KEEP THIS TEXT</bc-attachment></section>`

	assert.Equal(t, input, CollapseAttachmentsInMarkdown(input))
	assert.Contains(t, MarkdownToHTML(CollapseAttachmentsInMarkdown(input)), "KEEP THIS TEXT")
}

// A tag split across the lines of a blockquote is read without the "> " that
// starts each line, as the renderer reads it: with the prefix put back, its
// '>' ended the tag early and the attributes after it were dropped.
func TestCollapseAttachmentsInMarkdownReadsATagAcrossBlockquoteLines(t *testing.T) {
	input := "> Hi <bc-attachment sgid=\"x\"\n> content-type=\"image/png\" caption=\"keep\"><figure>Jo</figure></bc-attachment> bye\n"

	collapsed := CollapseAttachmentsInMarkdown(input)
	assert.Equal(t,
		"> Hi <bc-attachment sgid=\"x\" content-type=\"image/png\" caption=\"keep\"></bc-attachment> bye\n",
		collapsed)
	assert.Contains(t, MarkdownToHTML(collapsed),
		`<bc-attachment sgid="x" content-type="image/png" caption="keep"></bc-attachment>`)
}

func TestHasAttachmentInMarkdown(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"inside prose", `Hey <bc-attachment sgid="x"></bc-attachment>, hi`, true},
		{"leading prose", `<bc-attachment sgid="x"></bc-attachment> hi`, true},
		{"on a line of its own", "Hey\n\n<bc-attachment sgid=\"x\">\n</bc-attachment>", true},
		{"self-closing", `Hey <bc-attachment sgid="x"/>`, true},
		{"never closed", `Hey <bc-attachment sgid="x">`, true},
		{"uppercase", `Hey <BC-ATTACHMENT sgid="x"></BC-ATTACHMENT>`, true},
		{"in a quote and a list", "> - Hey <bc-attachment sgid=\"x\"></bc-attachment>", true},
		{"beside one in code", "`<bc-attachment>` <bc-attachment sgid=\"x\"></bc-attachment>", true},
		{"in a code span", "write `<bc-attachment sgid=\"x\">`", false},
		{"in a fence", "```\n<bc-attachment sgid=\"x\"></bc-attachment>\n```", false},
		{"escaped", `write \<bc-attachment sgid="x">`, false},
		{"closing tag alone", "end with </bc-attachment>", false},
		{"no tag", "the bc-attachment element", false},
		{"longer name", "<bc-attachments>", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasAttachmentInMarkdown(tt.input); got != tt.want {
				t.Errorf("HasAttachmentInMarkdown(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestCheckAttachments(t *testing.T) {
	tests := []struct {
		name, input string
		refusedHTML bool
		refusedMD   bool
	}{
		{"null", `Hi <bc-attachment sgid="null"></bc-attachment>`, true, true},
		{"empty", `Hi <bc-attachment sgid=""></bc-attachment>`, true, true},
		{"blank", `Hi <bc-attachment sgid=" "></bc-attachment>`, true, true},
		{"no value", `Hi <bc-attachment sgid></bc-attachment>`, true, true},
		{"unquoted", `Hi <bc-attachment sgid=null></bc-attachment>`, true, true},
		{"undefined", `Hi <bc-attachment sgid="undefined"></bc-attachment>`, true, true},
		{"None, self-closing", `Hi <bc-attachment sgid='None'/>`, true, true},
		{"uppercase tag in an HTML block", `<p>Hi <BC-ATTACHMENT SGID="null"></BC-ATTACHMENT></p>`, true, true},
		{"second of two", `<bc-attachment sgid="BAh7"></bc-attachment> <bc-attachment sgid="null"></bc-attachment>`, true, true},
		{"a value", `Hi <bc-attachment sgid="BAh7"></bc-attachment>`, false, false},
		{"a value holding null", `Hi <bc-attachment sgid="nullBAh7"></bc-attachment>`, false, false},
		{"no sgid at all", `<bc-attachment content-type="application/vnd.actiontext.horizontal-rule" content="<hr>"></bc-attachment>`, false, false},
		{"in another attribute", `Hi <bc-attachment sgid="BAh7" caption='sgid="null"'></bc-attachment>`, false, false},
		{"in a comment", `<!-- <bc-attachment sgid="null"> -->`, false, false},
		{"in a code span", "Hi `<bc-attachment sgid=\"null\">`", true, false},
		{"escaped", `Hi \<bc-attachment sgid="null">`, true, false},
		{"prose", `sgid="null"`, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var unusable *UnusableSGIDError
			err := CheckAttachments(tt.input)
			assert.Equal(t, tt.refusedHTML, errors.As(err, &unusable), "as HTML: %v", err)
			err = CheckAttachmentsInMarkdown(tt.input)
			assert.Equal(t, tt.refusedMD, errors.As(err, &unusable), "as Markdown: %v", err)
		})
	}
}

func TestResolveMentionsRefusesAnUnusableSGID(t *testing.T) {
	for _, input := range []string{
		MarkdownToHTML("Hi [@Jane](mention:null)"),
		MarkdownToHTML("Hi [@Jane](mention:)"),
		"<div>Hi [@Jane](mention:null)</div>",
		"<div>Hi [@Jane](mention:)</div>",
		"<p>Hi @sgid:null</p>",
	} {
		_, err := ResolveMentions(input, nil, nil, nil)
		var unusable *UnusableSGIDError
		assert.ErrorAs(t, err, &unusable, input)
	}

	for _, input := range []string{
		"<p><code>[@Jane](mention:null)</code></p>",
		"<p><code>@sgid:null</code></p>",
	} {
		result, err := ResolveMentions(input, nil, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, input, result.HTML)
	}
}
