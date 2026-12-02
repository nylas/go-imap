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

func TestRawList(t *testing.T) {
	for _, s := range []string{
		`(a b)`,
		`(a (b c) NIL)`,
		`("a ) (" b)`,
		`("say \"(hi\"" b)`,
		"({5}\r\n)(\r\n b)",
		"(a {3+}\r\nx)y b)",
	} {
		dec := newTestDecoder(s + " rest\r\n")
		raw, ok := dec.RawList()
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
		if raw, ok := dec.RawList(); ok || dec.Err() == nil {
			t.Errorf("RawList(%q) = %q, want an error", s, raw)
		}
	}
}

func TestNewRawDecoder(t *testing.T) {
	dec := newTestDecoder("(a \"b\")\r\n")
	dec.QuotedUTF8 = true
	raw, ok := dec.RawList()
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
