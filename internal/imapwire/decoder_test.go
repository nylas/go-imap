package imapwire_test

import (
	"bufio"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2/internal/imapwire"
)

func newTestDecoder(s string) *imapwire.Decoder {
	return imapwire.NewDecoder(bufio.NewReader(strings.NewReader(s)), imapwire.ConnSideServer)
}

func TestExpectListExtraSP(t *testing.T) {
	// Some servers send extra SPs in lists, e.g. "FLAGS (\Seen )" or "LIST ( \HasNoChildren)"
	for _, s := range []string{"( a b)", "(a b )", "(a  b)", "(  a  b  )"} {
		dec := newTestDecoder(s + "\r\n")

		var items []string
		err := dec.ExpectList(func() error {
			var item string
			if !dec.ExpectAtom(&item) {
				return dec.Err()
			}
			items = append(items, item)
			return nil
		})
		if err != nil {
			t.Errorf("ExpectList(%q) = %v", s, err)
		} else if strings.Join(items, ",") != "a,b" || !dec.ExpectCRLF() {
			t.Errorf("ExpectList(%q) = %q, want [a b] then CRLF", s, items)
		}
	}
}

func TestDiscardValueNestedList(t *testing.T) {
	for _, s := range []string{"((a))", "(a (b))", "( (a) )"} {
		dec := newTestDecoder(s + "\r\n")
		if !dec.DiscardValue() || !dec.ExpectCRLF() {
			t.Errorf("DiscardValue(%q) = %v", s, dec.Err())
		}
	}
}

const testRawListMax = 1 << 20

func TestRawList(t *testing.T) {
	for _, s := range []string{
		`(a b)`,
		`(a (b c) NIL)`,
		`("a ) (" b)`,
		`("say \"(hi\"" b)`,
		"({5}\r\n)(\r\n b)",
	} {
		dec := newTestDecoder(s + " rest\r\n")
		raw, complete, ok := dec.RawList(testRawListMax)
		if !ok || !complete {
			t.Errorf("RawList(%q) = %v, complete %v", s, dec.Err(), complete)
			continue
		}
		var rest string
		if string(raw) != s || !dec.ExpectSP() || !dec.ExpectAtom(&rest) || rest != "rest" || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q) = %q, want the whole list and then the rest of the line", s, raw)
		}
	}
}

func TestRawListUnterminated(t *testing.T) {
	for _, s := range []string{
		"(a b\r\n",
		"(\"a b)\r\n",
		"(a {x}\r\n",
		"(a {5}\r\nab",
	} {
		dec := newTestDecoder(s)
		if raw, _, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
}

func TestNewRawDecoder(t *testing.T) {
	dec := newTestDecoder("(a \"b\")\r\n")
	dec.QuotedUTF8 = true
	raw, complete, ok := dec.RawList(testRawListMax)
	if !ok || !complete {
		t.Fatalf("RawList() = %v, complete %v", dec.Err(), complete)
	}
	sub := dec.NewRawDecoder(raw)
	if sub.QuotedUTF8 != true {
		t.Errorf("NewRawDecoder() didn't keep QuotedUTF8")
	}
	var items []string
	err := sub.ExpectList(func() error {
		var item string
		if !sub.ExpectAString(&item) {
			return sub.Err()
		}
		items = append(items, item)
		return nil
	})
	if err != nil || strings.Join(items, ",") != "a,b" || !sub.EOF() {
		t.Errorf("NewRawDecoder() decoded %q, %v; want [a b] then EOF", items, err)
	}
}

func TestRawListLiteralHeaders(t *testing.T) {
	// The literal header follows the decoder's own rules: a SP before CRLF, a
	// lone LF and a zero-padded size are accepted, and the literal is re-emitted
	// as "{n}" CRLF and its bytes.
	for _, s := range []string{
		"(a {2}\r\nhi b)",
		"(a {2} \r\nhi b)",
		"(a {2}\nhi b)",
		"(a {0000000000000000002}\r\nhi b)",
	} {
		dec := newTestDecoder(s + "\r\n")
		raw, complete, ok := dec.RawList(testRawListMax)
		if !ok || !complete {
			t.Errorf("RawList(%q) = %v, complete %v", s, dec.Err(), complete)
		} else if string(raw) != "(a {2}\r\nhi b)" || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q) = %q, want %q then CRLF", s, raw, "(a {2}\r\nhi b)")
		}
	}
}

func TestRawListNonSyncLiteral(t *testing.T) {
	// A non-synchronizing literal is re-emitted as a plain one, and its bytes,
	// parentheses included, are kept whole.
	dec := newTestDecoder("(a {3+}\r\nx)y b)\r\n")
	if raw, complete, ok := dec.RawList(testRawListMax); !ok || !complete || string(raw) != "(a {3}\r\nx)y b)" {
		t.Errorf("RawList with {3+} = %q, %v", raw, dec.Err())
	}
}

func TestRawListEscapedLineEnding(t *testing.T) {
	// A backslash must not let a quoted string run on to the next line.
	for _, s := range []string{"(\"a\\\n\" b)\r\n", "(\"a\\\r\n\" b)\r\n"} {
		dec := newTestDecoder(s)
		if raw, _, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
	dec := newTestDecoder("(\"a\\\\\" b)\r\n")
	if raw, complete, ok := dec.RawList(testRawListMax); !ok || !complete || string(raw) != "(\"a\\\\\" b)" {
		t.Errorf("RawList with an escaped backslash = %q, %v", raw, dec.Err())
	}
}

func TestRawListBudget(t *testing.T) {
	// Past the budget, the list is read to its end without being kept, so the
	// decoder is left after it and the rest of the line still parses.
	for _, s := range []string{
		"(" + strings.Repeat("a ", 40) + ")",
		"(\"" + strings.Repeat("a", 80) + "\")",
		"(a {100}\r\n" + strings.Repeat("(", 100) + " b)",
		"(a {" + strings.Repeat("0", 1000) + "5}\r\nhello b)",
	} {
		dec := newTestDecoder(s + " rest\r\n")
		raw, complete, ok := dec.RawList(64)
		var rest string
		if !ok || complete || raw != nil {
			t.Errorf("RawList(%.24q…, 64) = %q, complete %v, %v; want no bytes and complete false", s, raw, complete, dec.Err())
		} else if !dec.ExpectSP() || !dec.ExpectAtom(&rest) || rest != "rest" || !dec.ExpectCRLF() {
			t.Errorf("RawList(%.24q…, 64) left the decoder inside the list: %v", s, dec.Err())
		}
	}
	dec := newTestDecoder("(a b)\r\n")
	if raw, complete, ok := dec.RawList(64); !ok || !complete || string(raw) != "(a b)" {
		t.Errorf("RawList within the budget = %q, complete %v, %v", raw, complete, dec.Err())
	}
}

func TestRawListLiteralSizeOverflowsBudget(t *testing.T) {
	// A size near math.MaxInt64, added to the header bytes already counted,
	// would wrap the count around. The list must still go over its budget, so
	// the literal is discarded rather than checked and buffered.
	dec := imapwire.NewDecoder(bufio.NewReader(strings.NewReader("(a {9223372036854775807}\r\nhello b)\r\n")), imapwire.ConnSideClient)
	buffered := false
	dec.CheckBufferedLiteralFunc = func(size int64, nonSync bool) error {
		buffered = true
		return nil
	}
	raw, complete, _ := dec.RawList(64)
	if buffered || complete || raw != nil {
		t.Errorf("RawList with a MaxInt64 size = %q, complete %v, buffered %v; want it over its budget and not buffered", raw, complete, buffered)
	}
}

func TestRawListNonSyncLiteralBudget(t *testing.T) {
	// The "+" of a non-synchronizing literal header counts against the budget:
	// "(a {3+}\r\nxyz)" is 13 bytes on the wire.
	const s = "(a {3+}\r\nxyz)"
	for _, tc := range []struct {
		max      int64
		complete bool
	}{{13, true}, {12, false}} {
		dec := newTestDecoder(s + "\r\n")
		_, complete, ok := dec.RawList(tc.max)
		if !ok || complete != tc.complete || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q, %d) = complete %v, %v; want complete %v", s, tc.max, complete, dec.Err(), tc.complete)
		}
	}
}

func TestRawListLiteralSizeBounded(t *testing.T) {
	// A zero-padded size far longer than the budget is summed as it is read, so
	// it takes no memory, and the literal is read past.
	header := "{" + strings.Repeat("0", 1<<20) + "5}\r\n"
	dec := newTestDecoder("(a " + header + "hello b) rest\r\n")
	raw, complete, ok := dec.RawList(1 << 10)
	var rest string
	if !ok || complete || raw != nil || !dec.ExpectSP() || !dec.ExpectAtom(&rest) || rest != "rest" {
		t.Errorf("RawList with a 1 MiB size = %q, complete %v, %v", raw, complete, dec.Err())
	}

	// A size too large for int64 fails, as LiteralReader does.
	dec = newTestDecoder("(a {99999999999999999999}\r\nx)\r\n")
	if raw, _, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
		t.Errorf("RawList with an overflowing size = %q, want an error", raw)
	}
}

func TestRawListBareCR(t *testing.T) {
	// A bare CR is an ordinary byte, as Quoted reads it, in a quoted string,
	// after a backslash and between items. Only a CRLF or a lone LF ends the line.
	for _, s := range []string{"(\"a\rb\" c)", "(\"a\\\rb\" c)", "(a\rb c)"} {
		dec := newTestDecoder(s + "\r\n")
		if raw, complete, ok := dec.RawList(testRawListMax); !ok || !complete || string(raw) != s || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q) = %q, complete %v, %v; want the whole list then CRLF", s, raw, complete, dec.Err())
		}
	}
	for _, s := range []string{"(\"a\r\nb\" c)\r\n", "(\"a\nb\" c)\r\n", "(a\r\nb c)\r\n"} {
		dec := newTestDecoder(s)
		if raw, _, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
}

func TestNewRawDecoderLiteralCallback(t *testing.T) {
	// RawList checks each literal it keeps on the live decoder, once. Decoding the
	// kept bytes again must not check it a second time: on a server, that call
	// can send another continuation request.
	dec := newTestDecoder("(a {2}\r\nhi)\r\n")
	calls := 0
	dec.CheckBufferedLiteralFunc = func(size int64, nonSync bool) error {
		calls++
		return nil
	}
	raw, complete, ok := dec.RawList(testRawListMax)
	if !ok || !complete || calls != 1 {
		t.Fatalf("RawList() = %v, complete %v, %d callbacks; want 1", dec.Err(), complete, calls)
	}
	sub := dec.NewRawDecoder(raw)
	var items []string
	err := sub.ExpectList(func() error {
		var item string
		if !sub.ExpectAString(&item) {
			return sub.Err()
		}
		items = append(items, item)
		return nil
	})
	if err != nil || strings.Join(items, ",") != "a,hi" || !sub.EOF() {
		t.Errorf("NewRawDecoder() decoded %q, %v; want [a hi] then EOF", items, err)
	}
	if calls != 1 {
		t.Errorf("replaying the list made %d more callbacks, want 0", calls-1)
	}
}

func TestRawListBraceWithoutSize(t *testing.T) {
	// A "{" that a digit doesn't follow, as in an unquoted "{draft}", isn't a
	// literal: it's kept as an ordinary byte and the list is read to its end.
	for _, s := range []string{"(a {draft} b)", "(a { b)", "(a {} b)", "({)"} {
		dec := newTestDecoder(s + " rest\r\n")
		var rest string
		if raw, complete, ok := dec.RawList(testRawListMax); !ok || !complete || string(raw) != s {
			t.Errorf("RawList(%q) = %q, complete %v, %v; want the whole list", s, raw, complete, dec.Err())
		} else if !dec.ExpectSP() || !dec.ExpectAtom(&rest) || rest != "rest" || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q) left the decoder inside the list: %v", s, dec.Err())
		}
	}
	// The list must still end on its line.
	for _, s := range []string{"(a {draft\r\n b)\r\n", "(a {\r\n b)\r\n", "(a {\n b)\r\n"} {
		dec := newTestDecoder(s)
		if raw, _, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
}

func TestRawListLiteralCallbackOverBudget(t *testing.T) {
	// On a server, the callback sends the continuation request a synchronizing
	// literal waits for, so it runs once even for a literal past the budget,
	// before its payload is discarded. On a client, a discarded literal isn't
	// buffered, so it isn't checked.
	for _, tc := range []struct {
		side  imapwire.ConnSide
		calls int
	}{{imapwire.ConnSideServer, 1}, {imapwire.ConnSideClient, 0}} {
		dec := imapwire.NewDecoder(bufio.NewReader(strings.NewReader("(a {100}\r\n"+strings.Repeat("x", 100)+" b) rest\r\n")), tc.side)
		calls := 0
		dec.CheckBufferedLiteralFunc = func(size int64, nonSync bool) error {
			calls++
			if size != 100 || nonSync {
				t.Errorf("side %v: callback(%d, %v), want (100, false)", tc.side, size, nonSync)
			}
			return nil
		}
		var rest string
		raw, complete, ok := dec.RawList(64)
		if !ok || complete || raw != nil || calls != tc.calls {
			t.Errorf("side %v: RawList(64) = %q, complete %v, %d callbacks, %v; want over budget with %d callbacks", tc.side, raw, complete, calls, dec.Err(), tc.calls)
		} else if !dec.ExpectSP() || !dec.ExpectAtom(&rest) || rest != "rest" {
			t.Errorf("side %v: RawList(64) left the decoder inside the list: %v", tc.side, dec.Err())
		}
	}
}
