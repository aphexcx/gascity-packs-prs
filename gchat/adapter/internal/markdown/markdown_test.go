package markdown

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestToChat(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"bold stars", "**bold**", "*bold*"},
		{"bold underscores", "__bold__", "*bold*"},
		{"italic stars", "*italic*", "_italic_"},
		{"italic underscores", "_italic_", "_italic_"},
		{"strikethrough", "~~gone~~", "~gone~"},
		{"inline code", "`**bold** _italic_ ~~gone~~ [x](url)`", "`**bold** _italic_ ~~gone~~ [x](url)`"},
		{"backslash before code closer", "`**a**\\` **b**", "`**a**\\` *b*"},
		{"multiline code", "`a\n**b**`", "`a\n**b**`"},
		{"multiline code search resets after paragraph", "a \\``\n\nb `x\n**y**` **z**", "a \\``\n\nb `x\n**y**` *z*"},
		{"multiline code search resets after fence", "a \\``\n```\nfence\n```\nb `x\n**y**` **z**", "a \\``\n```\nfence\n```\nb `x\n**y**` *z*"},
		{"multiline code block syntax", "before ``a `\n# **title**\n- item\n```\nend`` **after**\n# Next", "before ``a `\n*title*\n* item\n```\nend`` **after**\n# Next"},
		{"unclosed code before heading", "`open\n# Title", "`open\n*Title*"},
		{"code span containing backtick", "``a ` **b**`` and **c**", "``a ` **b**`` and *c*"},
		{"fenced code", "```go\n**b**\n- x\n# title\n[x](url)\n```\n**after**", "```go\n**b**\n- x\n# title\n[x](url)\n```\n*after*"},
		{"dash bullet", "- one\n  - two\n", "* one\n  * two\n"},
		{"empty dash bullet", "- one\n- \n- three", "* one\n* \n* three"},
		{"star bullet", "* one\n* **two**", "* one\n* *two*"},
		{"spaced thematic break", "- - -\n* * *", "- - -\n* * *"},
		{"two markers are not a thematic break", "- -", "* -"},
		{"link", "[text](https://example.com)", "text: https://example.com"},
		{"link destination surrounding spaces", "[text]( https://example.com )", "text: https://example.com"},
		{"link destination leading space", "[text]( https://example.com)", "text: https://example.com"},
		{"link destination leading tabs and title", "[text](\t \thttps://example.com \"title\")", "text: https://example.com"},
		{"angle link destination leading whitespace", "[text]( \t<u v> \"title\")", "text: u%20v"},
		{"link destination pipe", "[t](https://example.com/a|b)", "t: https://example.com/a|b"},
		{"link destination angle", "[t](https://example.com/a>b)", "t: https://example.com/a%3Eb"},
		{"link title", "[t](url \"title\")", "t: url"},

		{"invalid plain link title", "[a](u xandy) **b**", "[a](u xandy) *b*"},
		{"invalid link preserves label and destination", "[**a**](u **x**) **b**", "[**a**](u **x**) *b*"},
		{"invalid angle link title", "[**a**](<u v> nope) **b**", "[**a**](<u v> nope) *b*"},
		{"empty link destination", "[**text**]() **b**", "[**text**]() *b*"},
		{"blank link destination", "[**text**]( \t ) **b**", "[**text**]( \t ) *b*"},
		{"empty angle destination", "[**text**](<> \"title\") **b**", "[**text**](<> \"title\") *b*"},
		{"newline inside destination code", "[**x**](`0\n0`) **b**", "[**x**](`0\n0`) *b*"},
		{"newline inside angle destination code", "[**x**](<`0\n0`>) **b**", "[**x**](<`0\n0`>) *b*"},
		{"newline inside title code", "[**x**](u \"`0\n0`\") **b**", "[**x**](u \"`0\n0`\") *b*"},
		{"single quoted link title", "[t](u 'title')", "t: u"},
		{"parenthesized link title", "[t](u (title))", "t: u"},
		{"escaped quote in link title", `[t](u "a\"b")`, "t: u"},
		{"unclosed link title", `[**t**](u "title) **b**`, `[**t**](u "title) *b*`},
		{"extra text after link title", `[**t**](u "title" extra) **b**`, `[**t**](u "title" extra) *b*`},
		{"multiple link titles", `[**t**](u "first" "second") **b**`, `[**t**](u "first" "second") *b*`},
		// Angle-delimited destinations preserve spaces, without percent-encoding.
		{"angle link destination", "[t](<u v>)", "t: u%20v"},
		{"angle link destination with title", "[t](<u v> \"title\")", "t: u%20v"},
		{"angle link destination with pipe", "[t](<a|b>)", "t: a|b"},
		{"angle link destination trailing text", "[t](<a>b>)", "[t](<a>b>)"},
		{"angle link destination open angle", "[t](<a<b>)", "t: a%3Cb"},
		{"plain link destination open angle", "[t](a<b)", "t: a%3Cb"},
		{"unclosed angle destination", "[t](<u v)", "[t](<u v)"},
		{"unclosed angle destination title", "[t](<u \"title\")", "t: %3Cu"},
		{"unclosed angle destination escaped space", `[t](<u\ v "title")`, `t: %3Cu\%20v`},
		{"angle destination escaped closer", `[t](<a\>b>)`, `t: a\%3Eb`},
		{"link escaped space", "[t](url\\ path \"title\")", "t: url\\%20path"},
		{"balanced link URL", "[text](https://example.com/a_(b))", "text: https://example.com/a_(b)"},
		{"escaped link parentheses", `[text](a\(b\)) **after**`, `text: a\(b\) *after*`},
		{"escaped link backslash", `[text](a\\) **after**`, `text: a\\ *after*`},
		{"unclosed nested destination", "[text](a(b) **after**", "[text](a(b) *after*"},
		{"format link label", "[**text**](https://example.com)", "*text*: https://example.com"},
		{"link label closing angle", "[a>b](u)", "a>b: u"},
		{"formatted link label closing angle", "[**a>b**](u)", "*a>b*: u"},
		{"code link label closing angle", "[`Vec<u8>`](https://example.com)", "`Vec<u8>`: https://example.com"},
		{"breadcrumb link label", "[Settings > Billing](url)", "Settings > Billing: url"},
		{"link label closing angle between formatting", "**before** [**a>b**](u) **after**", "*before* *a>b*: u *after*"},
		{"literal brackets before link", "array[0] then [text](url)", "array[0] then text: url"},
		{"nested link label", "[a [nested] label](url)", "a [nested] label: url"},
		{"links inside label stay literal", "[outer [inner](v) **bold**](u)", "outer [inner](v) *bold*: u"},
		{"links inside emphasized label stay literal", "[*outer [inner](v)*](u)", "_outer [inner](v)_: u"},
		{"image inside label stays literal", "[![**B**](x)](u)", "![**B**](x): u"},
		{"nested destination inside label stays literal", "[t [x](a*b*c)](u)", "t [x](a*b*c): u"},
		{"image unchanged", "![**alt**](image.png) and **text**", "![**alt**](image.png) and *text*"},
		{"escaped image marker becomes link", `\![a](u)`, `\!a: u`},
		{"escaped image marker formats label", `\![**a**](u)`, `\!*a*: u`},
		{"escaped backslash before image", `\\![a](u)`, `\\![a](u)`},
		{"escaped backslash and image marker", `\\\![a](u)`, `\\\!a: u`},
		{"link with code bracket", "[`]` label](url)", "`]` label: url"},
		{"heading", "# Title\n## Subtitle\n###### Small\n", "*Title*\n*Subtitle*\n*Small*\n"},
		{"tabbed heading", "#\tTitle\n##\t**Subtitle** #\t", "*Title*\n*Subtitle*"},
		{"heading trailing space", "# Title  ", "*Title*"},
		{"heading closing hashes", "# Title #", "*Title*"},
		{"heading bold", "# **Bold** title", "*Bold title*"},
		{"heading empty", "# ", ""},
		{"heading only hashes", "# ###  \n", "\n"},
		{"heading underline bold", "## __Bold__ title", "*Bold title*"},
		{"heading bold italic", "# ***Bold italic*** title", "*_Bold italic_ title*"},
		{"heading code", "# `**code**` **title**", "*`**code**` title*"},
		{"heading literal hashes", "# Title#", "*Title#*"},
		{"heading escaped hash", "# Title \\#", "*Title \\#*"},
		{"nested emphasis", "**bold _italic_** and *soft*", "*bold _italic_* and _soft_"},
		{"emphasis after multiplication", "2*3 and *note*", "2*3 and _note_"},
		{"punctuation cannot close emphasis", "(2*3)*4", "(2*3)*4"},
		{"punctuation cannot open emphasis", "a*(*b", "a*(*b"},
		{"unicode punctuation cannot close emphasis", "（2*3）*4", "（2*3）*4"},
		{"unicode punctuation cannot open emphasis", "a*（*b", "a*（*b"},
		{"punctuation surrounds emphasis", "(*word*) and **bold**!", "(_word_) and *bold*!"},
		{"ascii symbols count as punctuation", "(2*3+$*4", "(2*3+$*4"},
		{"spaced marker does not reopen emphasis", "*5 * 3 is 15*", "_5 * 3 is 15_"},
		// The subset leaves an abandoned opener literal and pairs the later one.
		{"nearest emphasis opener", "*a *b* c*", "*a _b_ c*"},
		{"emphasis after bare URL", "https://x/a_b*c and *x*", "https://x/a_b*c and _x_"},
		{"code in emphasis", "**bold `*code*`**", "*bold `*code*`*"},
		{"emphasis around emphasized link label", "*see [*the*](u) now*", "_see _the_: u now_"},
		{"bold around bold link label", "**see [**the**](u) now**", "*see *the*: u now*"},
		{"emphasis skips destination markers", "*see [the](u*path) now*", "_see the: u*path now_"},
		{"emphasis skips malformed link markers", "*see [**a**](u *bad*) now*", "_see [**a**](u *bad*) now_"},
		{"plain text", "日本語 👋\n> quote\n+ item\n---\n", "日本語 👋\n> quote\n+ item\n---\n"},
		{"literal underscores", "snake_case_name and file__name__part", "snake_case_name and file__name__part"},
		{"escaped markers", "\\**literal\\** and \\[text](url)", "\\**literal\\** and \\[text](url)"},
		{"unmatched markers", "**open _open ~~open `open [open](url", "**open _open ~~open `open [open](url"},
		{"whitespace", "  plain  \r\n\tend\n\n", "  plain  \r\n\tend\n\n"},
		{"not headings", "#tag\n####### too many", "#tag\n####### too many"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToChat(tt.input); got != tt.want {
				t.Fatalf("ToChat(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// The adapter sends as the city's Workspace user, and Chat shows the
// <url|label> form as plain text in a message sent as a person; Chat's own
// linking then took "url|label" up to the next space as the address. So a link
// reads "label: address", or the bare address when the label is empty or is
// the address, and the address is always followed by whitespace or the end of
// its line: emphasis that would close right after it closes before it, and any
// other character after it gets one space first.
func TestToChatLinkReadsLabelAndAddress(t *testing.T) {
	const a = "https://example.com/a"
	tests := []struct {
		name, input, want string
		addresses         []string
	}{
		{"label and address", "[text](https://example.com/a?state=s1)", "text: https://example.com/a?state=s1", []string{"https://example.com/a?state=s1"}},
		{"label is the address", "[https://example.com](https://example.com)", "https://example.com", []string{"https://example.com"}},
		{"label is the address with a pipe", "[https://example.com/a|b](https://example.com/a|b)", "https://example.com/a|b", []string{"https://example.com/a|b"}},
		{"label is the address with a space", "[https://example.com/a b](<https://example.com/a b>)", "https://example.com/a%20b", []string{"https://example.com/a%20b"}},
		{"label is the address with a closing angle", "[https://example.com/a>b](https://example.com/a>b)", "https://example.com/a%3Eb", []string{"https://example.com/a%3Eb"}},
		{"empty label", "[](https://example.com/a)", a, []string{a}},
		{"blank label", "[ \t](https://example.com/a)", a, []string{a}},
		{"label with a trailing space", "[the page ](https://example.com/a)", "the page: " + a, []string{a}},
		{"inside a sentence", "Open [the page](https://example.com/a) and sign in.", "Open the page: " + a + " and sign in.", []string{a}},
		{"period after the link", "Sign in at [the page](https://example.com/a).", "Sign in at the page: " + a + " .", []string{a}},
		{"closing parenthesis after the link", "(see [the page](https://example.com/a))", "(see the page: " + a + " )", []string{a}},
		{"comma after the link", "[the page](https://example.com/a), then sign in", "the page: " + a + " , then sign in", []string{a}},
		{"two links on one line", "[one](https://example.com/1) or [two](https://example.com/2)", "one: https://example.com/1 or two: https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"two links side by side", "[one](https://example.com/1)[two](https://example.com/2)", "one: https://example.com/1 two: https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"two bare addresses side by side", "[https://example.com/1](https://example.com/1)[https://example.com/2](https://example.com/2)", "https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"links at line ends", "[one](https://example.com/1)\r\n[two](https://example.com/2)\nend", "one: https://example.com/1\r\ntwo: https://example.com/2\nend", []string{"https://example.com/1", "https://example.com/2"}},
		{"code after the link", "[one](https://example.com/a)`code`", "one: " + a + " `code`", []string{a}},
		{"emphasis after the link", "[one](https://example.com/a)**now**", "one: " + a + " *now*", []string{a}},
		{"text after a bare address", "[https://example.com/a](https://example.com/a)?", a + " ?", []string{a}},
		{"bold link", "**[the page](https://example.com/a)**", "*the page*: " + a, []string{a}},
		{"bold link then a period", "**[the page](https://example.com/a)**.", "*the page*: " + a + " .", []string{a}},
		{"italic sentence ending in a link", "*see [the page](https://example.com/a)*", "_see the page_: " + a, []string{a}},
		{"bold italic link", "***[the page](https://example.com/a)***", "*_the page_*: " + a, []string{a}},
		{"strike around a bold link", "~~**[old](https://example.com/a)**~~", "~*old*~: " + a, []string{a}},
		{"bold bare address", "**[https://example.com/a](https://example.com/a)**", a, []string{a}},
		{"bold sentence ending in a bare address", "**see [https://example.com/a](https://example.com/a)**", "*see* " + a, []string{a}},
		{"italic around a bold bare address", "_**[https://example.com/a](https://example.com/a)**_", a, []string{a}},
		{"heading ending in a link", "# Sign in at [the page](https://example.com/a)", "*Sign in at the page*: " + a, []string{a}},
		// A bare address right after another link's address joins it: the
		// closer goes before both.
		{"bold around a link then a bare address", "**[a](https://example.com/1) [](https://example.com/2)**", "*a*: https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"bold around a link then its own address", "**[a](https://example.com/1)[https://example.com/2](https://example.com/2)**", "*a*: https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"bold around two bare addresses", "**[](https://example.com/1) [](https://example.com/2)**", "https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"strike around a link then a bare address", "~~[a](https://example.com/1) [](https://example.com/2)~~", "~a~: https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"heading ending in a link then a bare address", "# See [guide](https://example.com/1) [](https://example.com/2)", "*See guide*: https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"bold around a link, a word and a bare address", "**[a](https://example.com/1) and [](https://example.com/2)**", "*a: https://example.com/1 and* https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		// A span that loses its markers can bring two addresses together.
		{"heading of an address then a struck bare address", "# [](https://example.com/1)~~[](https://example.com/2)~~", "https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"heading of a link then an italic bare address", "# [l](https://example.com/1)___[](https://example.com/2)___", "*l*: https://example.com/1 https://example.com/2", []string{"https://example.com/1", "https://example.com/2"}},
		{"label with a leading space that is the address", "[ https://example.com/a](https://example.com/a)", a, []string{a}},
		{"heading of a bare address", "# [https://example.com/a](https://example.com/a)", a, []string{a}},
		{"bullet with a link", "- [the page](https://example.com/a).", "* the page: " + a + " .", []string{a}},
		{"label keeps its emphasis", "[**the page**](https://example.com/a)", "*the page*: " + a, []string{a}},
		{"pipe written as is", "[t](https://example.com/a|b)", "t: https://example.com/a|b", []string{"https://example.com/a|b"}},
		{"closing angle stays encoded", "[t](https://example.com/a>b)", "t: https://example.com/a%3Eb", []string{"https://example.com/a%3Eb"}},
		{"space in an angle destination", "[t](<https://example.com/a b>)", "t: https://example.com/a%20b", []string{"https://example.com/a%20b"}},
		{"tab in an angle destination", "[t](<https://example.com/a\tb>)", "t: https://example.com/a%09b", []string{"https://example.com/a%09b"}},
		{"label holding a closing angle", "[Settings > Billing](https://example.com/b)", "Settings > Billing: https://example.com/b", []string{"https://example.com/b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ToChat(tt.input)
			if got != tt.want {
				t.Errorf("ToChat(%q) = %q, want %q", tt.input, got, tt.want)
			}
			if strings.Contains(got, "<http") {
				t.Errorf("ToChat(%q) = %q holds the <url|label> form", tt.input, got)
			}
			// A linker that ends an address only at whitespace takes exactly
			// the addresses the Markdown named.
			var linked []string
			for _, field := range strings.Fields(got) {
				if i := strings.Index(field, "https://"); i >= 0 {
					linked = append(linked, field[i:])
				}
			}
			if !reflect.DeepEqual(linked, tt.addresses) {
				t.Errorf("ToChat(%q) = %q: a linker would take %q, want %q", tt.input, got, linked, tt.addresses)
			}
		})
	}
}

// Chat markup has no numbered list, so "1. first" is plain text there; read
// as Markdown, the same line is a list item and its number leaves the text.
// A no-break space after the marker keeps every reader from making a list of
// it while the line reads the same.
func TestToChatOrderedListMarkers(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"numbered lines", "1. first\n2. second", "1. first\n2. second"},
		{"numbered lines after a paragraph", "Steps:\n1. first\n2. second\n", "Steps:\n1. first\n2. second\n"},
		{"parenthesis marker", "1) first", "1) first"},
		{"tab after the marker", "3.\tthird", "3. third"},
		{"two spaces after the marker", "1.  first", "1.  first"},
		{"nine digits", "123456789. x", "123456789. x"},
		{"ten digits are not a marker", "1234567890. x", "1234567890. x"},
		{"indented", "   1. sub", "   1. sub"},
		{"nested under a bullet", "- a\n    1. sub", "* a\n    1. sub"},
		{"emphasis in an item", "1. **first**", "1. *first*"},
		{"link in an item", "1. [the page](https://example.com/a)", "1. the page: https://example.com/a"},
		{"marker and a space", "1. ", "1. "},
		{"no space after the marker", "1.first", "1.first"},
		{"marker alone", "1.", "1."},
		{"number mid-line", "step 1. first", "step 1. first"},
		{"inside a fence", "```\n1. first\n```", "```\n1. first\n```"},
		// A quoted list line is outside this change.
		{"quoted", "> 1. first", "> 1. first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToChat(tt.input); got != tt.want {
				t.Fatalf("ToChat(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestToChatCodeSpanBlockBoundaries(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"fence after paragraph break", "Reply in a ``` block:\n\n```go\nfunc f() { return a**b }\n# not a heading\n```\n\n**Next** step", "Reply in a ``` block:\n\n```go\nfunc f() { return a**b }\n# not a heading\n```\n\n*Next* step"},
		{"fence containing code span", "Use `x\n```sh\necho `date`\n**not bold in code**\n- not a bullet\n```\n**Done**", "Use `x\n```sh\necho `date`\n**not bold in code**\n- not a bullet\n```\n*Done*"},
		{"paragraph break", "Run `ls\n\n**Note**: use `grep` here.", "Run `ls\n\n*Note*: use `grep` here."},
		{"fence containing closer", "before `open\n```go\nx` **inside**\n```\n**after**", "before `open\n```go\nx` **inside**\n```\n*after*"},
		{"heading interrupts span", "before `open\n# **Title** `\n**after**", "before `open\n*Title `*\n*after*"},
		{"heading cannot start multiline span", "# `open\n**after** `", "*`open*\n*after* `"},
		{"whitespace paragraph break", "before `open\r\n \t\r\n**after** `", "before `open\r\n \t\r\n*after* `"},
		{"tilde fence interrupts span", "before `open\n~~~text\n` **inside**\n~~~\n**after**", "before `open\n~~~text\n` **inside**\n~~~\n*after*"},
		{"same paragraph continuation", "first line\nbefore `open\n**inside**` **after**", "first line\nbefore `open\n**inside**` *after*"},
		{"blockquote interrupts span", "Use `x\n> **q** `\n**after**", "Use `x\n> *q* `\n*after*"},
		{"blockquote cannot start multiline span", "> `open\n**after** `", "> `open\n*after* `"},
		{"consecutive blockquote code span", "> `open\n> **after** `", "> `open\n> **after** `"},
		{"quote marker without optional space", ">`open\n>**inside** ` **after**", ">`open\n>**inside** ` *after*"},
		{"quote paragraph without optional space", ">`open\n>\n>**after** `", ">`open\n>\n>*after* `"},
		{"quote with three spaces indent", "   >`open\n >**inside** ` **after**", "   >`open\n >**inside** ` *after*"},
		{"four spaces are not a quote prefix", "   >`open\n    >**after** `", "   >`open\n    >*after* `"},

		{"blockquote paragraph break", "> Run `ls\n>\n> **Important**: use `grep` here.", "> Run `ls\n>\n> *Important*: use `grep` here."},
		{"blockquote list interrupts span", "> a `b\n> - item\n> **c** `", "> a `b\n> - item\n> *c* `"},
		{"blockquote heading interrupts span", "> a `b\n> # Head\n> **c** `", "> a `b\n> # Head\n> *c* `"},
		{"blockquote thematic break interrupts span", "> a `b\n> ---\n> **c** `", "> a `b\n> ---\n> *c* `"},
		{"blockquote whitespace paragraph break", "> a `b\n> \n> **c** `", "> a `b\n> \n> *c* `"},
		{"blockquote fence interrupts span", "> a `b\n> ~~~\n> **c** `", "> a `b\n> ~~~\n> *c* `"},
		{"nested blockquote code span", "> > `open\n> > **after** `", "> > `open\n> > **after** `"},
		{"deeper blockquote interrupts span", "> `open\n> > **after** `", "> `open\n> > *after* `"},
		{"shallower blockquote interrupts span", "> > `open\n> **after** `", "> > `open\n> *after* `"},
		{"nested blockquote paragraph break", " >\t > `open\n   > >\t\n> > **after** `", " >\t > `open\n   > >\t\n> > *after* `"},
		{"quoted heading cannot start multiline span", "> # `open\n> **after** `", "> # `open\n> *after* `"},
		{"indented blockquote code span", " > `open\n   > **inside** `\n**after**", " > `open\n   > **inside** `\n*after*"},
		{"code search resets between paragraphs", "before \\``\n\n`**code**` **after**", "before \\``\n\n`**code**` *after*"},
		{"spaced equals keeps code span", "a `b\n = = = \n**c** `", "a `b\n = = = \n**c** `"},
		{"tabbed equals keeps code span", "a `b\n=\t=\n**c** `", "a `b\n=\t=\n**c** `"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToChat(tt.input); got != tt.want {
				t.Fatalf("ToChat(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
	for _, boundary := range []string{"-", "--", "---", "=", "==", "===", " == \t", "***", "___", " - - - ", " * * * ", " _ _ _ ", " > **quote**", "  > **quote**", "   > **quote**"} {
		t.Run("block boundary "+boundary, func(t *testing.T) {
			input := "a `b\n" + boundary + "\n**c** `"
			renderedBoundary := strings.ReplaceAll(boundary, "**quote**", "*quote*")
			want := "a `b\n" + renderedBoundary + "\n*c* `"
			if got := ToChat(input); got != want {
				t.Fatalf("ToChat(%q) = %q, want %q", input, got, want)
			}
		})
	}
	for _, marker := range []string{"- ", "* ", "+ ", "1. ", "1) "} {
		t.Run("list "+marker, func(t *testing.T) {
			input := "before `open\n" + marker + "**item** `\n**after**"
			wantMarker := marker
			switch marker {
			case "- ":
				wantMarker = "* "
			case "1. ", "1) ":
				// An ordered marker keeps its number; a no-break space
				// follows it (TestToChatOrderedListMarkers).
				wantMarker = marker[:2] + "\u00a0"
			}
			want := "before `open\n" + wantMarker + "*item* `\n*after*"
			if got := ToChat(input); got != want {
				t.Fatalf("ToChat(%q) = %q, want %q", input, got, want)
			}
		})
	}
	for _, line := range []string{"2. **inside**", "2) **inside**", "0. **inside**", "12. **inside**", "1.", "1) \t"} {
		t.Run("noninterrupting ordered marker "+line, func(t *testing.T) {
			input := "x `a\n" + line + "\n**inside**` **after**"
			want := "x `a\n" + line + "\n**inside**` *after*"
			if got := ToChat(input); got != want {
				t.Fatalf("ToChat(%q) = %q, want %q", input, got, want)
			}
		})
	}
}

func TestToChatUnclosedOpenersLinearTime(t *testing.T) {
	tests := []struct{ name, input, want string }{}
	for _, pattern := range []string{"*x ", "[x ", "(_x ", "**a *b ", "[x]("} {
		size := 70000
		if pattern == "[x](" {
			size = 140000 // Leave a clear margin above 500ms on the quadratic implementation.
		}
		input := strings.Repeat(pattern, (size+len(pattern)-1)/len(pattern))
		tests = append(tests, struct{ name, input, want string }{pattern, input, input})
	}
	flat := strings.Repeat("\\``", (64000+2)/3)
	multiline := strings.Repeat("\\``\n", 128000/4)
	var runs strings.Builder
	for n := 1; n <= 400; n++ {
		runs.WriteString(strings.Repeat("`", n))
		runs.WriteByte(' ')
	}
	tests = append(tests,
		struct{ name, input, want string }{"escaped backticks", flat, flat},
		struct{ name, input, want string }{
			"nested emphasis and escaped backticks",
			"***a ___b **c __d *e _f ~~g " + flat + " g~~ f_ e* d__ c** b___ a***",
			"*_a *_b *c *d _e _f ~g " + flat + " g~ f_ e_ d* c* b_* a_*",
		},
		struct{ name, input, want string }{"multiline escaped backticks", multiline, multiline},
	)
	// Only the 1 MB case exceeds the bound before indexing on fast machines;
	// the 128 KB case also checks the requested input size.
	for _, size := range []int{128000, 1000000} {
		distinct := runs.String() + strings.Repeat("x", size-runs.Len())
		tests = append(tests, struct{ name, input, want string }{
			fmt.Sprintf("nested emphasis and distinct backtick runs %d", size),
			"***a ___b **c __d *e _f ~~g " + distinct + " g~~ f_ e* d__ c** b___ a***",
			"*_a *_b *c *d _e _f ~g " + distinct + " g~ f_ e_ d* c* b_* a_*",
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			got := ToChat(tt.input)
			elapsed := time.Since(start)
			if got != tt.want {
				t.Fatal("conversion changed literal code or failed to format surrounding emphasis")
			}
			t.Logf("converted %d bytes in %s", len(tt.input), elapsed)
			if elapsed > 500*time.Millisecond {
				t.Errorf("conversion took %s; limit 500ms", elapsed)
			}
		})
	}
}

func TestToChatNestedLinksLinearTime(t *testing.T) {
	const depth = 14000 // 70,001 bytes of nested link syntax.
	input := strings.Repeat("[", depth) + "a" + strings.Repeat("](u)", depth)
	want := strings.Repeat("[", depth-1) + "a" + strings.Repeat("](u)", depth-1) + ": u"
	start := time.Now()
	got := ToChat(input)
	elapsed := time.Since(start)
	if got != want {
		t.Error("link label should retain nested links as literal text")
	}
	t.Logf("converted %d bytes in %s", len(input), elapsed)
	if elapsed > 500*time.Millisecond {
		t.Errorf("conversion took %s; limit 500ms", elapsed)
	}
}

func TestSplitParagraphs(t *testing.T) {
	// Exactly 70,000 bytes, with each paragraph fitting in one message.
	want := []string{strings.Repeat("a", 23000) + "\n\n", strings.Repeat("b", 23000) + "\n\n", strings.Repeat("c", 23996)}
	input := strings.Join(want, "")
	parts := Split(input, 32000)
	checkParts(t, parts, 32000)
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("paragraph boundaries lost; part lengths = %v", lengths(parts))
	}
}

func TestSplitLongParagraphAtSpace(t *testing.T) {
	input := strings.Repeat("a", 25000) + " " + strings.Repeat("b", 14999)
	want := []string{input[:25001], input[25001:]}
	parts := Split(input, 32000)
	checkParts(t, parts, 32000)
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("want last space boundary, got part lengths %v", lengths(parts))
	}
}

func TestSplitPlainTextRoundTrip(t *testing.T) {
	tests := []struct {
		name, text string
		limit      int
	}{
		{"no spaces", strings.Repeat("x", 40000), 32000},
		{"Japanese and emoji", strings.Repeat("日本語🙂🚀", 4000), 32000},
		{"small multibyte limit", "日🙂本🚀語", 4},
		{"whitespace", "\n\n a  b\n\n\n\t  c\n", 5},
		{"CRLF paragraphs", "one\r\n\r\ntwo\r\n\r\nthree", 12},
		{"exact limit", "1234567890", 10},
		{"fits", "one\n\ntwo", 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parts := Split(tt.text, tt.limit)
			checkParts(t, parts, tt.limit)
			if got := strings.Join(parts, ""); got != tt.text {
				t.Fatalf("round trip = %q, want %q", got, tt.text)
			}
			if len(tt.text) <= tt.limit && len(parts) != 1 {
				t.Fatalf("fitting text split into %d parts", len(parts))
			}
		})
	}
}

func TestSplitFencedCode(t *testing.T) {
	tests := []struct {
		name, opener, marker, body string
		limit                      int
	}{
		{"40000 bytes", "```go\n", "```", strings.Repeat("x", 39990), 32000},
		{"multibyte", "```日本語\n", "```", strings.Repeat("日本語🙂", 4000), 32000},
		{"many splits", "```text title\n", "```", strings.Repeat("abc def\n\n", 30), 40},
		{"no info string", "```\n", "```", strings.Repeat("x", 50), 20},
		{"longer fence", "````go\n", "````", "a\n```\n" + strings.Repeat("x", 60), 30},
		{"tilde fence", "~~~go\n", "~~~", strings.Repeat("x", 50), 20},
		{"indented fence", "  ```go\n", "  ```", strings.Repeat("x", 50), 32},
		{"exact fit", "```go\n", "```", "1234567890", 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := tt.opener + tt.body + "\n" + tt.marker
			parts := Split(input, tt.limit)
			checkParts(t, parts, tt.limit)
			var recovered strings.Builder
			for i, part := range parts {
				if !strings.HasPrefix(part, tt.opener) || !strings.HasSuffix(part, "\n"+tt.marker) {
					t.Fatalf("part %d missing original info string or closing fence", i)
				}
				if i > 0 {
					part = strings.TrimPrefix(part, tt.opener)
				}
				if i < len(parts)-1 {
					part = strings.TrimSuffix(part, "\n"+tt.marker)
				}
				recovered.WriteString(part)
			}
			if recovered.String() != input {
				t.Fatal("fence wrappers changed original bytes")
			}
			if len(input) <= tt.limit && len(parts) != 1 {
				t.Fatal("exactly fitting fence was split")
			}
		})
	}
}

func TestSplitParagraphBeforeCode(t *testing.T) {
	input := "intro\n\n```go\n1234567890\n```\n\nend"
	want := []string{"intro\n\n", "```go\n1234567890\n```\n\n", "end"}
	if parts := Split(input, 22); !reflect.DeepEqual(parts, want) {
		t.Fatalf("Split = %q, want %q", parts, want)
	}
}

func TestSplitBeforeOpeningFence(t *testing.T) {
	intro := strings.Repeat("i", 19) + "\n"
	input := intro + "```go\n" + strings.Repeat("x", 40) + "\n```"
	parts := Split(input, 30)
	checkParts(t, parts, 30)
	if parts[0] != intro {
		t.Fatalf("first part = %q; want preceding line without an empty code block", parts[0])
	}
}

func TestSplitOpeningFenceBeforeHardCut(t *testing.T) {
	const limit = 32000
	for _, intro := range []string{"intro\n", ""} {
		t.Run(fmt.Sprintf("intro %q", intro), func(t *testing.T) {
			code := "```go\n" + strings.Repeat("`", 40000)
			parts := Split(intro+code, limit)
			checkParts(t, parts, limit)
			want := []string{code[:limit], code[limit:]}
			if intro != "" {
				want = append([]string{intro}, want...)
			}
			if !reflect.DeepEqual(parts, want) {
				t.Fatalf("want hard cuts without an empty fenced part or synthetic closer; part lengths = %v", lengths(parts))
			}
			if strings.Join(parts, "") != intro+code {
				t.Fatal("hard cut added or dropped bytes")
			}
		})
	}
}

func TestSplitFencedBodyBeforeHardCut(t *testing.T) {
	input := "intro\n```go\nx\n" + strings.Repeat("`", 40000)
	parts := Split(input, 32000)
	checkParts(t, parts, 32000)
	// A short code body can also precede a closing delimiter that needs hard
	// cuts. Do not leave a synthetic closer whose reopener was dropped.
	if strings.Join(parts, "") != input {
		t.Fatal("hard cut left an unpaired synthetic fence")
	}
}

func TestSplitEmpty(t *testing.T) {
	if parts := Split("", 32000); len(parts) != 0 {
		t.Fatalf("empty input = %q", parts)
	}
}

func TestSplitImpossibleLimit(t *testing.T) {
	for _, tt := range []struct {
		text  string
		limit int
	}{{"x", 0}, {"x", -1}, {"🙂", 3}, {"abc", 1}} {
		t.Run(tt.text, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("want a panic for a limit smaller than utf8.UTFMax")
				}
			}()
			Split(tt.text, tt.limit)
		})
	}
}

func TestSplitOversizeFences(t *testing.T) {
	tests := []struct {
		name, text string
		limit      int
	}{
		{"closing whitespace", "```\nx\n```" + strings.Repeat(" ", 32000), 32000},
		{"small limit", "```go\n日本語🙂\n```", 4},
		{"long delimiter", strings.Repeat("`", 32000) + "\nx\n" + strings.Repeat("`", 32000), 32000},
	}
	for _, n := range []int{31990, 31992, 31996, 31997, 32000} {
		opener := "```" + strings.Repeat("a", n-4) + "\n"
		tests = append(tests, struct {
			name, text string
			limit      int
		}{
			fmt.Sprintf("opener %d bytes", n), opener + strings.Repeat("x", 1024) + "\n```", 32000,
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("Split panicked on valid input: %v", p)
				}
			}()
			parts := Split(tt.text, tt.limit)
			checkParts(t, parts, tt.limit)
			// Fences too costly to wrap must round-trip without synthetic bytes.
			if strings.Join(parts, "") != tt.text {
				t.Error("hard cut changed source bytes")
			}
			// These inputs need at most one part per full limit, plus one for a
			// possible UTF-8 boundary adjustment; long info cannot amplify output.
			bound := (len(tt.text)+tt.limit-1)/tt.limit + 1
			if len(parts) > bound {
				t.Errorf("got %d parts, bound %d", len(parts), bound)
			}
		})
	}
}

func checkParts(t *testing.T, parts []string, limit int) {
	t.Helper()
	if len(parts) == 0 {
		t.Fatal("nonempty input returned no parts")
	}
	for i, part := range parts {
		if len(part) == 0 || len(part) > limit {
			t.Fatalf("part %d has %d bytes, limit %d", i, len(part), limit)
		}
		if !utf8.ValidString(part) {
			t.Fatalf("part %d splits a UTF-8 rune", i)
		}
	}
}

func lengths(parts []string) []int {
	result := make([]int, len(parts))
	for i, part := range parts {
		result[i] = len(part)
	}
	return result
}

func TestStripHandle(t *testing.T) {
	tests := []struct{ input, want string }{
		{"mayor: hello", "hello"},
		{"**mayor:** hello", "hello"},
		{"**mayor**: hello\nsecond line", "hello\nsecond line"},
		{"  Mayor: hello", "hello"},
		{"sess-1: hello", "hello"},
		{"other: hello", "other: hello"},
		{"mayor hello", "mayor hello"},
		{"mayor:", ""},
		{"**bold** text", "**bold** text"},
		{"", ""},
		{"https://example.com", "https://example.com"},
	}
	for _, tc := range tests {
		if got := StripHandle(tc.input, "mayor", "sess-1", ""); got != tc.want {
			t.Errorf("StripHandle(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

// A Chat mention is <users/ID> in the message text, where ID is the person's
// numeric Chat id. The send path (server.prepare) runs StripHandle, then
// ToChat, then Split; the mention must come out of it byte for byte. A numeric
// id holds no Markdown marker; an email address in its place can (a pair of
// underscores becomes bold), which is why the skill gives the id alone. The id
// here is made up.
func TestMentionFormPassesThrough(t *testing.T) {
	const id = "<users/1234567890>"
	tests := []struct{ name, input, want string }{
		{"alone", id, id},
		{"middle of a sentence", "Thanks for the draft, " + id + ", can you approve it today?", "Thanks for the draft, " + id + ", can you approve it today?"},
		{"first on the first line", id + " can you approve Friday?", id + " can you approve Friday?"},
		{"first on a later line", "The draft is ready.\n" + id + " can you approve it?", "The draft is ready.\n" + id + " can you approve it?"},
		{"first after the agent's handle", "mayor: " + id + " can you approve it?", id + " can you approve it?"},
		{"first in a list item", "- " + id + " to sign\n- the rest to read", "* " + id + " to sign\n* the rest to read"},
		{"in a heading", "# " + id + " can you approve it?", "*" + id + " can you approve it?*"},
		{"after Markdown bold", "**Approval needed:** " + id + " please sign off.", "*Approval needed:* " + id + " please sign off."},
		{"before Markdown bold", id + " can you sign off **today**?", id + " can you sign off *today*?"},
		{"inside Markdown bold", "**" + id + "**, can you sign off?", "*" + id + "*, can you sign off?"},
		{"beside Markdown underscores", "__Approval__ " + id + "__ __now__", "*Approval* " + id + "__ *now*"},
		{"before a Markdown link", id + " the plan is [here](https://example.com/plan).", id + " the plan is here: https://example.com/plan ."},
		{"after a Markdown link", "See [the plan](https://example.com/plan), " + id + ".", "See the plan: https://example.com/plan , " + id + "."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			converted := ToChat(StripHandle(tc.input, "mayor", "sess-1"))
			if converted != tc.want {
				t.Fatalf("ToChat(StripHandle(%q)) = %q, want %q", tc.input, converted, tc.want)
			}
			if got, sent := strings.Count(converted, id), strings.Count(tc.input, id); got != sent {
				t.Fatalf("mention appears %d times after conversion, %d before", got, sent)
			}
			parts := Split(converted, 32000)
			if len(parts) != 1 || parts[0] != tc.want {
				t.Fatalf("Split(%q) = %q, want the one part %q", converted, parts, tc.want)
			}
		})
	}
	// A message longer than Chat allows is divided at a blank line or a space
	// where one fits, so a mention that straddles the limit in a message of
	// words moves whole into the next part. Where Split finds no such point
	// within a part (a long run without spaces, or a long code block), it cuts
	// by rune and could divide a mention; the skill asks for short replies.
	t.Run("across the part limit", func(t *testing.T) {
		text := strings.Repeat("word ", 6399) + "and " + id + " can you approve it?"
		if start := strings.Index(text, id); start >= 32000 || start+len(id) <= 32000 {
			t.Fatalf("the mention spans %d..%d; it must straddle the limit", start, start+len(id))
		}
		converted := ToChat(StripHandle(text, "mayor", "sess-1"))
		parts := Split(converted, 32000)
		if len(parts) != 2 || strings.Join(parts, "") != text {
			t.Fatalf("Split gave %d parts of %v bytes; want two that join to the text", len(parts), lengths(parts))
		}
		if strings.Contains(parts[0], "<users/") || !strings.HasPrefix(parts[1], id) {
			t.Fatalf("the mention was divided: first part ends %q, second starts %q", parts[0][len(parts[0])-20:], parts[1][:20])
		}
	})
}
