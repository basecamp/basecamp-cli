package richtext

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestMarkdownToHTML(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "plain text",
			input:    "Hello world",
			expected: "<p>Hello world</p>",
		},
		{
			name:     "h1 heading",
			input:    "# Hello",
			expected: "<h1>Hello</h1>",
		},
		{
			name:     "h2 heading",
			input:    "## Hello",
			expected: "<h2>Hello</h2>",
		},
		{
			name:     "h3 heading",
			input:    "### Hello",
			expected: "<h3>Hello</h3>",
		},
		{
			name:     "bold with asterisks",
			input:    "This is **bold** text",
			expected: "<p>This is <strong>bold</strong> text</p>",
		},
		{
			name:     "bold with underscores",
			input:    "This is __bold__ text",
			expected: "<p>This is <strong>bold</strong> text</p>",
		},
		{
			name:     "italic with asterisk",
			input:    "This is *italic* text",
			expected: "<p>This is <em>italic</em> text</p>",
		},
		{
			name:     "inline code",
			input:    "Use `code` here",
			expected: "<p>Use <code>code</code> here</p>",
		},
		{
			name:     "link",
			input:    "Check [this link](https://example.com)",
			expected: `<p>Check <a href="https://example.com">this link</a></p>`,
		},
		{
			name:     "unordered list",
			input:    "- Item 1\n- Item 2\n- Item 3",
			expected: "<ul>\n<li>Item 1</li>\n<li>Item 2</li>\n<li>Item 3</li>\n</ul>",
		},
		{
			name:     "ordered list",
			input:    "1. First\n2. Second\n3. Third",
			expected: "<ol>\n<li>First</li>\n<li>Second</li>\n<li>Third</li>\n</ol>",
		},
		{
			name:     "ordered list with multi-line items and blank lines",
			input:    "1. First item\n   Description here\n\n2. Second item\n   Another description",
			expected: "<ol>\n<li>First item<br>\nDescription here</li>\n<li>Second item<br>\nAnother description</li>\n</ol>",
		},
		{
			name:     "ordered list with trailing spaces and descriptions",
			input:    "1. **Item** - [Link](url) (time)  \n   Description here\n\n2. **Next** - [Link](url)",
			expected: "<ol>\n<li><strong>Item</strong> - <a href=\"url\">Link</a> (time)<br>\nDescription here</li>\n<li><strong>Next</strong> - <a href=\"url\">Link</a></li>\n</ol>",
		},
		{
			name:     "list followed by blank line then paragraph",
			input:    "- Item 1\n- Item 2\n\nFollowing paragraph.",
			expected: "<ul>\n<li>Item 1</li>\n<li>Item 2</li>\n</ul>\n<p><br></p>\n<p>Following paragraph.</p>",
		},
		{
			// CommonMark §5.4: "After" is a lazy continuation of the second list item.
			// goldmark treats non-indented continuation lines as part of the list item,
			// unlike our previous hand-rolled parser which ended the list.
			name:     "lazy continuation stays in list item",
			input:    "- One\n\n- Two\nAfter",
			expected: "<ul>\n<li>One</li>\n<li>Two<br>\nAfter</li>\n</ul>",
		},
		{
			name:     "blockquote",
			input:    "> This is a quote",
			expected: "<blockquote>This is a quote</blockquote>",
		},
		{
			name:     "code block",
			input:    "```go\nfunc main() {}\n```",
			expected: "<pre language=\"go\"><code>func main() {}\n</code></pre>",
		},
		{
			name:     "code block without language",
			input:    "```\nsome code\n```",
			expected: "<pre><code>some code\n</code></pre>",
		},
		{
			name:     "horizontal rule with dashes",
			input:    "---",
			expected: "<hr>",
		},
		{
			name:     "horizontal rule with asterisks",
			input:    "***",
			expected: "<hr>",
		},
		{
			name:     "strikethrough",
			input:    "This is ~~deleted~~ text",
			expected: "<p>This is <del>deleted</del> text</p>",
		},
		{
			name:     "mixed formatting",
			input:    "# Title\n\nThis is **bold** and *italic* and `code`.",
			expected: "<h1>Title</h1>\n<p><br></p>\n<p>This is <strong>bold</strong> and <em>italic</em> and <code>code</code>.</p>",
		},
		{
			name:     "escapes HTML",
			input:    "Use <script> tags",
			expected: "<p>Use &lt;script&gt; tags</p>",
		},
		{
			name:     "escapes ampersand",
			input:    "Tom & Jerry",
			expected: "<p>Tom &amp; Jerry</p>",
		},
		{
			name:     "paragraph spacing with blank line",
			input:    "First paragraph\n\nSecond paragraph",
			expected: "<p>First paragraph</p>\n<p><br></p>\n<p>Second paragraph</p>",
		},
		{
			name:     "multiple blank lines collapse to one break",
			input:    "First\n\n\n\nSecond",
			expected: "<p>First</p>\n<p><br></p>\n<p>Second</p>",
		},
		{
			name:     "consecutive lines join into one paragraph",
			input:    "Line one\nLine two",
			expected: "<p>Line one\nLine two</p>",
		},
		{
			name:     "blank line before list",
			input:    "Intro\n\n- Item 1\n- Item 2",
			expected: "<p>Intro</p>\n<p><br></p>\n<ul>\n<li>Item 1</li>\n<li>Item 2</li>\n</ul>",
		},
		{
			name:     "blank line before code block",
			input:    "Intro\n\n```\ncode\n```",
			expected: "<p>Intro</p>\n<p><br></p>\n<pre><code>code\n</code></pre>",
		},
		{
			name:     "leading blank lines ignored",
			input:    "\n\nHello",
			expected: "<p>Hello</p>",
		},
		{
			name:     "blank line before blockquote",
			input:    "Intro\n\n> A quote",
			expected: "<p>Intro</p>\n<p><br></p>\n<blockquote>A quote</blockquote>",
		},
		{
			name:     "blank line before horizontal rule",
			input:    "Intro\n\n---",
			expected: "<p>Intro</p>\n<p><br></p>\n<hr>",
		},
		{
			name:     "heading flushes accumulated paragraph",
			input:    "Text\n# Heading",
			expected: "<p>Text</p>\n<h1>Heading</h1>",
		},
		{
			name:     "list flushes accumulated paragraph",
			input:    "Text\n- Item",
			expected: "<p>Text</p>\n<ul>\n<li>Item</li>\n</ul>",
		},
		{
			name:     "blockquote flushes accumulated paragraph",
			input:    "Text\n> Quote",
			expected: "<p>Text</p>\n<blockquote>Quote</blockquote>",
		},
		{
			name:     "code fence flushes accumulated paragraph",
			input:    "Text\n```go\nx\n```",
			expected: "<p>Text</p>\n<pre language=\"go\"><code>x\n</code></pre>",
		},
		{
			// CommonMark: "Text\n---" is a setext heading (h2), not paragraph + hr
			name:     "setext heading level 2",
			input:    "Text\n---",
			expected: "<h2>Text</h2>",
		},
		{
			name:     "code span containing HTML tag is converted not passthrough",
			input:    "the `<div>` container",
			expected: "<p>the <code>&lt;div&gt;</code> container</p>",
		},
		{
			name:     "fenced code block containing HTML tags is converted",
			input:    "intro\n\n```\n<div>hello</div>\n```",
			expected: "<p>intro</p>\n<p><br></p>\n<pre><code>&lt;div&gt;hello&lt;/div&gt;\n</code></pre>",
		},
		{
			// Issue #405: a GFM table renders as a bare <table> (BC3's
			// WrapTablesFilter supplies the figure wrapper). Doubles as the
			// heading+table regression.
			name:     "gfm table with heading (issue #405)",
			input:    "# Report\n\n| Foo | Bar |\n| --- | --- |\n| Baz | Qux |",
			expected: "<h1>Report</h1>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>Foo</th>\n<th>Bar</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>Baz</td>\n<td>Qux</td>\n</tr>\n</tbody>\n</table>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestMarkdownToHTMLTableAlignment(t *testing.T) {
	// Column alignment must survive BC3's sanitizer, which whitelists the `align`
	// attribute but strips inline `style` (only color/background-color survive).
	got := MarkdownToHTML("| a | b |\n|:--|--:|\n| 1 | 2 |")
	if !strings.Contains(got, `align="left"`) {
		t.Errorf("expected align=\"left\" in %q", got)
	}
	if !strings.Contains(got, `align="right"`) {
		t.Errorf("expected align=\"right\" in %q", got)
	}
	if strings.Contains(got, "style=") {
		t.Errorf("expected no style= (stripped by BC3 sanitizer) in %q", got)
	}
}

func TestMarkdownToHTMLBackslashEscapes(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "escaped exclamation mark",
			input:    `Merged\! Great work`,
			expected: "<p>Merged! Great work</p>",
		},
		{
			name:     "escaped hash",
			input:    `\# not a heading`,
			expected: "<p># not a heading</p>",
		},
		{
			name:     "escaped exclamation in heading",
			input:    `# Done\!`,
			expected: "<h1>Done!</h1>",
		},
		{
			name:     "escaped asterisk in blockquote",
			input:    `> \*literal\*`,
			expected: "<blockquote>*literal*</blockquote>",
		},
		{
			name:     "escaped plus in list item",
			input:    `- c\+\+`,
			expected: "<ul>\n<li>c++</li>\n</ul>",
		},
		{
			name:     "escaped asterisk prevents italic",
			input:    `use \*stars\* for emphasis`,
			expected: "<p>use *stars* for emphasis</p>",
		},
		{
			name:     "escaped backslash",
			input:    `path\\to\\file`,
			expected: "<p>path\\to\\file</p>",
		},
		{
			name:     "escaped ampersand",
			input:    `Tom \& Jerry`,
			expected: "<p>Tom &amp; Jerry</p>",
		},
		{
			name:     "escaped angle bracket",
			input:    `use \< and \> carefully`,
			expected: "<p>use &lt; and &gt; carefully</p>",
		},
		{
			name:     "escaped period after number",
			input:    `2025\. What a year`,
			expected: "<p>2025. What a year</p>",
		},
		{
			name:     "escaped double quotes in text",
			input:    `Say \"hi\"`,
			expected: "<p>Say &quot;hi&quot;</p>",
		},
		{
			name:     "backslash before non-punctuation preserved",
			input:    `hello\nworld`,
			expected: "<p>hello\\nworld</p>",
		},
		{
			name:     "escaped bracket prevents link",
			input:    `\[not a link\](url)`,
			expected: "<p>[not a link](url)</p>",
		},
		{
			name:     "escaped quotes percent-encoded in link destination",
			input:    `[x](https://example.com/?q=\"hi\")`,
			expected: `<p><a href="https://example.com/?q=%22hi%22">x</a></p>`,
		},
		{
			// goldmark treats \% as literal % in URLs (CommonMark spec)
			name:     "escaped percent in link destination",
			input:    `[x](https://example.com/\%20)`,
			expected: `<p><a href="https://example.com/%20">x</a></p>`,
		},
		{
			name:     "escaped backslash in link destination",
			input:    `[x](https://example.com/\\path)`,
			expected: `<p><a href="https://example.com/%5Cpath">x</a></p>`,
		},
		{
			name:     "escaped angle bracket in link destination",
			input:    `[x](https://example.com/\<tag)`,
			expected: `<p><a href="https://example.com/%3Ctag">x</a></p>`,
		},
		{
			name:     "escaped bracket in link destination",
			input:    `[x](https://example.com/\[a)`,
			expected: `<p><a href="https://example.com/%5Ba">x</a></p>`,
		},
		{
			name:     "escaped percent in image src",
			input:    `![alt](https://example.com/\%20.png)`,
			expected: `<p><img src="https://example.com/%20.png" alt="alt"></p>`,
		},
		{
			name:     "literal-safe chars stay literal in link destination",
			input:    `[x](https://example.com/\!\?)`,
			expected: `<p><a href="https://example.com/!?">x</a></p>`,
		},
		{
			name:     "escaped quote in link text stays entity-escaped",
			input:    `[say \"hi\"](https://example.com/)`,
			expected: `<p><a href="https://example.com/">say &quot;hi&quot;</a></p>`,
		},
		{
			name:     "escaped quote in image alt stays entity-escaped",
			input:    `![say \"hi\"](https://example.com/img.png)`,
			expected: `<p><img src="https://example.com/img.png" alt="say &quot;hi&quot;"></p>`,
		},
		{
			name:     "escaped backtick percent-encoded in link destination",
			input:    "[x](https://example.com/\\`v)",
			expected: `<p><a href="https://example.com/%60v">x</a></p>`,
		},
		{
			name:     "backslash escapes inside inline context",
			input:    `Say **hello\!** loudly`,
			expected: "<p>Say <strong>hello!</strong> loudly</p>",
		},
		{
			name:     "multiple escapes in one line",
			input:    `\*bold\* and \!bang\!`,
			expected: "<p>*bold* and !bang!</p>",
		},
		{
			name:     "escaped backticks do not start code spans",
			input:    "\\`code\\`",
			expected: "<p>`code`</p>",
		},
		{
			name:     "escaped tilde prevents strikethrough",
			input:    `\~\~not deleted\~\~`,
			expected: "<p>~~not deleted~~</p>",
		},
		{
			name:     "backslash escape in code span preserved",
			input:    "`\\!` stays literal",
			expected: "<p><code>\\!</code> stays literal</p>",
		},
		{
			name:     "escaped safe HTML tag is rendered as text",
			input:    `\<div>hello\</div>`,
			expected: "<p>&lt;div&gt;hello&lt;/div&gt;</p>",
		},
		{
			name:     "escaped at sign is preserved to suppress mentions",
			input:    `\@John hello`,
			expected: `<p>\@John hello</p>`,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestMarkdownToHTMLBackslashAtCounts(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single backslash at",
			input:    `\@John`,
			expected: `<p>\@John</p>`,
		},
		{
			name:     "double backslash at",
			input:    `\\@John`,
			expected: `<p>\@John</p>`,
		},
		{
			name:     "triple backslash at",
			input:    `\\\@John`,
			expected: `<p>\\@John</p>`,
		},
		{
			name:     "quadruple backslash at",
			input:    `\\\\@John`,
			expected: `<p>\\@John</p>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestMarkdownToHTMLMultiParagraphBlockquote(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single line",
			input:    "> text",
			expected: "<blockquote>text</blockquote>",
		},
		{
			name:     "multiline",
			input:    "> line1\n> line2",
			expected: "<blockquote>line1<br>\nline2</blockquote>",
		},
		{
			name:     "multi-paragraph",
			input:    "> para1\n>\n> para2",
			expected: "<blockquote>para1\n<br>\npara2</blockquote>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestMarkdownToHTMLRawHTMLBlock(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single-line script tag",
			input:    "<script>alert(1)</script>",
			expected: "<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>",
		},
		{
			name:     "multiline script tag",
			input:    "<script>\nalert(1)\n</script>",
			expected: "<p>&lt;script&gt; alert(1) &lt;/script&gt;</p>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// MarkdownToHTML never decides from the content that it is HTML: Markdown is
// converted everywhere outside a raw HTML block, and HTML Basecamp's rich text
// supports is kept where it appears. These are the inputs that used to post as literal
// Markdown because one supported tag anywhere sent the whole body unconverted.
func TestMarkdownToHTMLConvertsMarkdownBesideHTML(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []string
		notWant []string
	}{
		{
			name:  "markdown with an inline table block",
			input: "## Results\n\n**LCP** dropped:\n\n<table>\n<tr><td>662ms</td><td>218ms</td></tr>\n</table>\n\n- one\n- two",
			want: []string{
				"<h2>Results</h2>",
				"<strong>LCP</strong>",
				"<table>\n<tr><td>662ms</td><td>218ms</td></tr>\n</table>",
				"<li>one</li>",
			},
			notWant: []string{"## Results", "**LCP**", "- one", "&lt;table&gt;"},
		},
		{
			name:    "markdown with an inline tag in a paragraph",
			input:   "Some **bold** and <em>emphasis</em>",
			want:    []string{"<p>Some <strong>bold</strong> and <em>emphasis</em></p>"},
			notWant: []string{"**bold**"},
		},
		{
			name:    "markdown with a heading tag on its own line",
			input:   "<h2>Plan</h2>\n\n1. first\n2. second",
			want:    []string{"<h2>Plan</h2>", "<ol>", "<li>first</li>"},
			notWant: []string{"1. first"},
		},
		{
			name:    "markdown beside a mention attachment",
			input:   `**Ready** for you <bc-attachment sgid="X" content-type="application/vnd.basecamp.mention"></bc-attachment>`,
			want:    []string{`<strong>Ready</strong> for you <bc-attachment sgid="X" content-type="application/vnd.basecamp.mention"></bc-attachment>`},
			notWant: []string{"**Ready**"},
		},
		{
			name:    "markdown link beside a paragraph tag",
			input:   "<p>Intro</p>\n\nSee [the PR](https://example.com/1)",
			want:    []string{"<p>Intro</p>", `<a href="https://example.com/1">the PR</a>`},
			notWant: []string{"[the PR]"},
		},
		{
			name:    "unsupported tag beside a supported one is text",
			input:   "<p>hi</p>\n\n<script>alert(1)</script>",
			want:    []string{"<p>hi</p>", "&lt;script&gt;alert(1)&lt;/script&gt;"},
			notWant: []string{"<script>"},
		},
		{
			name:    "unsupported inline tag is text",
			input:   "Use <abbr>open</abbr> and <strong>this</strong>",
			want:    []string{"&lt;abbr&gt;open&lt;/abbr&gt;", "<strong>this</strong>"},
			notWant: []string{"<abbr>"},
		},
		{
			name:    "a fold keeps its tags and converts the Markdown inside it",
			input:   "The fix landed.\n\n<details><summary>How it was measured</summary>\n\n- Five **runs**\n- On [the board](https://example.com/b)\n\n</details>",
			want:    []string{"<p>The fix landed.</p>", "<details><summary>How it was measured</summary>", "<li>Five <strong>runs</strong></li>", `<a href="https://example.com/b">the board</a>`, "</details>"},
			notWant: []string{"&lt;details&gt;", "&lt;summary&gt;", "**runs**"},
		},
		{
			name:    "a fold written inline keeps its tags",
			input:   "Done. <details><summary>Steps</summary>ran it twice</details>",
			want:    []string{"<details><summary>Steps</summary>ran it twice</details>"},
			notWant: []string{"&lt;details&gt;"},
		},
		{
			name:  "angle brackets in prose stay text",
			input: "A Vec<String> is fine",
			want:  []string{"<p>A Vec&lt;String&gt; is fine</p>"},
		},
		{
			name:    "HTML in a fenced code block is code",
			input:   "```html\n<table><tr><td>x</td></tr></table>\n```\n\n**after**",
			want:    []string{`<pre language="html"><code>&lt;table&gt;&lt;tr&gt;&lt;td&gt;x&lt;/td&gt;&lt;/tr&gt;&lt;/table&gt;`, "<strong>after</strong>"},
			notWant: []string{"<table>"},
		},
		{
			name:  "HTML in a code span is code",
			input: "Wrap it in `<p>` and **bold** it",
			want:  []string{"<code>&lt;p&gt;</code>", "<strong>bold</strong>"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MarkdownToHTML(tt.input)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nmissing: %q", tt.input, got, w)
				}
			}
			for _, nw := range tt.notWant {
				if strings.Contains(got, nw) {
					t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nunexpected: %q", tt.input, got, nw)
				}
			}
		})
	}
}

// A raw HTML block is kept or escaped as a unit, by the tag it opens with; the
// tags inside it go with it.
func TestMarkdownToHTMLJudgesAnHTMLBlockByItsOpeningTag(t *testing.T) {
	tests := []struct {
		name, input, expected string
	}{
		{
			name:     "supported opening tag keeps the whole block",
			input:    "<div>\n<p>x</p>\n</div>",
			expected: "<div>\n<p>x</p>\n</div>",
		},
		{
			name:     "unsupported opening tag escapes the whole block",
			input:    "<section>\n<p>x</p>\n</section>",
			expected: "<p>&lt;section&gt; &lt;p&gt;x&lt;/p&gt; &lt;/section&gt;</p>",
		},
		{
			name:     "a pre block is kept without separators inside it",
			input:    "<pre><p>A</p><p>B</p></pre>",
			expected: "<pre><p>A</p><p>B</p></pre>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MarkdownToHTML(tt.input); got != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Tag-match regexes use (?:\s[^>]*)? to require whitespace or `>` after the
// tag name. Without that, `<p[^>]*>` false-matches `<pre>`, `<b[^>]*>` matches
// `<br>`, `<em[^>]*>` matches `<embed>`, etc. — leading to garbled output when
// such tag prefixes coexist with their matching close tags elsewhere.
func TestHTMLToMarkdownTagBoundaries(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			// Without the boundary, <p[^>]*>.*?</p> would match
			// "<pre>" ... "</p>" across the pre block.
			name:     "p does not match pre",
			input:    "<pre><code>keep</code></pre><p>tail</p>",
			expected: "```\nkeep\n```\n\ntail",
		},
		{
			// Without the boundary, <b[^>]*>.*?</b> would match
			// "<br>" ... "</b>" eating the line break.
			name:     "b does not match br",
			input:    "text<br>and <b>bold</b>",
			expected: "text\nand **bold**",
		},
		{
			// Without the boundary, <em[^>]*>.*?</em> would match
			// "<embed" ... "</em>".
			name:     "em does not match embed",
			input:    "<embed src=\"x\"><em>real</em>",
			expected: "*real*",
		},
		{
			// Without the boundary, <i[^>]*>.*?</i> would match
			// "<img" ... "</i>".
			name:     "i does not match img",
			input:    "<img src=\"x.png\" alt=\"a\"> then <i>italic</i>",
			expected: "![a](x.png) then *italic*",
		},
		{
			// Without the boundary, <li[^>]*> would match <link>, breaking
			// extractListItems depth tracking.
			name:     "li does not match link",
			input:    "<ul><link rel=\"x\"><li>Item</li></ul>",
			expected: "- Item",
		},
		{
			// Without the boundary, <(ul|ol)[^>]*> would match <ultra>,
			// triggering replaceBalancedListBlocks on a non-list tag.
			name:     "ul does not match ultra",
			input:    "<ultra>text</ultra><ul><li>real</li></ul>",
			expected: "text\n- real",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// BC5's SyntaxHighlightFilter converts <pre language="X"> into a Stimulus
// controller that triggers Prism.js. The CommonMark convention
// (<code class="language-X">) does not trigger highlighting.
func TestMarkdownToHTMLCodeBlockSyntaxHighlight(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "language emits pre[language] not code[class]",
			input:    "```ruby\ndef hello; end\n```",
			expected: "<pre language=\"ruby\"><code>def hello; end\n</code></pre>",
		},
		{
			name:     "language with hyphen",
			input:    "```objective-c\nreturn nil;\n```",
			expected: "<pre language=\"objective-c\"><code>return nil;\n</code></pre>",
		},
		{
			name:     "no language omits attribute",
			input:    "```\nplain\n```",
			expected: "<pre><code>plain\n</code></pre>",
		},
		{
			name:     "html content escaped",
			input:    "```html\n<div>hi</div>\n```",
			expected: "<pre language=\"html\"><code>&lt;div&gt;hi&lt;/div&gt;\n</code></pre>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// HTMLToMarkdown must recognize both the Trix/BC5 format (<pre language="X">)
// and the legacy CommonMark format (<code class="language-X">) so round-trips
// work for content stored in either form.
func TestHTMLToMarkdownCodeBlockLanguageFormats(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "pre language attribute",
			input:    `<pre language="go"><code>func main() {}</code></pre>`,
			expected: "```go\nfunc main() {}\n```",
		},
		{
			name:     "code class attribute (legacy)",
			input:    `<pre><code class="language-go">func main() {}</code></pre>`,
			expected: "```go\nfunc main() {}\n```",
		},
		{
			name:     "pre language preferred over code class",
			input:    `<pre language="ruby"><code class="language-go">x</code></pre>`,
			expected: "```ruby\nx\n```",
		},
		{
			// data-language must not match the pre-language pattern, since the
			// code class carries the real language in syntax-highlighter output.
			name:     "data-language does not shadow code class",
			input:    `<pre data-language="text"><code class="language-go">x</code></pre>`,
			expected: "```go\nx\n```",
		},
		{
			name:     "data-language alone yields no language",
			input:    `<pre data-language="text"><code>x</code></pre>`,
			expected: "```\nx\n```",
		},
		{
			name:     "no language",
			input:    `<pre><code>plain</code></pre>`,
			expected: "```\nplain\n```",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestHTMLToMarkdownMultilineBlockquote(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single paragraph",
			input:    "<blockquote>\n<p>text</p>\n</blockquote>",
			expected: "> text",
		},
		{
			name:     "adjacent paragraphs",
			input:    "<blockquote><p>para1</p><p>para2</p></blockquote>",
			expected: "> para1\n>\n> para2",
		},
		{
			name:     "paragraph then list",
			input:    "<blockquote><p>intro</p><ul><li>one</li><li>two</li></ul></blockquote>",
			expected: "> intro\n>\n> - one\n> - two",
		},
		{
			name:     "paragraph then code block",
			input:    "<blockquote><p>intro</p><pre><code>code</code></pre></blockquote>",
			expected: "> intro\n>\n> ```\n> code\n> ```",
		},
		{
			name:     "code block then paragraph",
			input:    "<blockquote><pre><code>code</code></pre><p>tail</p></blockquote>",
			expected: "> ```\n> code\n> ```\n>\n> tail",
		},
		{
			name:     "code block then nested blockquote",
			input:    "<blockquote><pre><code>code</code></pre><blockquote>nested</blockquote></blockquote>",
			expected: "> ```\n> code\n> ```\n>\n> > nested",
		},
		{
			name:     "whitespace-separated paragraphs",
			input:    "<blockquote>\n<p>para1</p>\n<p>para2</p>\n</blockquote>",
			expected: "> para1\n>\n> para2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestHTMLToMarkdownMultilineParagraph(t *testing.T) {
	input := "<p>line1\nline2</p>"
	result := HTMLToMarkdown(input)
	if !strings.Contains(result, "line1") || !strings.Contains(result, "line2") {
		t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nmissing content", input, result)
	}
}

func TestHTMLToMarkdownCodeFenceNewline(t *testing.T) {
	input := "<pre><code>func main() {}\n</code></pre>"
	result := HTMLToMarkdown(input)
	if strings.Contains(result, "\n\n```") {
		t.Errorf("HTMLToMarkdown(%q) has extra blank line before closing fence\ngot: %q", input, result)
	}
	if !strings.Contains(result, "func main() {}") {
		t.Errorf("HTMLToMarkdown(%q) missing code content\ngot: %q", input, result)
	}
}

func TestHTMLToMarkdownCodePreservesHTMLEntities(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains string
	}{
		{
			name:     "p tags in code block survive reP and reStripTags",
			input:    "<pre><code>&lt;p&gt;\nhi\n&lt;/p&gt;\n</code></pre>",
			contains: "<p>\nhi\n</p>",
		},
		{
			name:     "div tags in code block survive reStripTags",
			input:    "<pre><code>&lt;div&gt;hello&lt;/div&gt;</code></pre>",
			contains: "<div>hello</div>",
		},
		{
			name:     "p tags in blockquoted code block",
			input:    "<blockquote><pre><code>&lt;p&gt;\nhi\n&lt;/p&gt;\n</code></pre></blockquote>",
			contains: "<p>\n> hi\n> </p>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if !strings.Contains(result, tt.contains) {
				t.Errorf("HTMLToMarkdown(%q)\ngot:     %q\nmissing: %q", tt.input, result, tt.contains)
			}
		})
	}
}

func TestHTMLToMarkdownNestedLists(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "nested ul compact",
			input:    "<ul><li>parent<ul><li>child</li></ul></li></ul>",
			expected: "- parent\n  - child",
		},
		{
			name:     "nested ul with whitespace",
			input:    "<ul>\n<li>parent\n<ul>\n<li>child</li>\n</ul>\n</li>\n</ul>",
			expected: "- parent\n  - child",
		},
		{
			name:     "nested ol",
			input:    "<ol><li>parent<ol><li>child</li></ol></li></ol>",
			expected: "1. parent\n   1. child",
		},
		{
			name:     "mixed nesting ul then ol",
			input:    "<ul><li>parent<ol><li>child</li></ol></li></ul>",
			expected: "- parent\n  1. child",
		},
		{
			name:     "mixed nesting ol then ul",
			input:    "<ol><li>parent<ul><li>child</li></ul></li></ol>",
			expected: "1. parent\n   - child",
		},
		{
			name:     "3-level nesting",
			input:    "<ul><li>a<ul><li>b<ul><li>c</li></ul></li></ul></li></ul>",
			expected: "- a\n  - b\n    - c",
		},
		{
			name:     "uppercase tags",
			input:    "<UL><LI>one</LI><LI>two</LI></UL>",
			expected: "- one\n- two",
		},
		{
			name:     "nested blockquote",
			input:    "<blockquote><blockquote>nested</blockquote></blockquote>",
			expected: "> > nested",
		},
		{
			name:     "sibling lists preserved",
			input:    "<ul><li>a</li></ul><p>text</p><ul><li>b</li></ul>",
			expected: "- a\n\ntext\n\n- b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestEditLoopRoundTrip(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
		expected string // exact expected round-trip output
	}{
		{
			name:     "blockquote",
			markdown: "> A quote",
			expected: "> A quote",
		},
		{
			name:     "multiline blockquote",
			markdown: "> line1\n> line2",
			expected: "> line1\n> line2",
		},
		{
			name:     "multi-paragraph blockquote",
			markdown: "> para1\n>\n> para2",
			expected: "> para1\n>\n> para2",
		},
		{
			name:     "unordered list",
			markdown: "- One\n- Two\n- Three",
			expected: "- One\n- Two\n- Three",
		},
		{
			name:     "list with continuation",
			markdown: "1. First\n   Desc\n\n2. Second\n   More",
			expected: "1. First\n   Desc\n2. Second\n   More",
		},
		{
			name:     "code fence",
			markdown: "```go\nfunc main() {}\n```",
			expected: "```go\nfunc main() {}\n```",
		},
		{
			name:     "heading",
			markdown: "# Title",
			expected: "# Title",
		},
		{
			name:     "quoted list",
			markdown: "> - One\n>   Two",
			expected: "> - One\n>   Two",
		},
		{
			name:     "quoted code fence",
			markdown: "> ```\n> code\n> ```",
			expected: "> ```\n> code\n> ```",
		},
		{
			name:     "quoted ordered list",
			markdown: "> 1. First\n> 2. Second",
			expected: "> 1. First\n> 2. Second",
		},
		{
			name:     "nested unordered list",
			markdown: "- parent\n  - child",
			expected: "- parent\n  - child",
		},
		{
			name:     "nested ordered list",
			markdown: "1. parent\n   1. child",
			expected: "1. parent\n   1. child",
		},
		{
			name:     "nested blockquote",
			markdown: "> > nested",
			expected: "> > nested",
		},
		{
			name:     "mixed content",
			markdown: "# Title\n\nSome **bold** text.\n\n- Item 1\n- Item 2\n\n> A quote\n\n```\ncode\n```",
			expected: "# Title\n\nSome **bold** text.\n\n- Item 1\n- Item 2\n\n> A quote\n\n```\ncode\n```",
		},
		{
			name:     "table",
			markdown: "| Foo | Bar |\n| --- | --- |\n| Baz | Qux |",
			expected: "| Foo | Bar |\n| --- | --- |\n| Baz | Qux |",
		},
		{
			name:     "table with alignment",
			markdown: "| L | C | R |\n| :--- | :---: | ---: |\n| a | b | c |",
			expected: "| L | C | R |\n| :--- | :---: | ---: |\n| a | b | c |",
		},
		{
			// The #648 separator (<p><br></p>) before the table must come back
			// as the blank line it encodes.
			name:     "paragraph then table",
			markdown: "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |",
			expected: "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |",
		},
		{
			name:     "table cell with escaped pipe after backslash",
			markdown: "| h |\n| --- |\n| a\\\\\\|b |",
			expected: "| h |\n| --- |\n| a\\\\\\|b |",
		},
		{
			name:     "table cell with code span containing a pipe",
			markdown: "| h |\n| --- |\n| `a\\|b` |",
			expected: "| h |\n| --- |\n| `a\\|b` |",
		},
		{
			name:     "table cell with ampersand",
			markdown: "| h |\n| --- |\n| AT\\&T |",
			expected: "| h |\n| --- |\n| AT\\&T |",
		},
		{
			name:     "table cell with code span containing a backtick",
			markdown: "| h |\n| --- |\n| ``a`b`` |",
			expected: "| h |\n| --- |\n| ``a`b`` |",
		},
		{
			name:     "table cell with space-padded code span",
			markdown: "| h |\n| --- |\n| `  a  ` |",
			expected: "| h |\n| --- |\n| `  a  ` |",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			html := MarkdownToHTML(tt.markdown)
			back := HTMLToMarkdown(html)
			if back != tt.expected {
				t.Errorf("round-trip mismatch\nmarkdown: %q\nhtml:     %q\ngot:      %q\nwant:     %q", tt.markdown, html, back, tt.expected)
			}
		})
	}
}

func TestHTMLToMarkdownTable(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "thead th and tbody td",
			input:    "<table>\n<thead>\n<tr>\n<th>Foo</th>\n<th>Bar</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>Baz</td>\n<td>Qux</td>\n</tr>\n</tbody>\n</table>",
			expected: "| Foo | Bar |\n| --- | --- |\n| Baz | Qux |",
		},
		{
			// Trix-style grid with no <thead>: the first row is promoted to
			// the header — GFM has no headerless tables.
			name:     "td-only table",
			input:    "<table><tr><td>a</td><td>b</td></tr><tr><td>c</td><td>d</td></tr></table>",
			expected: "| a | b |\n| --- | --- |\n| c | d |",
		},
		{
			name:     "alignment attributes",
			input:    `<table><thead><tr><th align="left">L</th><th align="center">C</th><th align="right">R</th></tr></thead><tbody><tr><td align="left">a</td><td align="center">b</td><td align="right">c</td></tr></tbody></table>`,
			expected: "| L | C | R |\n| :--- | :---: | ---: |\n| a | b | c |",
		},
		{
			name:     "pipe in cell text is escaped",
			input:    "<table><tr><td>a|b</td><td>c</td></tr></table>",
			expected: "| a\\|b | c |\n| --- | --- |",
		},
		{
			name:     "inline formatting in cells",
			input:    `<table><tr><th>Who</th><th>What</th></tr><tr><td><strong>bold</strong> and <em>italic</em></td><td><code>code</code> and <a href="https://example.com">link</a></td></tr></table>`,
			expected: "| Who | What |\n| --- | --- |\n| **bold** and *italic* | `code` and [link](https://example.com) |",
		},
		{
			name:     "mention in cell",
			input:    `<table><tr><th>Owner</th></tr><tr><td><bc-attachment content-type="application/vnd.basecamp.mention"><figure><img alt="Jane Doe"><figcaption>Jane Doe</figcaption></figure></bc-attachment></td></tr></table>`,
			expected: "| Owner |\n| --- |\n| **@Jane Doe** |",
		},
		{
			name:     "multi-paragraph cell joins with spaces",
			input:    "<table><tr><th>Notes</th></tr><tr><td><p>one</p><p>two</p></td></tr></table>",
			expected: "| Notes |\n| --- |\n| one two |",
		},
		{
			name:     "br in cell joins with spaces",
			input:    "<table><tr><th>Notes</th></tr><tr><td>one<br>two</td></tr></table>",
			expected: "| Notes |\n| --- |\n| one two |",
		},
		{
			name:     "ragged row padded to header width",
			input:    "<table><tr><th>a</th><th>b</th></tr><tr><td>c</td></tr></table>",
			expected: "| a | b |\n| --- | --- |\n| c |  |",
		},
		{
			// Truncating would silently drop cell data, so the widest row
			// sizes the table.
			name:     "row wider than header widens the table",
			input:    "<table><tr><th>a</th></tr><tr><td>b</td><td>c</td></tr></table>",
			expected: "| a |  |\n| --- | --- |\n| b | c |",
		},
		{
			// A literal backslash must double, or GFM's left-to-right escape
			// processing would pair it with the escaped pipe's backslash and
			// turn the pipe back into a delimiter.
			name:     "backslash before pipe in cell text",
			input:    `<table><tr><td>a\|b</td><td>c</td></tr></table>`,
			expected: "| a\\\\\\|b | c |\n| --- | --- |",
		},
		{
			// Backslashes are literal inside code spans, so only the pipe is
			// escaped there.
			name:     "code span with pipe and backslash",
			input:    `<table><tr><td><code>a|b</code></td><td><code>c\d</code></td></tr></table>`,
			expected: "| `a\\|b` | `c\\d` |\n| --- | --- |",
		},
		{
			name:     "table between paragraphs",
			input:    "<p>Intro.</p>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>b</td>\n</tr>\n</tbody>\n</table>\n<p><br></p>\n<p>After.</p>",
			expected: "Intro.\n\n| a |\n| --- |\n| b |\n\nAfter.",
		},
		{
			// Best-effort display of shapes GFM can't represent: merged cells
			// emit as ordinary cells (editing stays guarded by
			// HasComplexTableHTML).
			name:     "colspan cell emits as ordinary cell",
			input:    `<table><tr><th>a</th><th>b</th></tr><tr><td colspan="2">wide</td></tr></table>`,
			expected: "| a | b |\n| --- | --- |\n| wide |  |",
		},
		{
			// Quoted tables convert inside the blockquote pass so every pipe
			// row carries the quote prefix; editing them stays guarded.
			name:     "table inside blockquote keeps the quote",
			input:    "<blockquote><table><tr><th>a</th></tr><tr><td>b</td></tr></table></blockquote>",
			expected: "> | a |\n> | --- |\n> | b |",
		},
		{
			// List-nested tables convert inside the list pass so every pipe
			// row carries the item indent; editing them stays guarded.
			name:     "table inside list item keeps the indent",
			input:    "<ul><li><table><tr><th>a</th></tr><tr><td>b</td></tr></table></li></ul>",
			expected: "- | a |\n  | --- |\n  | b |",
		},
		{
			// GFM has no captions; the text surfaces as a paragraph above the
			// grid instead of vanishing. Editing stays guarded.
			name:     "caption becomes a leading paragraph",
			input:    "<table><caption>Quarterly results</caption><tr><th>a</th></tr><tr><td>b</td></tr></table>",
			expected: "Quarterly results\n\n| a |\n| --- |\n| b |",
		},
		{
			name:     "empty table vanishes",
			input:    "<p>Before.</p><table></table><p>After.</p>",
			expected: "Before.\n\nAfter.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// TestHTMLToMarkdownTableGoldmarkRoundTrip verifies cell CONTENT survives a
// full HTML -> Markdown -> HTML cycle by checking what goldmark parses back
// out of the emitted pipe table — not just the Markdown bytes. This is what
// proves the escaping actually escapes: a broken escape still produces
// plausible-looking Markdown, but goldmark splits the row differently.
func TestHTMLToMarkdownTableGoldmarkRoundTrip(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantInHTML []string
		wantTables int
	}{
		{
			name:       "backslash before pipe in text",
			input:      `<table><tr><th>h</th></tr><tr><td>a\|b</td></tr></table>`,
			wantInHTML: []string{`<td>a\|b</td>`},
			wantTables: 1,
		},
		{
			name:       "code span containing a pipe",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a|b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>a|b</code></td>"},
			wantTables: 1,
		},
		{
			name:       "code span containing a backslash",
			input:      `<table><tr><th>h</th></tr><tr><td><code>a\b</code></td></tr></table>`,
			wantInHTML: []string{`<td><code>a\b</code></td>`},
			wantTables: 1,
		},
		{
			// goldmark percent-encodes the escaped pipe in the destination;
			// the URL is equivalent and the row stays intact.
			name:       "link destination containing a pipe",
			input:      `<table><tr><th>h</th></tr><tr><td><a href="https://example.com/a|b">t</a></td></tr></table>`,
			wantInHTML: []string{`<td><a href="https://example.com/a%7Cb">t</a></td>`},
			wantTables: 1,
		},
		{
			// An encoded pipe is still a pipe: goldmark decodes the entity on
			// the next render, so cellMarkdown must decode-then-escape or the
			// entity smuggles an unescaped pipe into the cell.
			name:       "entity-encoded pipe in text",
			input:      "<table><tr><th>h</th></tr><tr><td>a&#124;b</td></tr></table>",
			wantInHTML: []string{"<td>a|b</td>"},
			wantTables: 1,
		},
		{
			name:       "entity-encoded backslash before pipe",
			input:      "<table><tr><th>h</th></tr><tr><td>a&#92;|b</td></tr></table>",
			wantInHTML: []string{`<td>a\|b</td>`},
			wantTables: 1,
		},
		{
			name:       "entity-encoded pipe inside code",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a&#124;b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>a|b</code></td>"},
			wantTables: 1,
		},
		{
			// A decoded literal that still looks like an entity must not be
			// decoded a second time: the escaped ampersand keeps it literal.
			name:       "entity-looking literal survives",
			input:      "<table><tr><th>h</th></tr><tr><td>&amp;#124;</td></tr></table>",
			wantInHTML: []string{"<td>&amp;#124;</td>"},
			wantTables: 1,
		},
		{
			name:       "code span containing a backtick",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a`b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>a`b</code></td>"},
			wantTables: 1,
		},
		{
			name:       "code span keeps interior spaces",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a  b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>a  b</code></td>"},
			wantTables: 1,
		},
		{
			// Edge spaces are significant in code spans: the emission pads so
			// the parser's one-space strip restores the original content.
			name:       "code span keeps edge spaces",
			input:      "<table><tr><th>h</th></tr><tr><td><code> a </code></td></tr></table>",
			wantInHTML: []string{"<td><code> a </code></td>"},
			wantTables: 1,
		},
		{
			name:       "code span keeps a trailing space",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a </code></td></tr></table>",
			wantInHTML: []string{"<td><code>a </code></td>"},
			wantTables: 1,
		},
		{
			name:       "all-space code span survives",
			input:      "<table><tr><th>h</th></tr><tr><td><code>   </code></td></tr></table>",
			wantInHTML: []string{"<td><code>   </code></td>"},
			wantTables: 1,
		},
		{
			// Decode-then-collapse: an entity-encoded newline must not split
			// the row.
			name:       "code span with entity-encoded newline",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a&#10;b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>a b</code></td>"},
			wantTables: 1,
		},
		{
			// Zero-gap adjacent code elements coalesce: GFM can't express
			// them separately, and one span renders identically.
			name:       "adjacent code spans coalesce",
			input:      "<table><tr><th>h</th></tr><tr><td><code>a</code><code>b</code></td></tr></table>",
			wantInHTML: []string{"<td><code>ab</code></td>"},
			wantTables: 1,
		},
		{
			// goldmark honors the escaped pipe inside code spans, backslash
			// context included — the row must not split here.
			name:       "code span with backslash before pipe",
			input:      `<table><tr><th>h</th></tr><tr><td><code>a\|b</code></td></tr></table>`,
			wantInHTML: []string{`<td><code>a\|b</code></td>`},
			wantTables: 1,
		},
		{
			name:       "adjacent tables stay separate",
			input:      "<table><tr><th>one</th></tr></table>\n<p><br></p>\n<table><tr><th>two</th></tr></table>",
			wantInHTML: []string{"<th>one</th>", "<th>two</th>"},
			wantTables: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md := HTMLToMarkdown(tt.input)
			html := MarkdownToHTML(md)
			for _, want := range tt.wantInHTML {
				if !strings.Contains(html, want) {
					t.Errorf("round-trip HTML missing %q\nmarkdown: %q\nhtml:     %q", want, md, html)
				}
			}
			if got := strings.Count(html, "<table"); got != tt.wantTables {
				t.Errorf("round-trip HTML has %d tables, want %d\nmarkdown: %q\nhtml:     %q", got, tt.wantTables, md, html)
			}
		})
	}
}

func TestHTMLToMarkdown(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains []string // Use contains for more flexible matching
	}{
		{
			name:     "empty string",
			input:    "",
			contains: []string{},
		},
		{
			name:     "paragraph",
			input:    "<p>Hello world</p>",
			contains: []string{"Hello world"},
		},
		{
			name:     "h1 heading",
			input:    "<h1>Title</h1>",
			contains: []string{"# Title"},
		},
		{
			name:     "h2 heading",
			input:    "<h2>Subtitle</h2>",
			contains: []string{"## Subtitle"},
		},
		{
			name:     "bold strong tag",
			input:    "<p>This is <strong>bold</strong> text</p>",
			contains: []string{"**bold**"},
		},
		{
			name:     "bold b tag",
			input:    "<p>This is <b>bold</b> text</p>",
			contains: []string{"**bold**"},
		},
		{
			name:     "italic em tag",
			input:    "<p>This is <em>italic</em> text</p>",
			contains: []string{"*italic*"},
		},
		{
			name:     "italic i tag",
			input:    "<p>This is <i>italic</i> text</p>",
			contains: []string{"*italic*"},
		},
		{
			name:     "inline code",
			input:    "<p>Use <code>code</code> here</p>",
			contains: []string{"`code`"},
		},
		{
			name:     "link",
			input:    `<p>Check <a href="https://example.com">this link</a></p>`,
			contains: []string{"[this link](https://example.com)"},
		},
		{
			name:     "unordered list",
			input:    "<ul><li>Item 1</li><li>Item 2</li></ul>",
			contains: []string{"- Item 1", "- Item 2"},
		},
		{
			name:     "ordered list",
			input:    "<ol><li>First</li><li>Second</li></ol>",
			contains: []string{"1. First", "2. Second"},
		},
		{
			name:     "blockquote",
			input:    "<blockquote>This is a quote</blockquote>",
			contains: []string{"> This is a quote"},
		},
		{
			name:     "code block",
			input:    `<pre><code class="language-go">func main() {}</code></pre>`,
			contains: []string{"```go", "func main() {}", "```"},
		},
		{
			name:     "horizontal rule",
			input:    "<hr>",
			contains: []string{"---"},
		},
		{
			name:     "strikethrough del",
			input:    "<p>This is <del>deleted</del> text</p>",
			contains: []string{"~~deleted~~"},
		},
		{
			name:     "strikethrough s",
			input:    "<p>This is <s>deleted</s> text</p>",
			contains: []string{"~~deleted~~"},
		},
		{
			name:     "unescapes entities",
			input:    "<p>Tom &amp; Jerry</p>",
			contains: []string{"Tom & Jerry"},
		},
		{
			name:     "image with alt",
			input:    `<img src="https://example.com/img.png" alt="My image">`,
			contains: []string{"![My image](https://example.com/img.png)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			for _, expected := range tt.contains {
				if !strings.Contains(result, expected) {
					t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nmissing: %q", tt.input, result, expected)
				}
			}
		})
	}
}

func TestRenderMarkdown(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:    "empty string",
			input:   "",
			wantErr: false,
		},
		{
			name:    "simple text",
			input:   "Hello world",
			wantErr: false,
		},
		{
			name:    "heading",
			input:   "# Hello",
			wantErr: false,
		},
		{
			name:    "bold text",
			input:   "This is **bold**",
			wantErr: false,
		},
		{
			name:    "code block",
			input:   "```go\nfunc main() {}\n```",
			wantErr: false,
		},
		{
			name:    "list",
			input:   "- Item 1\n- Item 2",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := RenderMarkdown(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("RenderMarkdown() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			// Empty input should return empty output
			if tt.input == "" && result != "" {
				t.Errorf("RenderMarkdown(%q) = %q, want empty string", tt.input, result)
			}
			// Non-empty input should return non-empty output
			if tt.input != "" && result == "" {
				t.Errorf("RenderMarkdown(%q) returned empty string", tt.input)
			}
		})
	}
}

func TestRenderMarkdownWithWidth(t *testing.T) {
	input := "This is a very long line that should be wrapped at a specific width for testing purposes."

	result80, err := RenderMarkdownWithWidth(input, 80)
	if err != nil {
		t.Fatalf("RenderMarkdownWithWidth failed: %v", err)
	}

	result40, err := RenderMarkdownWithWidth(input, 40)
	if err != nil {
		t.Fatalf("RenderMarkdownWithWidth failed: %v", err)
	}

	// Both should produce output
	if result80 == "" || result40 == "" {
		t.Error("RenderMarkdownWithWidth returned empty string")
	}
}

func TestIsMarkdown(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{
			name:     "empty string",
			input:    "",
			expected: false,
		},
		{
			name:     "plain text",
			input:    "Hello world",
			expected: false,
		},
		{
			name:     "heading",
			input:    "# Hello",
			expected: true,
		},
		{
			name:     "bold",
			input:    "This is **bold** text",
			expected: true,
		},
		{
			name:     "italic",
			input:    "This is *italic* text",
			expected: true,
		},
		{
			name:     "link",
			input:    "Check [this](https://example.com)",
			expected: true,
		},
		{
			name:     "code block",
			input:    "```go\ncode\n```",
			expected: true,
		},
		{
			name:     "unordered list",
			input:    "- Item",
			expected: true,
		},
		{
			name:     "ordered list",
			input:    "1. Item",
			expected: true,
		},
		{
			name:     "blockquote",
			input:    "> Quote",
			expected: true,
		},
		{
			name:     "multi-column table",
			input:    "| Foo | Bar |\n| --- | --- |\n| Baz | Qux |",
			expected: true,
		},
		{
			name:     "single-column table",
			input:    "| value |\n| --- |\n| item |",
			expected: true,
		},
		{
			name:     "table with CRLF line endings",
			input:    "| Foo | Bar |\r\n| --- | --- |\r\n| Baz | Qux |",
			expected: true,
		},
		{
			name:     "lone delimiter line is not a table",
			input:    "---|---",
			expected: false,
		},
		{
			name:     "prose containing pipes is not a table",
			input:    "run foo | grep bar to filter the output",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsMarkdown(tt.input)
			if result != tt.expected {
				t.Errorf("IsMarkdown(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestIsHTML(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{
			name:     "empty string",
			input:    "",
			expected: false,
		},
		{
			name:     "plain text",
			input:    "Hello world",
			expected: false,
		},
		{
			name:     "paragraph tag",
			input:    "<p>Hello</p>",
			expected: true,
		},
		{
			name:     "div tag",
			input:    "<div>Content</div>",
			expected: true,
		},
		{
			name:     "self-closing tag",
			input:    "<br />",
			expected: true,
		},
		{
			name:     "tag with attributes",
			input:    `<a href="url">link</a>`,
			expected: true,
		},
		{
			name:     "angle brackets in text",
			input:    "5 < 10",
			expected: false,
		},
		{
			name:     "markdown with asterisks",
			input:    "This is **bold**",
			expected: false,
		},
		{
			name:     "bc-attachment mention",
			input:    `<bc-attachment sgid="BAh7CEkiCG" content-type="application/vnd.basecamp.mention">@Alice</bc-attachment>`,
			expected: true,
		},
		{
			name:     "bc-attachment file",
			input:    `<bc-attachment sgid="BAh7" content-type="application/pdf" filename="report.pdf"></bc-attachment>`,
			expected: true,
		},
		{
			name:     "HTML tag inside backtick code span",
			input:    "the `<div>` container",
			expected: false,
		},
		{
			name:     "HTML tag inside multi-word code span",
			input:    "use `<strong>bold</strong>` for emphasis",
			expected: false,
		},
		{
			name:     "real HTML with code span containing tag",
			input:    `<p>the <code>&lt;div&gt;</code> container</p>`,
			expected: true,
		},
		{
			name:     "HTML tag inside fenced code block",
			input:    "```\n<div>hello</div>\n```",
			expected: false,
		},
		{
			name:     "mixed markdown with code span tag",
			input:    "Check `<br>` and **bold** text",
			expected: false,
		},
		{
			name:     "escaped safe tag is not HTML",
			input:    `\<div>hello\</div>`,
			expected: false,
		},
		{
			name:     "escaped bc-attachment tag is not HTML",
			input:    `\<bc-attachment sgid="x">\</bc-attachment>`,
			expected: false,
		},
		{
			// A plain BC3 table response carries no other formatting tags, so
			// IsHTML must recognize <table> itself, or the raw markup would leak
			// to the reader instead of being converted for display.
			name:     "bc3-wrapped table",
			input:    "<figure><table><thead><tr><th>Foo</th></tr></thead><tbody><tr><td>Baz</td></tr></tbody></table></figure>",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsHTML(tt.input)
			if result != tt.expected {
				t.Errorf("IsHTML(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestHasComplexTableHTML(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{name: "colspan cell", input: `<table><tr><td colspan="2">x</td></tr></table>`, expected: true},
		{name: "rowspan cell", input: `<table><tr><td rowspan="3">x</td><td>y</td></tr></table>`, expected: true},
		{name: "uppercase colspan", input: `<TABLE><TR><TD COLSPAN="2">x</TD></TR></TABLE>`, expected: true},
		{name: "whitespace around colspan equals", input: `<table><tr><td colspan = "2">x</td></tr></table>`, expected: true},
		{name: "colspan mentioned in cell text stays simple", input: "<table><tr><td>Set colspan=2 here</td></tr></table>", expected: false},
		{name: "second header row", input: "<table><thead><tr><th>A</th></tr><tr><th>B</th></tr></thead></table>", expected: true},
		{name: "div-separated cell", input: "<table><tr><td><div>one</div><div>two</div></td></tr></table>", expected: true},
		{name: "single-div cell stays simple", input: "<table><tr><td><div>one</div></td></tr></table>", expected: false},
		{name: "partially wrapped cell", input: "<table><tr><td>before<p>inside</p>after</td></tr></table>", expected: true},
		{name: "hr in cell", input: "<table><tr><td>a<hr>b</td></tr></table>", expected: true},
		{name: "body cell align conflicts with column", input: `<table><tr><th>h</th></tr><tr><td align="right">x</td></tr></table>`, expected: true},
		{name: "body cell align matches column stays simple", input: `<table><tr><th align="right">h</th></tr><tr><td align="right">x</td></tr></table>`, expected: false},
		{name: "styled span in cell", input: `<table><tr><td><span style="color: red">urgent</span></td></tr></table>`, expected: true},
		{name: "plain span in cell stays simple", input: "<table><tr><td><span>plain</span></td></tr></table>", expected: false},
		{name: "nested table", input: "<table><tr><td><table><tr><td>x</td></tr></table></td></tr></table>", expected: true},
		{name: "list in cell", input: "<table><tr><td><ul><li>x</li></ul></td></tr></table>", expected: true},
		{name: "ordered list in cell", input: "<table><tr><td><ol><li>x</li></ol></td></tr></table>", expected: true},
		{name: "code block in cell", input: "<table><tr><td><pre>x</pre></td></tr></table>", expected: true},
		{name: "blockquote in cell", input: "<table><tr><td><blockquote>x</blockquote></td></tr></table>", expected: true},
		{name: "heading in cell", input: "<table><tr><td><h3>x</h3></td></tr></table>", expected: true},
		{name: "plain grid", input: "<table><thead><tr><th>a</th></tr></thead><tbody><tr><td>x</td></tr></tbody></table>", expected: false},
		{name: "grid with inline formatting", input: "<table><tr><td><strong>x</strong> and <a href=\"u\">y</a></td></tr></table>", expected: false},
		{name: "no table at all", input: "<p>colspan= is mentioned outside a table</p><ul><li>x</li></ul>", expected: false},
		{name: "block after simple table", input: "<table><tr><td>x</td></tr></table><ul><li>y</li></ul>", expected: false},
		{name: "second table is complex", input: `<table><tr><td>x</td></tr></table><table><tr><td colspan="2">y</td></tr></table>`, expected: true},
		{name: "caption", input: "<table><caption>c</caption><tr><td>x</td></tr></table>", expected: true},
		{name: "rowless table with content", input: "<table><div>orphan</div></table>", expected: true},
		{name: "cellless row with content", input: "<table><tr>orphan</tr></table>", expected: true},
		{name: "empty table stays simple", input: "<table></table>", expected: false},
		{name: "unclosed table", input: "<table><tr><td>x</td></tr>", expected: true},
		{name: "image in cell", input: `<table><tr><td><img src="u" alt="a"></td></tr></table>`, expected: true},
		{name: "attachment in cell", input: `<table><tr><td><bc-attachment filename="f.pdf"/></td></tr></table>`, expected: true},
		{name: "mention in cell stays simple", input: `<table><tr><td><bc-attachment content-type="application/vnd.basecamp.mention"><figure><img alt="Jane"><figcaption>Jane</figcaption></figure></bc-attachment></td></tr></table>`, expected: false},
		{name: "multi-paragraph cell", input: "<table><tr><td><p>a</p><p>b</p></td></tr></table>", expected: true},
		{name: "br in cell", input: "<table><tr><td>a<br>b</td></tr></table>", expected: true},
		{name: "single-paragraph cell stays simple", input: "<table><tr><td><p>a</p></td></tr></table>", expected: false},
		{name: "table inside blockquote", input: "<blockquote><table><tr><td>x</td></tr></table></blockquote>", expected: true},
		{name: "table inside list item", input: "<ul><li><table><tr><td>x</td></tr></table></li></ul>", expected: true},
		{name: "blockquote then separate table", input: "<blockquote>quote</blockquote><table><tr><td>x</td></tr></table>", expected: false},
		{name: "word starting with table", input: "the tablet is here", expected: false},
		{name: "pipe markdown", input: "| a | b |\n| --- | --- |\n| 1 | 2 |", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasComplexTableHTML(tt.input); got != tt.expected {
				t.Errorf("HasComplexTableHTML(%q) = %v, want %v", tt.input, got, tt.expected)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	// Test that converting Markdown -> HTML -> Markdown preserves meaning
	tests := []struct {
		name     string
		markdown string
	}{
		{
			name:     "heading",
			markdown: "# Hello",
		},
		{
			name:     "bold text",
			markdown: "This is **bold** text",
		},
		{
			name:     "link",
			markdown: "[link](https://example.com)",
		},
		{
			name:     "unordered list",
			markdown: "- Item 1\n- Item 2",
		},
		{
			name:     "consecutive lines merge into single paragraph",
			markdown: "Line 1\nLine 2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			html := MarkdownToHTML(tt.markdown)
			if html == "" {
				t.Errorf("MarkdownToHTML(%q) returned empty", tt.markdown)
				return
			}

			back := HTMLToMarkdown(html)
			if back == "" {
				t.Errorf("HTMLToMarkdown(%q) returned empty", html)
				return
			}

			// The round-trip should preserve the basic structure
			// Note: exact equality is not expected due to formatting differences
			t.Logf("Original: %q", tt.markdown)
			t.Logf("HTML: %q", html)
			t.Logf("Back: %q", back)
		})
	}

	// Consecutive lines should round-trip through a single paragraph
	t.Run("consecutive lines round-trip as single paragraph", func(t *testing.T) {
		input := "Line 1\nLine 2"
		html := MarkdownToHTML(input)
		back := HTMLToMarkdown(html)
		if strings.Contains(back, "\n\n") {
			t.Errorf("round-trip produced two paragraphs, want one\nhtml: %q\nback: %q", html, back)
		}
		if !strings.Contains(back, "Line 1") || !strings.Contains(back, "Line 2") {
			t.Errorf("round-trip lost content\nhtml: %q\nback: %q", html, back)
		}
	})
}

func TestMarkdownToHTMLListVariants(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "dash list",
			input:    "- Item",
			expected: "<ul>\n<li>Item</li>\n</ul>",
		},
		{
			name:     "asterisk list",
			input:    "* Item",
			expected: "<ul>\n<li>Item</li>\n</ul>",
		},
		{
			name:     "plus list",
			input:    "+ Item",
			expected: "<ul>\n<li>Item</li>\n</ul>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestAttachmentToHTML(t *testing.T) {
	got := AttachmentToHTML("BAh123==", "report.pdf", "application/pdf")
	want := `<bc-attachment sgid="BAh123==" content-type="application/pdf" filename="report.pdf"></bc-attachment>`
	if got != want {
		t.Errorf("AttachmentToHTML\ngot:  %s\nwant: %s", got, want)
	}
}

func TestAttachmentToHTMLEscapes(t *testing.T) {
	got := AttachmentToHTML(`bad"sgid`, `file"name.pdf`, `type"bad`)
	if !strings.Contains(got, "&quot;") {
		t.Errorf("AttachmentToHTML should escape quotes, got: %s", got)
	}
}

func TestEmbedAttachments(t *testing.T) {
	html := "<p>Hello</p>"
	refs := []AttachmentRef{
		{SGID: "abc", Filename: "doc.pdf", ContentType: "application/pdf"},
		{SGID: "def", Filename: "img.png", ContentType: "image/png"},
	}
	got := EmbedAttachments(html, refs)
	if !strings.Contains(got, "<p>Hello</p>") {
		t.Error("EmbedAttachments should preserve original HTML")
	}
	if !strings.Contains(got, `filename="doc.pdf"`) {
		t.Error("EmbedAttachments should include first attachment")
	}
	if !strings.Contains(got, `filename="img.png"`) {
		t.Error("EmbedAttachments should include second attachment")
	}
}

func TestEmbedAttachmentsEmpty(t *testing.T) {
	html := "<p>Hello</p>"
	got := EmbedAttachments(html, nil)
	if got != html {
		t.Errorf("EmbedAttachments(nil) should return input unchanged, got: %s", got)
	}
}

func TestHTMLToMarkdownBcAttachment(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains string
	}{
		{
			name:     "attachment with filename",
			input:    `<p>Here's the doc</p><bc-attachment sgid="BAh" content-type="application/pdf" filename="report.pdf"></bc-attachment>`,
			contains: "📎 report.pdf",
		},
		{
			name:     "attachment self-closing",
			input:    `<bc-attachment sgid="x" filename="img.png" content-type="image/png"/>`,
			contains: "📎 img.png",
		},
		{
			name:     "multiple attachments",
			input:    `<bc-attachment sgid="a" filename="one.pdf" content-type="application/pdf"></bc-attachment><bc-attachment sgid="b" filename="two.zip" content-type="application/zip"></bc-attachment>`,
			contains: "📎 one.pdf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := HTMLToMarkdown(tt.input)
			if !strings.Contains(result, tt.contains) {
				t.Errorf("HTMLToMarkdown(%q)\ngot:  %q\nmissing: %q", tt.input, result, tt.contains)
			}
		})
	}
}

func TestHTMLToMarkdown_Mention(t *testing.T) {
	input := `<p>Hey <bc-attachment sgid="BAh7CEkiCG" content-type="application/vnd.basecamp.mention">@Alice</bc-attachment> check this</p>`
	result := HTMLToMarkdown(input)
	if !strings.Contains(result, "**@Alice**") {
		t.Errorf("mention not rendered as bold\ngot: %q", result)
	}
	if strings.Contains(result, "bc-attachment") {
		t.Errorf("bc-attachment tag leaked through\ngot: %q", result)
	}
}

func TestHTMLToMarkdown_MentionFigureAttachment(t *testing.T) {
	input := `<div><bc-attachment sgid="x" content-type="application/vnd.basecamp.mention"><figure><img alt="Rob Zolkos"><figcaption>Rob</figcaption></figure></bc-attachment>&nbsp;hello</div>`
	result := HTMLToMarkdown(input)
	if !strings.Contains(result, "**@Rob** hello") {
		t.Errorf("figure mention not rendered cleanly\ngot: %q", result)
	}
	if strings.Contains(result, "📎 attachment") {
		t.Errorf("figure mention should not render as generic attachment\ngot: %q", result)
	}
}

func TestHTMLToMarkdown_AttachmentNoFilename(t *testing.T) {
	input := `<bc-attachment sgid="BAh7" content-type="image/png"></bc-attachment>`
	result := HTMLToMarkdown(input)
	if !strings.Contains(result, "📎 attachment") {
		t.Errorf("attachment without filename not rendered\ngot: %q", result)
	}
}

func TestHTMLToMarkdownPreservesContent(t *testing.T) {
	// Test that complex HTML structures are handled
	input := `<h1>Main Title</h1>
<p>This is a paragraph with <strong>bold</strong> and <em>italic</em> text.</p>
<ul>
<li>First item</li>
<li>Second item</li>
</ul>
<p>Check out <a href="https://example.com">this link</a>.</p>`

	result := HTMLToMarkdown(input)

	// Check key elements are present
	checks := []string{
		"# Main Title",
		"**bold**",
		"*italic*",
		"- First item",
		"- Second item",
		"[this link](https://example.com)",
	}

	for _, check := range checks {
		if !strings.Contains(result, check) {
			t.Errorf("HTMLToMarkdown result missing %q\nFull result: %q", check, result)
		}
	}
}

func TestMentionToHTML(t *testing.T) {
	got := MentionToHTML("sgid-abc123", "John Doe")
	expected := `<bc-attachment sgid="sgid-abc123" content-type="application/vnd.basecamp.mention">@John Doe</bc-attachment>`
	if got != expected {
		t.Errorf("MentionToHTML() = %q, want %q", got, expected)
	}
}

func TestResolveMentions(t *testing.T) {
	lookup := func(name string) (sgid, displayName string, err error) {
		people := map[string][2]string{
			"John":            {"sgid-john", "John Doe"},
			"John Doe":        {"sgid-john", "John Doe"},
			"Igor":            {"sgid-igor", "Igor Logachev"},
			"Igor Logachev":   {"sgid-igor", "Igor Logachev"},
			"José":            {"sgid-jose", "José García"},
			"R2-D2":           {"sgid-r2", "R2-D2"},
			"Jean-Luc Picard": {"sgid-picard", "Jean-Luc Picard"},
			"Ann Smith-Jones": {"sgid-ann", "Ann Smith-Jones"},
			"Zoë-José":        {"sgid-zoe", "Zoë-José"},
		}
		if p, ok := people[name]; ok {
			return p[0], p[1], nil
		}
		return "", "", fmt.Errorf("not found: %s", name)
	}

	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "single mention",
			input:    `<p>Hey @John, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("sgid-john", "John Doe") + `, check this</p>`,
		},
		{
			name:     "first.last mention",
			input:    `<p>Hey @Igor.Logachev, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("sgid-igor", "Igor Logachev") + `, check this</p>`,
		},
		{
			name:     "multiple mentions",
			input:    `<p>@John and @Igor please review</p>`,
			expected: `<p>` + MentionToHTML("sgid-john", "John Doe") + ` and ` + MentionToHTML("sgid-igor", "Igor Logachev") + ` please review</p>`,
		},
		{
			name:     "no mentions",
			input:    `<p>Hello world</p>`,
			expected: `<p>Hello world</p>`,
		},
		{
			name:     "mention at start of line",
			input:    `@John hello`,
			expected: MentionToHTML("sgid-john", "John Doe") + ` hello`,
		},
		{
			name:     "email not treated as mention",
			input:    `<p>Send to user@John.com</p>`,
			expected: `<p>Send to user@John.com</p>`,
		},
		{
			name:    "unresolved mention is error",
			input:   `<p>Hey @Unknown</p>`,
			wantErr: true,
		},
		{
			name:     "mention inside HTML tag is skipped",
			input:    `<a href="@John">link</a>`,
			expected: `<a href="@John">link</a>`,
		},
		{
			name:     "mention inside existing bc-attachment is skipped",
			input:    `<bc-attachment sgid="x" content-type="application/vnd.basecamp.mention">@John</bc-attachment>`,
			expected: `<bc-attachment sgid="x" content-type="application/vnd.basecamp.mention">@John</bc-attachment>`,
		},
		{
			name:     "unicode name mention",
			input:    `<p>Hey @José, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("sgid-jose", "José García") + `, check this</p>`,
		},
		{
			name:     "mention inside code block is skipped",
			input:    `<p>Use <code>@John</code> syntax</p>`,
			expected: `<p>Use <code>@John</code> syntax</p>`,
		},
		{
			name:     "mention inside pre block is skipped",
			input:    `<pre>@John example</pre>`,
			expected: `<pre>@John example</pre>`,
		},
		{
			name:     "mention after closed code block is resolved",
			input:    `<code>@John</code> @John`,
			expected: `<code>@John</code> ` + MentionToHTML("sgid-john", "John Doe"),
		},
		{
			name:     "mention after closed attachment is resolved",
			input:    `<bc-attachment sgid="x">@John</bc-attachment> @John`,
			expected: `<bc-attachment sgid="x">@John</bc-attachment> ` + MentionToHTML("sgid-john", "John Doe"),
		},
		{
			name:     "mention after self-closing bc-attachment is resolved",
			input:    `<bc-attachment sgid="x" content-type="image/png"/> @John check this`,
			expected: `<bc-attachment sgid="x" content-type="image/png"/> ` + MentionToHTML("sgid-john", "John Doe") + ` check this`,
		},
		{
			name:     "mention inside pre after preview tag is skipped",
			input:    `<preview>stuff</preview><pre>@John example</pre>`,
			expected: `<preview>stuff</preview><pre>@John example</pre>`,
		},
		// Expanded prefix tests
		{
			name:     "mention after open paren",
			input:    `<p>(@John) check this</p>`,
			expected: `<p>(` + MentionToHTML("sgid-john", "John Doe") + `) check this</p>`,
		},
		{
			name:     "mention after open bracket",
			input:    `<p>[@John] check this</p>`,
			expected: `<p>[` + MentionToHTML("sgid-john", "John Doe") + `] check this</p>`,
		},
		{
			name:     "mention after double quote",
			input:    `<p>"@John" check this</p>`,
			expected: `<p>"` + MentionToHTML("sgid-john", "John Doe") + `" check this</p>`,
		},
		{
			name:     "mention after single quote",
			input:    `<p>'@John' check this</p>`,
			expected: `<p>'` + MentionToHTML("sgid-john", "John Doe") + `' check this</p>`,
		},
		// Hyphenated names
		{
			name:     "hyphenated name",
			input:    `<p>Hey @R2-D2, hi</p>`,
			expected: `<p>Hey ` + MentionToHTML("sgid-r2", "R2-D2") + `, hi</p>`,
		},
		{
			name:     "hyphenated name at the end",
			input:    `@R2-D2`,
			expected: MentionToHTML("sgid-r2", "R2-D2"),
		},
		{
			name:     "hyphenated name before a period",
			input:    `<p>Ask @R2-D2.</p>`,
			expected: `<p>Ask ` + MentionToHTML("sgid-r2", "R2-D2") + `.</p>`,
		},
		{
			name:     "name before a spaced dash",
			input:    `<p>@R2-D2 - hi</p>`,
			expected: `<p>` + MentionToHTML("sgid-r2", "R2-D2") + ` - hi</p>`,
		},
		{
			name:     "hyphenated first name",
			input:    `<p>@Jean-Luc.Picard hi</p>`,
			expected: `<p>` + MentionToHTML("sgid-picard", "Jean-Luc Picard") + ` hi</p>`,
		},
		{
			name:     "hyphenated last name",
			input:    `<p>@Ann.Smith-Jones hi</p>`,
			expected: `<p>` + MentionToHTML("sgid-ann", "Ann Smith-Jones") + ` hi</p>`,
		},
		{
			name:     "hyphenated name with accents",
			input:    `<p>@Zoë-José hi</p>`,
			expected: `<p>` + MentionToHTML("sgid-zoe", "Zoë-José") + ` hi</p>`,
		},
		{
			name:     "hyphenated name inside code is skipped",
			input:    `<code>@R2-D2</code>`,
			expected: `<code>@R2-D2</code>`,
		},
		{
			name:     "hyphenated name mid-word is skipped",
			input:    `<p>me@R2-D2</p>`,
			expected: `<p>me@R2-D2</p>`,
		},
		{
			name:    "unknown hyphenated name is not the part before the hyphen",
			input:   `<p>Hey @John-Doe</p>`,
			wantErr: true,
		},
		// Trailing-character bailout tests
		{
			name:     "dangling hyphen bailout",
			input:    `<p>Hey @John- and @John--Doe</p>`,
			expected: `<p>Hey @John- and @John--Doe</p>`,
			wantErr:  false,
		},
		{
			name:     "apostrophe letter bailout",
			input:    `<p>Hey @John's stuff</p>`,
			expected: `<p>Hey @John's stuff</p>`,
			wantErr:  false,
		},
		{
			name:     "apostrophe then non-letter is not bailout",
			input:    `<p>'@John' said hi</p>`,
			expected: `<p>'` + MentionToHTML("sgid-john", "John Doe") + `' said hi</p>`,
		},
		// Case-insensitive bc-attachment guard
		{
			name:     "uppercase BC-ATTACHMENT skips inner mention",
			input:    `<BC-ATTACHMENT sgid="x" content-type="application/vnd.basecamp.mention">@John</BC-ATTACHMENT>`,
			expected: `<BC-ATTACHMENT sgid="x" content-type="application/vnd.basecamp.mention">@John</BC-ATTACHMENT>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, lookup, nil, nil)
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
		})
	}
}

func TestResolveMentions_MentionSGID(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "mention scheme — zero API calls",
			input:    `<a href="mention:BAh7CEkiCG">@Jane Smith</a>`,
			expected: MentionToHTML("BAh7CEkiCG", "Jane Smith"),
		},
		{
			name:     "mention scheme without @ in link text",
			input:    `<a href="mention:BAh7CEkiCG">Jane Smith</a>`,
			expected: MentionToHTML("BAh7CEkiCG", "Jane Smith"),
		},
		{
			name:     "mention in paragraph",
			input:    `<p>Hey <a href="mention:BAh7CEkiCG">@Jane Smith</a>, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("BAh7CEkiCG", "Jane Smith") + `, check this</p>`,
		},
		{
			name:     "mention inside code block is skipped",
			input:    `<code><a href="mention:BAh7">@Jane</a></code>`,
			expected: `<code><a href="mention:BAh7">@Jane</a></code>`,
		},
		{
			name:     "mention inside pre block is skipped",
			input:    `<pre><a href="mention:BAh7">@Jane</a></pre>`,
			expected: `<pre><a href="mention:BAh7">@Jane</a></pre>`,
		},
		{
			name:     "mention inside bc-attachment is skipped",
			input:    `<bc-attachment sgid="x" content-type="text/plain"><a href="mention:BAh7">@Jane</a></bc-attachment>`,
			expected: `<bc-attachment sgid="x" content-type="text/plain"><a href="mention:BAh7">@Jane</a></bc-attachment>`,
		},
		{
			name:     "uppercase BC-ATTACHMENT around mention anchor is skipped",
			input:    `<BC-ATTACHMENT sgid="x" content-type="text/plain"><a href="mention:BAh7">@Jane</a></BC-ATTACHMENT>`,
			expected: `<BC-ATTACHMENT sgid="x" content-type="text/plain"><a href="mention:BAh7">@Jane</a></BC-ATTACHMENT>`,
		},
		{
			name:     "normal link scheme is not intercepted by anchor regex",
			input:    `<a href="http://example.com">link text</a>`,
			expected: `<a href="http://example.com">link text</a>`,
		},
		{
			name:     "mention scheme with HTML entities in link text does not double-escape",
			input:    `<a href="mention:sgid-att">@AT&amp;T</a>`,
			expected: MentionToHTML("sgid-att", "AT&T"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, nil, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
		})
	}
}

func TestResolveMentions_PersonID(t *testing.T) {
	lookupByID := func(id string) (string, string, error) {
		people := map[string][2]string{
			"42000": {"sgid-jane", "Jane Smith"},
			"42001": {"sgid-bob", "Bob Jones"},
		}
		if p, ok := people[id]; ok {
			return p[0], p[1], nil
		}
		return "", "", fmt.Errorf("person not found: %s", id)
	}

	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "person scheme — uses canonical name",
			input:    `<a href="person:42000">@Wrong Name</a>`,
			expected: MentionToHTML("sgid-jane", "Jane Smith"),
		},
		{
			name:     "person scheme in paragraph",
			input:    `<p>Hey <a href="person:42000">@Jane</a>, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("sgid-jane", "Jane Smith") + `, check this</p>`,
		},
		{
			name:    "person scheme — not pingable",
			input:   `<a href="person:99999">@Nobody</a>`,
			wantErr: true,
		},
		{
			name:     "person inside code block is skipped",
			input:    `<code><a href="person:42000">@Jane</a></code>`,
			expected: `<code><a href="person:42000">@Jane</a></code>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, nil, nil, lookupByID)
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
		})
	}
}

func TestResolveMentions_SGIDInline(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "sgid inline — direct embed",
			input:    `<p>Hey @sgid:BAh7CEkiCG, check this</p>`,
			expected: `<p>Hey ` + MentionToHTML("BAh7CEkiCG", "BAh7CEkiCG") + `, check this</p>`,
		},
		{
			name:     "sgid at start of line",
			input:    `@sgid:BAh7CEkiCG check this`,
			expected: MentionToHTML("BAh7CEkiCG", "BAh7CEkiCG") + ` check this`,
		},
		{
			name:     "sgid with base64 chars",
			input:    `<p>Hey @sgid:BAh7+CG/k=, check</p>`,
			expected: `<p>Hey ` + MentionToHTML("BAh7+CG/k=", "BAh7+CG/k=") + `, check</p>`,
		},
		{
			name:     "sgid inside code is skipped",
			input:    `<code>@sgid:BAh7CEkiCG</code>`,
			expected: `<code>@sgid:BAh7CEkiCG</code>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, nil, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
		})
	}
}

func TestResolveMentions_Mixed(t *testing.T) {
	lookup := func(name string) (string, string, error) {
		if name == "John" || name == "John Doe" {
			return "sgid-john", "John Doe", nil
		}
		return "", "", fmt.Errorf("not found: %s", name)
	}

	t.Run("markdown mention resolved first then fuzzy", func(t *testing.T) {
		input := `<p><a href="mention:BAh7">@Jane</a> and @John</p>`
		expected := `<p>` + MentionToHTML("BAh7", "Jane") + ` and ` + MentionToHTML("sgid-john", "John Doe") + `</p>`
		result, err := ResolveMentions(input, lookup, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result.HTML != expected {
			t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, expected)
		}
	})
}

func TestResolveMentions_PersonSchemeNilLookup(t *testing.T) {
	input := `<a href="person:42000">@Jane</a>`
	_, err := ResolveMentions(input, nil, nil, nil)
	if err == nil {
		t.Error("expected error for person: scheme with nil lookupByID")
	}
}

func TestResolveMentions_ErrMentionSkip(t *testing.T) {
	lookup := func(name string) (string, string, error) {
		people := map[string][2]string{
			"John":     {"sgid-john", "John Doe"},
			"John Doe": {"sgid-john", "John Doe"},
			"Beth":     {"sgid-beth", "Beth Smith"},
		}
		if p, ok := people[name]; ok {
			return p[0], p[1], nil
		}
		return "", "", fmt.Errorf("%w: not found: %s", ErrMentionSkip, name)
	}

	t.Run("mixed valid and invalid mentions", func(t *testing.T) {
		input := `<p>Hey @John, @Beth, and @Bobby are you around</p>`
		result, err := ResolveMentions(input, lookup, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		expected := `<p>Hey ` + MentionToHTML("sgid-john", "John Doe") + `, ` +
			MentionToHTML("sgid-beth", "Beth Smith") + `, and @Bobby are you around</p>`
		if result.HTML != expected {
			t.Errorf("HTML =\n  %q\nwant:\n  %q", result.HTML, expected)
		}
		if len(result.Unresolved) != 1 || result.Unresolved[0] != "@Bobby" {
			t.Errorf("Unresolved = %v, want [@Bobby]", result.Unresolved)
		}
	})

	t.Run("all invalid fuzzy mentions preserves input order", func(t *testing.T) {
		input := `<p>Hey @Unknown and @Nobody</p>`
		result, err := ResolveMentions(input, lookup, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if result.HTML != input {
			t.Errorf("HTML should be unchanged, got:\n  %q", result.HTML)
		}
		want := []string{"@Unknown", "@Nobody"}
		if len(result.Unresolved) != len(want) {
			t.Fatalf("Unresolved = %v, want %v", result.Unresolved, want)
		}
		for i, name := range want {
			if result.Unresolved[i] != name {
				t.Errorf("Unresolved[%d] = %q, want %q", i, result.Unresolved[i], name)
			}
		}
	})

	t.Run("all valid mentions returns empty unresolved", func(t *testing.T) {
		input := `<p>Hey @John and @Beth</p>`
		result, err := ResolveMentions(input, lookup, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(result.Unresolved) != 0 {
			t.Errorf("Unresolved should be empty, got %v", result.Unresolved)
		}
	})

	t.Run("non-skip error still fails", func(t *testing.T) {
		failLookup := func(name string) (string, string, error) {
			return "", "", fmt.Errorf("network timeout")
		}
		input := `<p>Hey @John</p>`
		_, err := ResolveMentions(input, failLookup, nil, nil)
		if err == nil {
			t.Error("expected error for non-skip failure")
		}
	})

	t.Run("person ID scheme still hard fails", func(t *testing.T) {
		lookupByID := func(id string) (string, string, error) {
			return "", "", fmt.Errorf("not pingable")
		}
		input := `<a href="person:99999">@Ghost</a>`
		_, err := ResolveMentions(input, lookup, nil, lookupByID)
		if err == nil {
			t.Error("expected error for person:ID resolution failure")
		}
	})
}

func TestParseAttachments(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		expected int
		check    func(*testing.T, []ParsedAttachment)
	}{
		{
			name:     "no attachments",
			html:     `<p>Just some regular HTML content</p>`,
			expected: 0,
		},
		{
			name:     "empty string",
			html:     "",
			expected: 0,
		},
		{
			name: "single image with nested figure",
			html: `<bc-attachment sgid="BAh7CEkiCG" content-type="image/jpeg" width="2560" height="1536" url="https://example.com/image.jpg" href="https://example.com/image.jpg" filename="photo.jpg" caption="My photo">
  <figure><img src="..."><figcaption>My photo</figcaption></figure>
</bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.SGID != "BAh7CEkiCG" {
					t.Errorf("SGID = %q, want BAh7CEkiCG", a.SGID)
				}
				if a.ContentType != "image/jpeg" {
					t.Errorf("ContentType = %q, want image/jpeg", a.ContentType)
				}
				if a.Filename != "photo.jpg" {
					t.Errorf("Filename = %q, want photo.jpg", a.Filename)
				}
				if a.Caption != "My photo" {
					t.Errorf("Caption = %q, want My photo", a.Caption)
				}
				if a.Width != "2560" || a.Height != "1536" {
					t.Errorf("Dimensions = %sx%s, want 2560x1536", a.Width, a.Height)
				}
				if !a.IsImage() {
					t.Error("IsImage() = false, want true")
				}
				if a.DisplayName() != "My photo" {
					t.Errorf("DisplayName() = %q, want My photo", a.DisplayName())
				}
			},
		},
		{
			name: "multiple attachments",
			html: `<div>
  <bc-attachment sgid="SGIDone" content-type="image/png" filename="first.png" url="https://example.com/first.png"></bc-attachment>
  <bc-attachment sgid="SGIDtwo" content-type="image/gif" filename="second.gif" url="https://example.com/second.gif"></bc-attachment>
</div>`,
			expected: 2,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if atts[0].Filename != "first.png" {
					t.Errorf("first filename = %q, want first.png", atts[0].Filename)
				}
				if atts[1].Filename != "second.gif" {
					t.Errorf("second filename = %q, want second.gif", atts[1].Filename)
				}
			},
		},
		{
			name:     "self-closing tag",
			html:     `<bc-attachment sgid="TEST123" content-type="application/pdf" filename="document.pdf" url="https://example.com/doc.pdf" />`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.ContentType != "application/pdf" {
					t.Errorf("ContentType = %q, want application/pdf", a.ContentType)
				}
				if a.IsImage() {
					t.Error("IsImage() = true, want false for PDF")
				}
			},
		},
		{
			name: "mentions filtered out",
			html: `<bc-attachment sgid="MENTION1" content-type="application/vnd.basecamp.mention">@Jane</bc-attachment>
<bc-attachment sgid="FILE1" content-type="image/png" filename="real.png"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if atts[0].Filename != "real.png" {
					t.Errorf("Filename = %q, want real.png", atts[0].Filename)
				}
			},
		},
		{
			name:     "apostrophe in double-quoted attribute value",
			html:     `<bc-attachment sgid="APO1" content-type="image/jpeg" filename="Brian's Report.jpg" caption="It's done"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.Filename != "Brian's Report.jpg" {
					t.Errorf("Filename = %q, want %q", a.Filename, "Brian's Report.jpg")
				}
				if a.Caption != "It's done" {
					t.Errorf("Caption = %q, want %q", a.Caption, "It's done")
				}
			},
		},
		{
			name:     "single-quoted attribute values",
			html:     `<bc-attachment sgid='SQ1' content-type='image/png' filename='single.png' url='https://example.com/single.png'></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.SGID != "SQ1" {
					t.Errorf("SGID = %q, want SQ1", a.SGID)
				}
				if a.Filename != "single.png" {
					t.Errorf("Filename = %q, want single.png", a.Filename)
				}
			},
		},
		{
			name:     "url attr not confused with data-url",
			html:     `<bc-attachment sgid="BD1" content-type="image/png" data-url="https://wrong.com" url="https://right.com" filename="boundary.png"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.URL != "https://right.com" {
					t.Errorf("URL = %q, want https://right.com", a.URL)
				}
			},
		},
		{
			name:     "HTML entities decoded in attributes",
			html:     `<bc-attachment sgid="ENT1" content-type="image/png" filename="O&#39;Brien &amp; Co.png" url="https://example.com/file?a=1&amp;b=2"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.Filename != "O'Brien & Co.png" {
					t.Errorf("Filename = %q, want %q", a.Filename, "O'Brien & Co.png")
				}
				if a.URL != "https://example.com/file?a=1&b=2" {
					t.Errorf("URL = %q, want decoded URL", a.URL)
				}
			},
		},
		{
			name:     "tag boundary prevents false match on bc-attachment-foo",
			html:     `<bc-attachment-custom sgid="NOPE" content-type="image/png" filename="nope.png"></bc-attachment-custom>`,
			expected: 0,
		},
		{
			name: "case-insensitive mention filtering",
			html: `<bc-attachment sgid="M1" content-type="Application/Vnd.Basecamp.Mention">@Jane</bc-attachment>
<bc-attachment sgid="F1" content-type="image/png" filename="real.png"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if atts[0].Filename != "real.png" {
					t.Errorf("Filename = %q, want real.png", atts[0].Filename)
				}
			},
		},
		{
			name:     "mixed-case image content type",
			html:     `<bc-attachment sgid="MC1" content-type="Image/PNG" filename="mixed.png"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if !atts[0].IsImage() {
					t.Error("IsImage() = false for mixed-case Image/PNG, want true")
				}
			},
		},
		{
			name:     "uppercase tag name",
			html:     `<BC-ATTACHMENT sgid="UP1" content-type="image/png" filename="upper.png"></BC-ATTACHMENT>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if atts[0].Filename != "upper.png" {
					t.Errorf("Filename = %q, want upper.png", atts[0].Filename)
				}
			},
		},
		{
			name:     "filesize extracted",
			html:     `<bc-attachment sgid="FS1" content-type="application/pdf" filename="report.pdf" filesize="12345" href="https://example.com/report.pdf"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				if atts[0].Filesize != "12345" {
					t.Errorf("Filesize = %q, want 12345", atts[0].Filesize)
				}
			},
		},
		{
			name:     "bare tag with no attributes",
			html:     `<bc-attachment>content</bc-attachment>`,
			expected: 1,
		},
		{
			name:     "missing attributes handled gracefully",
			html:     `<bc-attachment sgid="BARE"></bc-attachment>`,
			expected: 1,
			check: func(t *testing.T, atts []ParsedAttachment) {
				a := atts[0]
				if a.SGID != "BARE" {
					t.Errorf("SGID = %q, want BARE", a.SGID)
				}
				if a.Filename != "" {
					t.Errorf("Filename = %q, want empty", a.Filename)
				}
				if a.DisplayName() != "Unnamed attachment" {
					t.Errorf("DisplayName() = %q, want Unnamed attachment", a.DisplayName())
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			atts := ParseAttachments(tt.html)
			if len(atts) != tt.expected {
				t.Fatalf("got %d attachments, want %d", len(atts), tt.expected)
			}
			if tt.check != nil {
				tt.check(t, atts)
			}
		})
	}
}

func TestParsedAttachmentDisplayName(t *testing.T) {
	tests := []struct {
		name     string
		att      ParsedAttachment
		expected string
	}{
		{"caption wins", ParsedAttachment{Caption: "My Caption", Filename: "file.jpg"}, "My Caption"},
		{"filename fallback", ParsedAttachment{Filename: "document.pdf"}, "document.pdf"},
		{"unnamed fallback", ParsedAttachment{}, "Unnamed attachment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.att.DisplayName(); got != tt.expected {
				t.Errorf("DisplayName() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestParsedAttachmentDisplayURL(t *testing.T) {
	tests := []struct {
		name     string
		att      ParsedAttachment
		expected string
	}{
		{"Href wins over preview URL", ParsedAttachment{URL: "https://preview.example.com/icon", Href: "https://storage.example.com/download/file.csv"}, "https://storage.example.com/download/file.csv"},
		{"URL fallback when Href missing", ParsedAttachment{URL: "https://preview.example.com/icon"}, "https://preview.example.com/icon"},
		{"Href only", ParsedAttachment{Href: "https://storage.example.com/download/file.csv"}, "https://storage.example.com/download/file.csv"},
		{"empty", ParsedAttachment{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.att.DisplayURL(); got != tt.expected {
				t.Errorf("DisplayURL() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestMarkdownToHTMLInsertsParagraphSeparators(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "two contiguous paragraphs get a separator",
			input:    "<p>Line 1</p><p>Line 2</p>",
			expected: "<p>Line 1</p><p><br></p><p>Line 2</p>",
		},
		{
			name:     "three contiguous paragraphs get separators between each",
			input:    "<p>A</p><p>B</p><p>C</p>",
			expected: "<p>A</p><p><br></p><p>B</p><p><br></p><p>C</p>",
		},
		{
			name:     "paragraphs with attributes are separated",
			input:    `<p dir="auto">A</p><p dir="auto">B</p>`,
			expected: `<p dir="auto">A</p><p><br></p><p dir="auto">B</p>`,
		},
		{
			name:     "whitespace-only gap is preserved and separator added",
			input:    "<p>A</p>\n<p>B</p>",
			expected: "<p>A</p>\n<p><br></p><p>B</p>",
		},
		{
			name:     "caller-supplied bare br separator is left untouched",
			input:    "<p>A</p><br><p>B</p>",
			expected: "<p>A</p><br><p>B</p>",
		},
		{
			name:     "separator paragraph is left untouched (editor canonical)",
			input:    "<p>A</p><p><br></p><p>B</p>",
			expected: "<p>A</p><p><br></p><p>B</p>",
		},
		{
			// A <br> between paragraphs nested in a blockquote is inline content,
			// which the editor keeps — matching is not nesting-aware, so leaving
			// caller-supplied separators alone is what protects it.
			name:     "bare br inside a blockquote is left untouched",
			input:    "<blockquote><p>A</p><br><p>B</p></blockquote>",
			expected: "<blockquote><p>A</p><br><p>B</p></blockquote>",
		},
		{
			// Contiguous paragraphs nested in a blockquote get the same separator
			// deliberately: lexxy quotes hold <p> children, and an empty paragraph
			// is exactly what the editor itself authors for a blank line inside a
			// quote, so it round-trips verbatim (verified against lexical 0.44
			// import/export). A bare <br> at that position also survives but is a
			// shape the editor never authors, and inside <li> it balloons to
			// <br><br><br> on first edit while the empty paragraph normalizes away.
			name:     "contiguous paragraphs inside a blockquote get a separator",
			input:    "<blockquote><p>A</p><p>B</p></blockquote>",
			expected: "<blockquote><p>A</p><p><br></p><p>B</p></blockquote>",
		},
		{
			name:     "empty paragraph separator is left untouched",
			input:    "<p>A</p><p></p><p>B</p>",
			expected: "<p>A</p><p></p><p>B</p>",
		},
		{
			name:     "nbsp entity separator paragraph is left untouched",
			input:    "<p>A</p><p>&nbsp;</p><p>B</p>",
			expected: "<p>A</p><p>&nbsp;</p><p>B</p>",
		},
		{
			name:     "numeric nbsp separator paragraph is left untouched",
			input:    "<p>A</p><p>&#160;</p><p>B</p>",
			expected: "<p>A</p><p>&#160;</p><p>B</p>",
		},
		{
			name:     "hex nbsp separator paragraph is left untouched",
			input:    "<p>A</p><p>&#xa0;</p><p>B</p>",
			expected: "<p>A</p><p>&#xa0;</p><p>B</p>",
		},
		{
			name:     "single paragraph is unchanged",
			input:    "<p>Only one</p>",
			expected: "<p>Only one</p>",
		},
		{
			name:     "heading between paragraphs is left alone",
			input:    "<p>A</p><h3>H</h3><p>B</p>",
			expected: "<p>A</p><h3>H</h3><p>B</p>",
		},
		{
			name:     "list between paragraphs is left alone",
			input:    "<p>A</p><ul><li>x</li></ul><p>B</p>",
			expected: "<p>A</p><ul><li>x</li></ul><p>B</p>",
		},
		{
			name:     "non-paragraph HTML is unchanged",
			input:    "<div><strong>Hi</strong></div>",
			expected: "<div><strong>Hi</strong></div>",
		},
		{
			name:     "paragraph with inline br is still non-empty and separated",
			input:    "<p>A<br>C</p><p>B</p>",
			expected: "<p>A<br>C</p><p><br></p><p>B</p>",
		},
		{
			name:     "leading empty paragraph is left alone",
			input:    "<p></p><p>A</p>",
			expected: "<p></p><p>A</p>",
		},
		{
			name:     "mix of separated and contiguous only fills the gap that lacks a separator",
			input:    "<p>A</p><p>B</p><br><p>C</p>",
			expected: "<p>A</p><p><br></p><p>B</p><br><p>C</p>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// Running the separator insertion on its own output must be a no-op.
func TestMarkdownToHTMLParagraphSeparatorsIdempotent(t *testing.T) {
	inputs := []string{
		"<p>Line 1</p><p>Line 2</p>",
		"<p>A</p><p>B</p><p>C</p>",
		`<p dir="auto">A</p><p dir="auto">B</p>`,
		"<p>A</p>\n<p>B</p>",
		"<p>A</p><p><br></p><p>B</p>",
		"<p>A</p><br><p>B</p>",
		"<p>A</p><h3>H</h3><p>B</p>",
	}

	for _, in := range inputs {
		t.Run(in, func(t *testing.T) {
			once := MarkdownToHTML(in)
			twice := MarkdownToHTML(once)
			if once != twice {
				t.Errorf("not idempotent for %q\nonce:  %q\ntwice: %q", in, once, twice)
			}
		})
	}
}

// A blank-line Markdown paragraph break and the equivalent contiguous-<p> HTML
// must converge on the same separated shape.
func TestMarkdownToHTMLParagraphSeparatorsMatchMarkdownPath(t *testing.T) {
	fromMarkdown := MarkdownToHTML("Line 1\n\nLine 2")
	fromHTML := MarkdownToHTML("<p>Line 1</p><p>Line 2</p>")

	if fromMarkdown != "<p>Line 1</p>\n<p><br></p>\n<p>Line 2</p>" {
		t.Errorf("markdown path = %q", fromMarkdown)
	}
	if fromHTML != "<p>Line 1</p><p><br></p><p>Line 2</p>" {
		t.Errorf("HTML path = %q, want %q", fromHTML, "<p>Line 1</p><p><br></p><p>Line 2</p>")
	}
}

// Basecamp's editor discards a bare top-level <br> the first time the content is
// edited, collapsing the spacing. No blank line between blocks may rely on one.
func TestMarkdownToHTMLEmitsNoBareTopLevelBreaks(t *testing.T) {
	markdown := "Para one.\n\nPara two.\n\n## Heading\n\n- a\n- b\n\n> A quote\n\n```\ncode\n```\n\n---\n\n| a | b |\n|---|---|\n\nClosing."

	html := MarkdownToHTML(markdown)

	for _, block := range []string{"<p>", "<h2>", "<ul>", "<blockquote>", "<pre>", "<hr>", "<table>"} {
		if strings.Contains(html, "<br>\n"+block) {
			t.Errorf("bare <br> separator before %s in %q", block, html)
		}
	}
	if want := strings.Count(markdown, "\n\n"); strings.Count(html, paragraphSeparator) != want {
		t.Errorf("got %d separator paragraphs, want %d in %q", strings.Count(html, paragraphSeparator), want, html)
	}
}

// Goldmark's table extension builds the Table node in a paragraph transformer
// that replaces the source paragraph without carrying its blank-previous-lines
// flag over, so without recovery a blank-line-separated table is the one block
// kind that loses its leading separator. The blank line is recovered from the
// source; a table that interrupts a paragraph mid-flight stays attached.
func TestMarkdownToHTMLTableSeparators(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "blank-line-separated table gets a separator before and after",
			input:    "Intro.\n\n| a |\n|---|\n\nAfter.",
			expected: "<p>Intro.</p>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n<p><br></p>\n<p>After.</p>",
		},
		{
			name:     "table interrupting a paragraph stays attached",
			input:    "Intro.\n| a |\n|---|",
			expected: "<p>Intro.</p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>",
		},
		{
			name:     "blank line before an interrupted paragraph separates the paragraph, not the table",
			input:    "X.\n\nIntro.\n| a |\n|---|",
			expected: "<p>X.</p>\n<p><br></p>\n<p>Intro.</p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>",
		},
		{
			name:     "consecutive blank-line-separated tables are separated",
			input:    "| a |\n|---|\n\n| b |\n|---|",
			expected: "<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>b</th>\n</tr>\n</thead>\n</table>",
		},
		{
			name:     "table after a heading gets a separator",
			input:    "## H\n\n| a |\n|---|",
			expected: "<h2>H</h2>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>",
		},
		{
			name:     "table as first block gets no separator",
			input:    "| a |\n|---|\n\nAfter.",
			expected: "<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>\n<p><br></p>\n<p>After.</p>",
		},
		{
			name:     "CRLF blank line before a table is recognized",
			input:    "Intro.\r\n\r\n| a |\r\n|---|",
			expected: "<p>Intro.</p>\n<p><br></p>\n<table>\n<thead>\n<tr>\n<th>a</th>\n</tr>\n</thead>\n</table>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := MarkdownToHTML(tt.input)
			if result != tt.expected {
				t.Errorf("MarkdownToHTML(%q)\ngot:  %q\nwant: %q", tt.input, result, tt.expected)
			}
		})
	}
}

// TestResolveMentions_MarkdownLinkInHTMLBlock covers the regression from the
// "broken @mention rendering" report: a [@Name](mention:SGID) link authored
// inside an HTML block is passed through verbatim by MarkdownToHTML (never
// becoming an anchor), and must be converted to a single clean mention chip
// rather than being mangled by the fuzzy @Name matcher.
func TestResolveMentions_MarkdownLinkInHTMLBlock(t *testing.T) {
	lookup := func(name string) (sgid, displayName string, err error) {
		// "Jorge" resolves — this is what the fuzzy pass would latch onto if the
		// literal link were not handled first, producing the reported garbage.
		if name == "Jorge" || name == "Jorge Manrubia" {
			return "sgid-jorge", "Jorge Manrubia", nil
		}
		return "", "", fmt.Errorf("%w: not found: %s", ErrMentionSkip, name)
	}
	lookupByID := func(id string) (sgid, canonicalName string, err error) {
		if id == "42" {
			return "sgid-jorge", "Jorge Manrubia", nil
		}
		return "", "", fmt.Errorf("not found: %s", id)
	}

	sgid := "BAh7CEkiCG9pZA__c122645233a25510b54af45164e6002c0f99e870"
	mentionChip := MentionToHTML(sgid, "Jorge Manrubia")

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "mention scheme inside div block",
			input:    `<div dir="auto">Ready for your review. [@Jorge Manrubia](mention:` + sgid + `)</div>`,
			expected: `<div dir="auto">Ready for your review. ` + mentionChip + `</div>`,
		},
		{
			name:     "person scheme inside div block",
			input:    `<div dir="auto">cc [@Jorge Manrubia](person:42)</div>`,
			expected: `<div dir="auto">cc ` + MentionToHTML("sgid-jorge", "Jorge Manrubia") + `</div>`,
		},
		{
			name:     "literal link inside code is documentation, left untouched",
			input:    `<p>Use <code>[@Name](mention:SGID)</code> for mentions</p>`,
			expected: `<p>Use <code>[@Name](mention:SGID)</code> for mentions</p>`,
		},
		{
			name:     "literal link inside pre is documentation, left untouched",
			input:    `<pre>[@Name](mention:SGID)</pre>`,
			expected: `<pre>[@Name](mention:SGID)</pre>`,
		},
		{
			name:     "literal link inside attachment is left untouched",
			input:    `<bc-attachment sgid="existing">[@Name](mention:SGID)</bc-attachment>`,
			expected: `<bc-attachment sgid="existing">[@Name](mention:SGID)</bc-attachment>`,
		},
		{
			name:     "literal link inside quoted attribute is left untouched",
			input:    `<div data-example="> [@Name](mention:SGID)">body</div>`,
			expected: `<div data-example="> [@Name](mention:SGID)">body</div>`,
		},
		{
			name:     "literal link after quoted less-than resolves",
			input:    `<div data-example="<sample">body</div>[@Jorge](person:42)`,
			expected: `<div data-example="<sample">body</div>` + MentionToHTML("sgid-jorge", "Jorge Manrubia"),
		},
		{
			name:     "entity-bearing display name is not double encoded",
			input:    `<div>[@AT&amp;T](mention:` + sgid + `)</div>`,
			expected: `<div>` + MentionToHTML(sgid, "AT&T") + `</div>`,
		},
		{
			name:  "multiple literal links resolve from right to left",
			input: `<div>[@Jorge Manrubia](mention:` + sgid + `) [@Jorge](person:42)</div>`,
			expected: `<div>` + mentionChip + ` ` +
				MentionToHTML("sgid-jorge", "Jorge Manrubia") + `</div>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, lookup, nil, lookupByID)
			if err != nil {
				t.Fatalf("ResolveMentions() error = %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
			// No half-formed chip: the raw markdown-link residue must be gone.
			if tt.expected != tt.input &&
				(strings.Contains(result.HTML, "](mention:") || strings.Contains(result.HTML, "](person:")) {
				t.Errorf("residual markdown mention link left in output: %q", result.HTML)
			}
		})
	}
}

func TestResolveMentions_MarkdownLinkDoesNotCrossHTML(t *testing.T) {
	input := `<div>[@Jorge <strong>Manrubia</strong>](mention:SGID)</div>`
	result, err := ResolveMentions(input, nil, nil, nil)
	if err != nil {
		t.Fatalf("ResolveMentions() error = %v", err)
	}
	if result.HTML != input {
		t.Errorf("ResolveMentions() = %q, want unchanged input", result.HTML)
	}
}

func TestResolveMentions_MarkdownPersonLinkErrors(t *testing.T) {
	input := `<div>[@Jane](person:42)</div>`

	t.Run("nil lookup", func(t *testing.T) {
		_, err := ResolveMentions(input, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "requires a person lookup function") {
			t.Fatalf("ResolveMentions() error = %v", err)
		}
	})

	t.Run("lookup error", func(t *testing.T) {
		lookupByID := func(id string) (string, string, error) {
			return "", "", fmt.Errorf("not pingable: %s", id)
		}
		_, err := ResolveMentions(input, nil, nil, lookupByID)
		if err == nil || !strings.Contains(err.Error(), "failed to resolve person:42") {
			t.Fatalf("ResolveMentions() error = %v", err)
		}
	})
}

// TestMentionInHTMLBlock_FullPipeline exercises the exact production sequence
// (MarkdownToHTML then ResolveMentions) against the reported card payload and
// asserts the output carries exactly one mention chip and no literal residue.
func TestMentionInHTMLBlock_FullPipeline(t *testing.T) {
	lookup := func(name string) (sgid, displayName string, err error) {
		if name == "Jorge" || name == "Jorge Manrubia" {
			return "sgid-jorge", "Jorge Manrubia", nil
		}
		return "", "", fmt.Errorf("%w: not found: %s", ErrMentionSkip, name)
	}

	sgid := "BAh7CEkiCG9pZA__c122645233a25510b54af45164e6002c0f99e870"
	input := `<div dir="auto">Ready for your review. [@Jorge Manrubia](mention:` + sgid + `)</div>`

	html := MarkdownToHTML(input)
	res, err := ResolveMentions(html, lookup, nil, nil)
	if err != nil {
		t.Fatalf("pipeline error = %v", err)
	}

	if n := strings.Count(res.HTML, "<bc-attachment"); n != 1 {
		t.Errorf("want exactly 1 mention chip, got %d: %q", n, res.HTML)
	}
	if strings.Contains(res.HTML, "Manrubia](mention:") {
		t.Errorf("literal mention-link residue survived: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, `sgid="`+sgid+`"`) {
		t.Errorf("chip does not carry the supplied SGID: %q", res.HTML)
	}
}

func TestPlainToHTML(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty", "", ""},
		{"plain text", "hello world", "<p>hello world</p>"},
		{"escapes HTML special chars", "<strong>x</strong> & y", "<p>&lt;strong&gt;x&lt;/strong&gt; &amp; y</p>"},
		{"keeps a single line break inside the paragraph", "line1\nline2", "<p>line1<br>line2</p>"},
		{"collapses CRLF to a single break", "line1\r\nline2", "<p>line1<br>line2</p>"},
		{"normalizes bare CR", "line1\rline2", "<p>line1<br>line2</p>"},
		{"blank line becomes an empty paragraph", "a\n\nb", "<p>a</p><p><br></p><p>b</p>"},
		{"each blank line becomes its own empty paragraph", "a\n\n\nb", "<p>a</p><p><br></p><p><br></p><p>b</p>"},
		{"mixes single breaks and blank lines", "a\nb\n\nc", "<p>a<br>b</p><p><br></p><p>c</p>"},
		{"whitespace-only line counts as blank", "a\n \t \nb", "<p>a</p><p><br></p><p>b</p>"},
		{"drops trailing blank lines", "a\n", "<p>a</p>"},
		{"drops leading blank lines", "\n\na", "<p>a</p>"},
		{"only blank lines", "\n \n", ""},
		{"leaves @mentions literal", "ping @Jane.Smith now", "<p>ping @Jane.Smith now</p>"},
		{"escapes then breaks multiline markup", "<b>a</b>\n<i>b</i>", "<p>&lt;b&gt;a&lt;/b&gt;<br>&lt;i&gt;b&lt;/i&gt;</p>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PlainToHTML(tt.input)
			if got != tt.want {
				t.Errorf("PlainToHTML(%q) = %q, want %q", tt.input, got, tt.want)
			}
			// The editor keeps a <br> only between two text runs inside a block;
			// a doubled <br> or one at the root is dropped on the first edit.
			if strings.Contains(got, "<br><br>") || strings.Contains(got, "</p><br>") || strings.HasPrefix(got, "<br>") {
				t.Errorf("PlainToHTML(%q) = %q emits a <br> the editor would drop", tt.input, got)
			}
		})
	}
}

func TestPlainToHTMLRoundTripsThroughHTMLToMarkdown(t *testing.T) {
	for _, text := range []string{"a", "a\nb", "a\n\nb", "a\nb\n\nc\n\nd\ne"} {
		if got := HTMLToMarkdown(PlainToHTML(text)); got != text {
			t.Errorf("HTMLToMarkdown(PlainToHTML(%q)) = %q", text, got)
		}
	}
}

func TestIsHTMLDocument(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"a paragraph", "<p>Build is green</p>", true},
		{"paragraphs and a list", "<p>Status:</p><ul><li>one</li><li>two</li></ul><p>Done.</p>", true},
		{"surrounding whitespace and newlines", "\n  <p>Hi</p>\n<ul>\n<li>a</li>\n</ul>\n", true},
		{"attributes", `<p dir="auto">Hi</p>`, true},
		{"upper case", "<P>Hi</P>", true},
		{"a heading", "<h2>Release</h2>", true},
		{"a div", "<div>Hi</div>", true},
		{"a blockquote", "<blockquote>quoted</blockquote>", true},
		{"preformatted", "<pre>go test ./...</pre>", true},
		{"a figure", "<figure><table><tr><td>Ready</td></tr></table></figure>", true},
		{"a quoted > in an attribute", `<p title="a > b">Ready</p>`, true},
		{"ending in a mention", `<p>Hello</p><bc-attachment sgid="x" content-type="application/vnd.basecamp.mention">@Jane</bc-attachment>`, true},
		{"indented", "    <p>Hi</p>", true},
		{"tags meant literally", "<p> starts a paragraph; close it with </p>", true},

		{"empty", "", false},
		{"plain text", "Build is green", false},
		{"prose naming a tag", "use <br> for a line break", false},
		{"prose opening with a tag", "<p> starts a paragraph", false},
		{"prose closing with a tag", "a paragraph ends with </p>", false},
		{"inline markup only", "<strong>Done</strong>", false},
		{"inline markup leading prose", "<b>Note:</b> the build is green", false},
		{"a line break between words", "Hello<br>world", false},
		{"markup in a code span", "`<p>Hi</p>`", false},
		{"markup in a fenced block", "```html\n<p>Hi</p>\n```", false},
		{"escaped tag", `\<p>Hi</p>`, false},
		{"unclosed paragraph", "<p>Hi", false},
		{"trailing prose", "<p>Hi</p> and more", false},
		{"leading prose", "Hi <p>there</p>", false},
		{"a longer tag name", "<press>Hi</press>", false},
		{"a tag that is not rich text", "<script>alert(1)</script>", false},
		{"a generic type", "Vec<String>", false},
		{"an angle-bracket placeholder", "<message>", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsHTMLDocument(tt.input); got != tt.want {
				t.Errorf("IsHTMLDocument(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveMentions_FullNameWithSpaces(t *testing.T) {
	// The first-name lookup finds a different person than each full name does,
	// so a result shows which lookup answered.
	lookup := func(name string) (string, string, error) {
		return "sgid-first", name + " Fuzzy", nil
	}
	people := map[string]string{
		"Jimmy McGill":                       "sgid-jimmy",
		"Ann Lee":                            "sgid-ann",
		"Ann Lee Wong":                       "sgid-wong",
		"Ann Lee\u2011Wong":                  "sgid-lee-wong",
		"Conan O":                            "sgid-conan-o",
		"Conan O’Brien":                      "sgid-conan",
		"Mary-Kate O":                        "sgid-mary-o",
		"Mary-Kate O'Hara":                   "sgid-mary",
		"Maria del Carmen Garcia":            "sgid-garcia",
		"Maria del Carmen Garcia de la Cruz": "sgid-cruz",
		"Cal Ripken Jr.":                     "sgid-cal",
		"J. Smith":                           "sgid-j",
		"José García":                        "sgid-jose",
	}
	fullName := func(_ string, candidates []string) (int, string, string, error) {
		for i, c := range candidates {
			if c == "Sam Hill" {
				return i, "", "", fmt.Errorf("two of them: %w", ErrMentionSkip)
			}
			if sgid, ok := people[c]; ok {
				return i, sgid, c, nil
			}
		}
		return -1, "", "", nil
	}
	jimmy := MentionToHTML("sgid-jimmy", "Jimmy McGill")
	fuzzy := MentionToHTML("sgid-first", "Jimmy Fuzzy")

	tests := []struct {
		name, input, expected string
		unresolved            []string
	}{
		{name: "whole name consumed", input: `<p>Hey @Jimmy McGill, testing</p>`, expected: `<p>Hey ` + jimmy + `, testing</p>`},
		{name: "text after the name kept", input: `<p>@Jimmy McGill please look</p>`, expected: `<p>` + jimmy + ` please look</p>`},
		{name: "end of sentence", input: `<p>Ask @Jimmy McGill. Thanks</p>`, expected: `<p>Ask ` + jimmy + `. Thanks</p>`},
		{name: "possessive", input: `<p>@Jimmy McGill's card</p>`, expected: `<p>` + jimmy + `'s card</p>`},
		{name: "hard-wrapped", input: "<p>Hey @Jimmy\nMcGill, hi</p>", expected: `<p>Hey ` + jimmy + `, hi</p>`},
		{name: "non-breaking space", input: `<p>@Jimmy&nbsp;McGill hi</p>`, expected: `<p>` + jimmy + ` hi</p>`},
		{name: "two in one line", input: `<p>@Jimmy McGill and @Ann Lee</p>`, expected: `<p>` + jimmy + ` and ` + MentionToHTML("sgid-ann", "Ann Lee") + `</p>`},
		{name: "longest name wins", input: `<p>@Ann Lee Wong hi</p>`, expected: `<p>` + MentionToHTML("sgid-wong", "Ann Lee Wong") + ` hi</p>`},
		{name: "a long name is not cut short", input: `<p>@Maria del Carmen Garcia de la Cruz hi</p>`, expected: `<p>` + MentionToHTML("sgid-cruz", "Maria del Carmen Garcia de la Cruz") + ` hi</p>`},
		{name: "hyphen and escaped apostrophe", input: `<p>@Mary-Kate O&#39;Hara hi</p>`, expected: `<p>` + MentionToHTML("sgid-mary", "Mary-Kate O'Hara") + ` hi</p>`},
		{name: "a non-breaking hyphen does not end the name", input: "<p>@Ann Lee\u2011Wong hi</p>", expected: `<p>` + MentionToHTML("sgid-lee-wong", "Ann Lee\u2011Wong") + ` hi</p>`},
		{name: "apostrophe as a named reference", input: `<p>@Conan O&rsquo;Brien hi</p>`, expected: `<p>` + MentionToHTML("sgid-conan", "Conan O’Brien") + ` hi</p>`},
		{name: "apostrophe as a hex reference", input: `<p>@Mary-Kate O&#x27;Hara hi</p>`, expected: `<p>` + MentionToHTML("sgid-mary", "Mary-Kate O'Hara") + ` hi</p>`},
		{name: "wrapped inside a list", input: MarkdownToHTML("- @Ann Lee\n  Wong hi"), expected: strings.Replace(MarkdownToHTML("- MENTION hi"), "MENTION", MentionToHTML("sgid-wong", "Ann Lee Wong"), 1)},
		{name: "wrapped inside a quote", input: MarkdownToHTML("> @Ann Lee\n> Wong hi"), expected: strings.Replace(MarkdownToHTML("> MENTION hi"), "MENTION", MentionToHTML("sgid-wong", "Ann Lee Wong"), 1)},
		{name: "blank line ends the name", input: "<p>@Ann Lee\n\nWong</p>", expected: `<p>` + MentionToHTML("sgid-ann", "Ann Lee") + "\n\nWong</p>"},
		{name: "suffix with a period", input: `<p>@Cal Ripken Jr. hi</p>`, expected: `<p>` + MentionToHTML("sgid-cal", "Cal Ripken Jr.") + ` hi</p>`},
		{name: "initial", input: `<p>@J. Smith hi</p>`, expected: `<p>` + MentionToHTML("sgid-j", "J. Smith") + ` hi</p>`},
		{name: "accents", input: `<p>@José García hi</p>`, expected: `<p>` + MentionToHTML("sgid-jose", "José García") + ` hi</p>`},
		{name: "first name alone still fuzzy", input: `<p>@Jimmy please look</p>`, expected: `<p>` + fuzzy + ` please look</p>`},
		{name: "longer last name is not the name", input: `<p>@Jimmy McGillicuddy</p>`, expected: `<p>` + fuzzy + ` McGillicuddy</p>`},
		{name: "name does not cross a tag", input: `<p>@Jimmy</p><p>McGill</p>`, expected: `<p>` + fuzzy + `</p><p>McGill</p>`},
		{name: "code left alone", input: `<code>@Jimmy McGill</code>`, expected: `<code>@Jimmy McGill</code>`},
		{name: "hyphenated first name alone still fuzzy", input: `<p>@Mary-Kate hi</p>`, expected: `<p>` + MentionToHTML("sgid-first", "Mary-Kate Fuzzy") + ` hi</p>`},
		{name: "shared full name left as text", input: `<p>@Sam Hill hi</p>`, expected: `<p>@Sam Hill hi</p>`, unresolved: []string{"@Sam Hill"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ResolveMentions(tt.input, lookup, fullName, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.HTML != tt.expected {
				t.Errorf("ResolveMentions() =\n  %q\nwant:\n  %q", result.HTML, tt.expected)
			}
			if !slices.Equal(result.Unresolved, tt.unresolved) {
				t.Errorf("Unresolved = %q, want %q", result.Unresolved, tt.unresolved)
			}
		})
	}
}

func TestHTMLToMarkdownShowsAnEmbedsAddress(t *testing.T) {
	for name, tc := range map[string]struct{ html, want string }{
		"player":             {`<figure class="attachment" data-embed-url="https://vimeo.com/1"><iframe src="https://player.vimeo.com/video/1"></iframe></figure>`, "https://vimeo.com/1"},
		"picture, caption":   {`<figure data-embed-url="https://flic.kr/p/1"><img src="https://live.staticflickr.com/1.jpg" alt="x"><figcaption>A <b>cat</b></figcaption></figure>`, "https://flic.kr/p/1\nA cat"},
		"two of them":        {`<figure data-embed-url="https://vimeo.com/1"></figure><figure data-embed-url="https://vimeo.com/2"></figure>`, "https://vimeo.com/1\n\nhttps://vimeo.com/2"},
		"in a list":          {`<ul><li>see <figure data-embed-url="https://vimeo.com/1"><iframe></iframe></figure></li></ul>`, "- see\n  https://vimeo.com/1"},
		"a figure, no embed": {`<figure><img src="https://example.com/a.png" alt="a"></figure>`, "![a](https://example.com/a.png)"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := HTMLToMarkdown(tc.html); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
