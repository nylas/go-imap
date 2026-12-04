package imapwire

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/internal/imapnum"
	"github.com/emersion/go-imap/v2/internal/utf7"
)

// This limits the max list nesting depth to prevent stack overflow.
const maxListDepth = 1000

// IsAtomChar returns true if ch is an ATOM-CHAR.
func IsAtomChar(ch byte) bool {
	switch ch {
	case '(', ')', '{', ' ', '%', '*', '"', '\\', ']':
		return false
	default:
		return !unicode.IsControl(rune(ch))
	}
}

// Is non-empty char
func isAStringChar(ch byte) bool {
	return IsAtomChar(ch) || ch == ']'
}

// DecoderExpectError is an error due to the Decoder.Expect family of methods.
type DecoderExpectError struct {
	Message string
}

func (err *DecoderExpectError) Error() string {
	return fmt.Sprintf("imapwire: %v", err.Message)
}

// A Decoder reads IMAP data.
//
// There are multiple families of methods:
//
//   - Methods directly named after IMAP grammar elements attempt to decode
//     said element, and return false if it's another element.
//   - "Expect" methods do the same, but set the decoder error (see Err) on
//     failure.
type Decoder struct {
	// CheckBufferedLiteralFunc is called when a literal is about to be decoded
	// and needs to be fully buffered in memory.
	CheckBufferedLiteralFunc func(size int64, nonSync bool) error
	// MaxSize defines a maximum number of bytes to be read from the input.
	// Literals are ignored.
	MaxSize int64
	// QuotedUTF8 allows raw UTF-8 in quoted strings. This requires IMAP4rev2
	// to be available, or UTF8=ACCEPT to be enabled.
	QuotedUTF8 bool

	r         *bufio.Reader
	side      ConnSide
	err       error
	literal   bool
	crlf      bool
	listDepth int
	readBytes int64
}

// NewDecoder creates a new decoder.
func NewDecoder(r *bufio.Reader, side ConnSide) *Decoder {
	return &Decoder{r: r, side: side}
}

func (dec *Decoder) mustUnreadByte() {
	if err := dec.r.UnreadByte(); err != nil {
		panic(fmt.Errorf("imapwire: failed to unread byte: %v", err))
	}
	dec.readBytes--
}

// Err returns the decoder error, if any.
func (dec *Decoder) Err() error {
	return dec.err
}

func (dec *Decoder) returnErr(err error) bool {
	if err == nil {
		return true
	}
	if dec.err == nil {
		dec.err = err
	}
	return false
}

func (dec *Decoder) readByte() (byte, bool) {
	if dec.MaxSize > 0 && dec.readBytes > dec.MaxSize {
		return 0, dec.returnErr(fmt.Errorf("imapwire: max size exceeded"))
	}
	dec.crlf = false
	if dec.literal {
		return 0, dec.returnErr(fmt.Errorf("imapwire: cannot decode while a literal is open"))
	}
	b, err := dec.r.ReadByte()
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return b, dec.returnErr(err)
	}
	dec.readBytes++
	return b, true
}

func (dec *Decoder) acceptByte(want byte) bool {
	got, ok := dec.readByte()
	if !ok {
		return false
	} else if got != want {
		dec.mustUnreadByte()
		return false
	}
	return true
}

// EOF returns true if end-of-file is reached.
func (dec *Decoder) EOF() bool {
	_, err := dec.r.ReadByte()
	if err == io.EOF {
		return true
	} else if err != nil {
		return dec.returnErr(err)
	}
	dec.mustUnreadByte()
	return false
}

// Expect sets the decoder error if ok is false.
func (dec *Decoder) Expect(ok bool, name string) bool {
	if !ok {
		msg := fmt.Sprintf("expected %v", name)
		if dec.r.Buffered() > 0 {
			b, _ := dec.r.Peek(1)
			msg += fmt.Sprintf(", got %q", b)
		}
		return dec.returnErr(&DecoderExpectError{Message: msg})
	}
	return true
}

func (dec *Decoder) SP() bool {
	if dec.acceptByte(' ') {
		// https://github.com/emersion/go-imap/issues/571
		b, ok := dec.readByte()
		if !ok {
			return false
		}
		dec.mustUnreadByte()
		return b != '\r' && b != '\n'
	}

	// Special case: SP is optional if the next field is a parenthesized list
	b, ok := dec.readByte()
	if !ok {
		return false
	}
	dec.mustUnreadByte()
	return b == '('
}

func (dec *Decoder) ExpectSP() bool {
	return dec.Expect(dec.SP(), "SP")
}

func (dec *Decoder) CRLF() bool {
	dec.acceptByte(' ')  // https://github.com/emersion/go-imap/issues/540
	dec.acceptByte('\r') // be liberal in what we receive and accept lone LF
	if !dec.acceptByte('\n') {
		return false
	}
	dec.crlf = true
	return true
}

func (dec *Decoder) ExpectCRLF() bool {
	return dec.Expect(dec.CRLF(), "CRLF")
}

func (dec *Decoder) Func(ptr *string, valid func(ch byte) bool) bool {
	var sb strings.Builder
	for {
		b, ok := dec.readByte()
		if !ok {
			return false
		}

		if !valid(b) {
			dec.mustUnreadByte()
			break
		}

		sb.WriteByte(b)
	}
	if sb.Len() == 0 {
		return false
	}
	*ptr = sb.String()
	return true
}

func (dec *Decoder) Atom(ptr *string) bool {
	return dec.Func(ptr, IsAtomChar)
}

func (dec *Decoder) ExpectAtom(ptr *string) bool {
	return dec.Expect(dec.Atom(ptr), "atom")
}

func (dec *Decoder) ExpectNIL() bool {
	var s string
	return dec.ExpectAtom(&s) && dec.Expect(s == "NIL", "NIL")
}

func (dec *Decoder) Special(b byte) bool {
	return dec.acceptByte(b)
}

// PeekSpecial reports whether the next byte is b, without consuming it.
func (dec *Decoder) PeekSpecial(b byte) bool {
	got, ok := dec.readByte()
	if !ok {
		return false
	}
	dec.mustUnreadByte()
	return got == b
}

func (dec *Decoder) ExpectSpecial(b byte) bool {
	return dec.Expect(dec.Special(b), fmt.Sprintf("'%v'", string(b)))
}

func (dec *Decoder) Text(ptr *string) bool {
	var sb strings.Builder
	for {
		b, ok := dec.readByte()
		if !ok {
			return false
		} else if b == '\r' || b == '\n' {
			dec.mustUnreadByte()
			break
		}
		sb.WriteByte(b)
	}
	if sb.Len() == 0 {
		return false
	}
	*ptr = sb.String()
	return true
}

func (dec *Decoder) ExpectText(ptr *string) bool {
	return dec.Expect(dec.Text(ptr), "text")
}

func (dec *Decoder) DiscardUntilByte(untilCh byte) {
	for {
		ch, ok := dec.readByte()
		if !ok {
			return
		} else if ch == untilCh {
			dec.mustUnreadByte()
			return
		}
	}
}

func (dec *Decoder) DiscardLine() {
	if dec.crlf {
		return
	}
	var text string
	dec.Text(&text)
	dec.CRLF()
}

func (dec *Decoder) DiscardValue() bool {
	var s string
	if dec.String(&s) {
		return true
	}

	isList, err := dec.List(func() error {
		if !dec.DiscardValue() {
			return dec.Err()
		}
		return nil
	})
	if err != nil {
		return false
	} else if isList {
		return true
	}

	if dec.Atom(&s) {
		return true
	}

	dec.Expect(false, "value")
	return false
}

// RawList reads a parenthesized list and returns its raw bytes, parentheses
// included, without decoding its contents. Quoted strings and literals are
// skipped whole, so parentheses inside them don't count. A literal's header
// follows the decoder's literal syntax (a SP before CRLF, a lone LF, a
// zero-padded size) and is re-emitted as "{n}" CRLF and its bytes.
//
// Memory is bounded by maxBytes. Once the list has taken more than maxBytes of
// input, literal headers and payloads included, RawList stops keeping it, but
// still reads on to the list's end, discarding literal payloads as it reads
// them, so the decoder is left after the list. It then returns complete false
// and no bytes. It fails when the list doesn't end on the current line, as when
// a quote is never closed.
func (dec *Decoder) RawList(maxBytes int64) (raw []byte, complete, ok bool) {
	if !dec.ExpectSpecial('(') {
		return nil, false, false
	}
	l := rawList{dec: dec, maxBytes: maxBytes}
	l.add('(')
	for depth := 1; depth > 0; {
		if dec.PeekSpecial('{') {
			if !l.literal() {
				return nil, false, false
			}
			continue
		}
		ch, ok := dec.readByte()
		if !ok {
			return nil, false, false
		}
		if l.endsLine(ch) {
			return nil, false, dec.returnErr(fmt.Errorf("imapwire: list doesn't end on its line"))
		}
		l.add(ch)
		switch ch {
		case '(':
			depth++
		case ')':
			depth--
		case '"':
			if !l.quoted() {
				return nil, false, false
			}
		}
	}
	if l.over {
		return nil, false, true
	}
	return l.buf, true, true
}

// rawList keeps a list's bytes for RawList until they take more than maxBytes
// of input, and then only counts them.
type rawList struct {
	dec      *Decoder
	maxBytes int64
	buf      []byte
	read     int64 // Input bytes read so far.
	over     bool  // The list took more than maxBytes, so buf was dropped.
}

// count records n more input bytes, and drops buf once they pass maxBytes.
// n is compared with the remaining budget rather than added first, so a
// literal size near math.MaxInt64 can't wrap read around and keep the list
// under its budget. Once the list is over, nothing more is counted.
func (l *rawList) count(n int64) {
	if l.over {
		return
	}
	if n > l.maxBytes-l.read {
		l.over, l.buf = true, nil
		return
	}
	l.read += n
}

// add records b as read and keeps it while the list is within its budget.
func (l *rawList) add(b ...byte) {
	l.count(int64(len(b)))
	if !l.over {
		l.buf = append(l.buf, b...)
	}
}

// endsLine reports whether ch, just read, starts a line ending: a LF, or a CR
// followed by a LF, which is consumed. A bare CR is an ordinary byte, as Quoted
// reads it.
func (l *rawList) endsLine(ch byte) bool {
	switch ch {
	case '\n':
		return true
	case '\r':
		return l.dec.acceptByte('\n')
	default:
		return false
	}
}

// quoted reads the rest of a quoted string, closing quote included. A
// backslash escapes the byte after it, which must not end the line either.
func (l *rawList) quoted() bool {
	dec := l.dec
	for {
		ch, ok := dec.readByte()
		if !ok {
			return false
		}
		escaped := ch == '\\'
		if escaped {
			l.add(ch)
			if ch, ok = dec.readByte(); !ok {
				return false
			}
		}
		if l.endsLine(ch) {
			return dec.returnErr(fmt.Errorf("imapwire: quoted string doesn't end on its line"))
		}
		l.add(ch)
		if ch == '"' && !escaped {
			return true
		}
	}
}

// literal reads a literal: "{", its size, "}" and a line ending, as
// LiteralReader accepts them, then its payload. The size's digits are summed as
// they are read, so a long zero-padded size takes no memory, and every header
// byte counts against the budget. The literal is kept as "{n}" CRLF and its
// bytes while the list is within its budget, and its payload is discarded
// otherwise.
func (l *rawList) literal() bool {
	dec := l.dec
	if !dec.ExpectSpecial('{') {
		return false
	}
	// A "{" that a digit doesn't follow can't start a literal, such as in an
	// unquoted "{draft}". It's kept as an ordinary byte, so the list is still
	// read to its end and the caller's parser can reject it.
	ch, ok := dec.readByte()
	if !ok {
		return false
	}
	dec.mustUnreadByte()
	if ch < '0' || ch > '9' {
		l.add('{')
		return true
	}
	l.count(1)
	var size int64
	digits := 0
	for {
		ch, ok := dec.readByte()
		if !ok {
			return false
		}
		if ch < '0' || ch > '9' {
			dec.mustUnreadByte()
			break
		}
		digit := int64(ch - '0')
		if size > (math.MaxInt64-digit)/10 {
			return dec.returnErr(fmt.Errorf("imapwire: literal size is too large"))
		}
		size = size*10 + digit
		digits++
		l.count(1)
	}
	if !dec.Expect(digits > 0, "literal size") {
		return false
	}
	before := dec.readBytes
	nonSync := false
	if dec.side == ConnSideServer {
		nonSync = dec.acceptByte('+')
	}
	if !dec.ExpectSpecial('}') || !dec.ExpectCRLF() {
		return false
	}
	l.count(dec.readBytes - before)

	l.count(size)
	// The callback runs on the live decoder, once per literal, before its
	// payload is read. A kept literal is buffered, so it's checked. A literal
	// past the budget is discarded, not buffered, but on a server the callback
	// also sends the continuation request a synchronizing literal waits for, so
	// it still runs there.
	if dec.CheckBufferedLiteralFunc != nil && (!l.over || dec.side == ConnSideServer) {
		if err := dec.CheckBufferedLiteralFunc(size, nonSync); err != nil {
			return dec.returnErr(err)
		}
	}
	lit := &LiteralReader{dec: dec, size: size, r: io.LimitReader(dec.r, size)}
	dec.literal = true
	if l.over {
		if _, err := io.Copy(io.Discard, lit); err != nil {
			return dec.returnErr(err)
		}
		return true
	}
	l.buf = append(l.buf, "{"+strconv.FormatInt(size, 10)+"}\r\n"...)
	var payload bytes.Buffer
	if _, err := io.Copy(&payload, lit); err != nil {
		return dec.returnErr(err)
	}
	l.buf = append(l.buf, payload.Bytes()...)
	return true
}

// NewRawDecoder returns a decoder over raw, such as bytes from RawList, with
// this decoder's side and QuotedUTF8 option. CheckBufferedLiteralFunc isn't
// kept: RawList already called it for each literal it kept, on the live
// decoder, and calling it again for the same literal could, on a server, send
// a second continuation request.
func (dec *Decoder) NewRawDecoder(raw []byte) *Decoder {
	// raw is already in memory, so the buffer only needs to cover it, up to
	// bufio's default size.
	size := len(raw)
	if size > 4096 {
		size = 4096
	}
	sub := NewDecoder(bufio.NewReaderSize(bytes.NewReader(raw), size), dec.side)
	sub.QuotedUTF8 = dec.QuotedUTF8
	return sub
}

func (dec *Decoder) numberStr() (s string, ok bool) {
	var sb strings.Builder
	for {
		ch, ok := dec.readByte()
		if !ok {
			return "", false
		} else if ch < '0' || ch > '9' {
			dec.mustUnreadByte()
			break
		}
		sb.WriteByte(ch)
	}
	if sb.Len() == 0 {
		return "", false
	}
	return sb.String(), true
}

func (dec *Decoder) Number(ptr *uint32) bool {
	s, ok := dec.numberStr()
	if !ok {
		return false
	}
	v64, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return false // can happen on overflow
	}
	*ptr = uint32(v64)
	return true
}

func (dec *Decoder) ExpectNumber(ptr *uint32) bool {
	return dec.Expect(dec.Number(ptr), "number")
}

func (dec *Decoder) ExpectBodyFldOctets(ptr *uint32) bool {
	// Workaround: some servers incorrectly return "-1" for the body structure
	// size. See:
	// https://github.com/emersion/go-imap/issues/534
	if dec.acceptByte('-') {
		*ptr = 0
		return dec.Expect(dec.acceptByte('1'), "-1 (body-fld-octets workaround)")
	}
	return dec.ExpectNumber(ptr)
}

func (dec *Decoder) Number64(ptr *int64) bool {
	s, ok := dec.numberStr()
	if !ok {
		return false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return false // can happen on overflow
	}
	*ptr = v
	return true
}

func (dec *Decoder) ExpectNumber64(ptr *int64) bool {
	return dec.Expect(dec.Number64(ptr), "number64")
}

func (dec *Decoder) ModSeq(ptr *uint64) bool {
	s, ok := dec.numberStr()
	if !ok {
		return false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return false // can happen on overflow
	}
	*ptr = v
	return true
}

func (dec *Decoder) ExpectModSeq(ptr *uint64) bool {
	return dec.Expect(dec.ModSeq(ptr), "mod-sequence-value")
}

func (dec *Decoder) Quoted(ptr *string) bool {
	if !dec.Special('"') {
		return false
	}
	var sb strings.Builder
	for {
		ch, ok := dec.readByte()
		if !ok {
			return false
		}

		if ch == '"' {
			break
		}

		if ch == '\\' {
			ch, ok = dec.readByte()
			if !ok {
				return false
			}
		}

		sb.WriteByte(ch)
	}
	*ptr = sb.String()
	return true
}

func (dec *Decoder) ExpectAString(ptr *string) bool {
	if dec.Quoted(ptr) {
		return true
	}
	if dec.Literal(ptr) {
		return true
	}
	// We cannot do dec.Atom(ptr) here because sometimes mailbox names are unquoted,
	// and they can contain special characters like `]`.
	return dec.Expect(dec.Func(ptr, isAStringChar), "ASTRING-CHAR")
}

func (dec *Decoder) String(ptr *string) bool {
	return dec.Quoted(ptr) || dec.Literal(ptr)
}

func (dec *Decoder) ExpectString(ptr *string) bool {
	return dec.Expect(dec.String(ptr), "string")
}

func (dec *Decoder) ExpectNString(ptr *string) bool {
	var s string
	if dec.Atom(&s) {
		if !dec.Expect(s == "NIL", "nstring") {
			return false
		}
		*ptr = ""
		return true
	}
	return dec.ExpectString(ptr)
}

func (dec *Decoder) ExpectNStringReader() (lit *LiteralReader, nonSync, ok bool) {
	var s string
	if dec.Atom(&s) {
		if !dec.Expect(s == "NIL", "nstring") {
			return nil, false, false
		}
		return nil, true, true
	}
	// TODO: read quoted string as a string instead of buffering
	if dec.Quoted(&s) {
		return newLiteralReaderFromString(s), true, true
	}
	if lit, nonSync, ok = dec.LiteralReader(); ok {
		return lit, nonSync, true
	} else {
		return nil, false, dec.Expect(false, "nstring")
	}
}

func (dec *Decoder) List(f func() error) (isList bool, err error) {
	if !dec.Special('(') {
		return false, nil
	}
	// Some servers send extra SPs in lists: "( \Seen)", "(\Seen  \Draft )"
	for dec.Special(' ') {
	}
	if dec.Special(')') {
		return true, nil
	}

	dec.listDepth++
	defer func() {
		dec.listDepth--
	}()

	if dec.listDepth >= maxListDepth {
		return false, fmt.Errorf("imapwire: exceeded max depth")
	}

	for {
		if err := f(); err != nil {
			return true, err
		}

		if dec.Special(')') {
			return true, nil
		} else if !dec.ExpectSP() {
			return true, dec.Err()
		}
		for dec.Special(' ') {
		}
		if dec.Special(')') {
			return true, nil
		}
	}
}

func (dec *Decoder) ExpectList(f func() error) error {
	isList, err := dec.List(f)
	if err != nil {
		return err
	} else if !dec.Expect(isList, "(") {
		return dec.Err()
	}
	return nil
}

func (dec *Decoder) ExpectNList(f func() error) error {
	var s string
	if dec.Atom(&s) {
		if !dec.Expect(s == "NIL", "NIL") {
			return dec.Err()
		}
		return nil
	}
	return dec.ExpectList(f)
}

func (dec *Decoder) ExpectMailbox(ptr *string) bool {
	var name string
	if !dec.ExpectAString(&name) {
		return false
	}
	if strings.EqualFold(name, "INBOX") {
		*ptr = "INBOX"
		return true
	}

	var err error
	if dec.QuotedUTF8 {
		if !utf8.ValidString(name) {
			err = errors.New("invalid UTF-8")
		}
	} else {
		name, err = utf7.Decode(name)
	}
	if err == nil {
		*ptr = name
	}
	return dec.returnErr(err)
}

func (dec *Decoder) ExpectUID(ptr *imap.UID) bool {
	var num uint32
	if !dec.ExpectNumber(&num) {
		return false
	}
	*ptr = imap.UID(num)
	return true
}

func (dec *Decoder) ExpectNumSet(kind NumKind, ptr *imap.NumSet) bool {
	if dec.Special('$') {
		*ptr = imap.SearchRes()
		return true
	}

	var s string
	if !dec.Expect(dec.Func(&s, isNumSetChar), "sequence-set") {
		return false
	}
	numSet, err := imapnum.ParseSet(s)
	if err != nil {
		return dec.returnErr(err)
	}

	switch kind {
	case NumKindSeq:
		*ptr = seqSetFromNumSet(numSet)
	case NumKindUID:
		*ptr = uidSetFromNumSet(numSet)
	}
	return true
}

func (dec *Decoder) ExpectUIDSet(ptr *imap.UIDSet) bool {
	var numSet imap.NumSet
	ok := dec.ExpectNumSet(NumKindUID, &numSet)
	if ok {
		*ptr = numSet.(imap.UIDSet)
	}
	return ok
}

func isNumSetChar(ch byte) bool {
	return ch == '*' || IsAtomChar(ch)
}

func (dec *Decoder) Literal(ptr *string) bool {
	lit, nonSync, ok := dec.LiteralReader()
	if !ok {
		return false
	}
	if dec.CheckBufferedLiteralFunc != nil {
		if err := dec.CheckBufferedLiteralFunc(lit.Size(), nonSync); err != nil {
			lit.cancel()
			return false
		}
	}
	var sb strings.Builder
	_, err := io.Copy(&sb, lit)
	if err == nil {
		*ptr = sb.String()
	}
	return dec.returnErr(err)
}

func (dec *Decoder) LiteralReader() (lit *LiteralReader, nonSync, ok bool) {
	if !dec.Special('{') {
		return nil, false, false
	}
	var size int64
	if !dec.ExpectNumber64(&size) {
		return nil, false, false
	}
	if dec.side == ConnSideServer {
		nonSync = dec.acceptByte('+')
	}
	if !dec.ExpectSpecial('}') || !dec.ExpectCRLF() {
		return nil, false, false
	}
	dec.literal = true
	lit = &LiteralReader{
		dec:  dec,
		size: size,
		r:    io.LimitReader(dec.r, size),
	}
	return lit, nonSync, true
}

func (dec *Decoder) ExpectLiteralReader() (lit *LiteralReader, nonSync bool, err error) {
	lit, nonSync, ok := dec.LiteralReader()
	if !dec.Expect(ok, "literal") {
		return nil, false, dec.Err()
	}
	return lit, nonSync, nil
}

type LiteralReader struct {
	dec  *Decoder
	size int64
	r    io.Reader
}

func newLiteralReaderFromString(s string) *LiteralReader {
	return &LiteralReader{
		size: int64(len(s)),
		r:    strings.NewReader(s),
	}
}

func (lit *LiteralReader) Size() int64 {
	return lit.size
}

func (lit *LiteralReader) Read(b []byte) (int, error) {
	n, err := lit.r.Read(b)
	if err == io.EOF {
		lit.cancel()
	}
	return n, err
}

func (lit *LiteralReader) cancel() {
	if lit.dec == nil {
		return
	}
	lit.dec.literal = false
	lit.dec = nil
}
