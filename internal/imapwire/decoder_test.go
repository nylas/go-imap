package imapwire_test

import (
	"bufio"
	"errors"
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
		raw, ok := dec.RawList(testRawListMax)
		if !ok {
			t.Errorf("RawList(%q) = %v", s, dec.Err())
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
		if raw, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
}

func TestNewRawDecoder(t *testing.T) {
	dec := newTestDecoder("(a \"b\")\r\n")
	dec.QuotedUTF8 = true
	raw, ok := dec.RawList(testRawListMax)
	if !ok {
		t.Fatalf("RawList() = %v", dec.Err())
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
		raw, ok := dec.RawList(testRawListMax)
		if !ok {
			t.Errorf("RawList(%q) = %v", s, dec.Err())
		} else if string(raw) != "(a {2}\r\nhi b)" || !dec.ExpectCRLF() {
			t.Errorf("RawList(%q) = %q, want %q then CRLF", s, raw, "(a {2}\r\nhi b)")
		}
	}
}

func TestRawListNonSyncLiteral(t *testing.T) {
	// A non-synchronizing literal is re-emitted as a plain one, and its bytes,
	// parentheses included, are kept whole.
	dec := newTestDecoder("(a {3+}\r\nx)y b)\r\n")
	if raw, ok := dec.RawList(testRawListMax); !ok || string(raw) != "(a {3}\r\nx)y b)" {
		t.Errorf("RawList with {3+} = %q, %v", raw, dec.Err())
	}
}

func TestRawListEscapedLineEnding(t *testing.T) {
	// A backslash must not let a quoted string run on to the next line.
	for _, s := range []string{"(\"a\\\n\" b)\r\n", "(\"a\\\r\n\" b)\r\n"} {
		dec := newTestDecoder(s)
		if raw, ok := dec.RawList(testRawListMax); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
	dec := newTestDecoder("(\"a\\\\\" b)\r\n")
	if raw, ok := dec.RawList(testRawListMax); !ok || string(raw) != "(\"a\\\\\" b)" {
		t.Errorf("RawList with an escaped backslash = %q, %v", raw, dec.Err())
	}
}

func TestRawListBudget(t *testing.T) {
	for _, s := range []string{
		"(" + strings.Repeat("a ", 40) + ")\r\n",
		"(\"" + strings.Repeat("a", 80) + "\")\r\n",
		"(a {1000000}\r\n",
	} {
		dec := newTestDecoder(s)
		if raw, ok := dec.RawList(64); ok || !errors.Is(dec.Err(), imapwire.ErrRawListTooLarge) {
			t.Errorf("RawList(%.20q…, 64) = %q, %v; want ErrRawListTooLarge", s, raw, dec.Err())
		}
	}
	dec := newTestDecoder("(a b)\r\n")
	if raw, ok := dec.RawList(64); !ok || string(raw) != "(a b)" {
		t.Errorf("RawList within the budget = %q, %v", raw, dec.Err())
	}
}
