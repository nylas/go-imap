package imapclient_test

import (
	"bufio"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestFetch(t *testing.T) {
	client, server := newClientServerPair(t, imap.ConnStateSelected)
	defer client.Close()
	defer server.Close()

	seqSet := imap.SeqSetNum(1)
	bodySection := &imap.FetchItemBodySection{}
	fetchOptions := &imap.FetchOptions{
		BodySection: []*imap.FetchItemBodySection{bodySection},
	}
	messages, err := client.Fetch(seqSet, fetchOptions).Collect()
	if err != nil {
		t.Fatalf("failed to fetch first message: %v", err)
	} else if len(messages) != 1 {
		t.Fatalf("len(messages) = %v, want 1", len(messages))
	}

	msg := messages[0]
	if len(msg.BodySection) != 1 {
		t.Fatalf("len(msg.BodySection) = %v, want 1", len(msg.BodySection))
	}
	b := msg.FindBodySection(bodySection)
	if b == nil {
		t.Fatalf("FindBodySection() = nil")
	}
	body := strings.ReplaceAll(string(b), "\r\n", "\n")
	if body != simpleRawMessage {
		t.Errorf("body mismatch: got \n%v\n but want \n%v", body, simpleRawMessage)
	}
}

func TestFetch_envelopeNonCompliant(t *testing.T) {
	// Some servers send NIL for the envelope, NIL inside an address list, or a
	// SP before the envelope's ")"
	for _, envelope := range []string{
		`NIL`,
		`(NIL "hi" (NIL ("Bob" NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL NIL)`,
		`(NIL "hi" (("Bob" NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL NIL )`,
	} {
		clientConn, serverConn := net.Pipe()
		client := imapclient.New(clientConn, nil)

		go func() {
			serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
			if _, err := bufio.NewReader(serverConn).ReadString('\n'); err != nil {
				return
			}
			serverConn.Write([]byte("* 1 FETCH (UID 1 ENVELOPE " + envelope + ")\r\nT1 OK done\r\n"))
		}()

		msgs, err := client.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{Envelope: true}).Collect()
		if err != nil {
			t.Errorf("Fetch(ENVELOPE %v) = %v", envelope, err)
		} else if len(msgs) != 1 || msgs[0].UID != 1 {
			t.Errorf("Fetch(ENVELOPE %v) = %v, want UID 1", envelope, msgs)
		} else if env := msgs[0].Envelope; (env == nil) != (envelope == "NIL") || env != nil && (env.Subject != "hi" || len(env.From) != 1 || env.From[0].Mailbox != "bob") {
			t.Errorf("Fetch(ENVELOPE %v) envelope = %+v", envelope, env)
		}

		client.Close()
		serverConn.Close()
	}
}

func TestFetch_emptyLiteralMissingSP(t *testing.T) {
	// Open-Xchange omits the SP after an empty literal. Extra SPs must still be
	// accepted too.
	for _, resp := range []string{
		"* 1 FETCH (BODY[HEADER.FIELDS (REFERENCES)] {0}\r\nUID 42)\r\n",
		"* 1 FETCH ( BODY[HEADER.FIELDS (REFERENCES)] {0}\r\n  UID 42 )\r\n",
	} {
		client := newScriptedClient(t, resp+"TAG OK FETCH completed\r\n")
		msgs, err := client.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"References"}, Peek: true}},
		}).Collect()
		if err != nil {
			t.Errorf("Fetch(%q) = %v", resp, err)
		} else if len(msgs) != 1 || msgs[0].UID != 42 {
			t.Errorf("Fetch(%q) = %v, want UID 42", resp, msgs)
		}
	}
}

func TestFetch_taggedStatusInsideFetchResponse(t *testing.T) {
	// Some servers stop writing a FETCH response mid-line and write the
	// tagged status right after the last attribute, without ")" CRLF.
	options := &imap.FetchOptions{
		UID:         true,
		Flags:       true,
		BodySection: []*imap.FetchItemBodySection{{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Message-Id"}, Peek: true}},
	}

	client := newScriptedClient(t, "* 1 FETCH (UID 7 FLAGS (\\Seen))\r\n* 2 FETCH (UID 8 FLAGS (\\Seen) TAG OK FETCH completed\r\n")
	msgs, err := client.Fetch(imap.SeqSetNum(1, 2), options).Collect()
	if err != nil {
		t.Fatalf("Fetch() = %v", err)
	}
	if len(msgs) != 2 || msgs[0].UID != 7 || msgs[1].UID != 8 {
		t.Errorf("Fetch() = %v, want UIDs 7 and 8", msgs)
	}

	client = newScriptedClient(t, "* 1 FETCH (UID 7 FLAGS (\\Seen) TAG no [SERVERBUG] Cannot read message\r\n")
	_, err = client.Fetch(imap.SeqSetNum(1), options).Collect()
	var imapErr *imap.Error
	if !errors.As(err, &imapErr) || imapErr.Type != imap.StatusResponseTypeNo || imapErr.Text != "Cannot read message" {
		t.Errorf("Fetch() = %v, want the server's NO status", err)
	}

	client = newScriptedClient(t, "* 1 FETCH (UID 7 X-UNKNOWN 1)\r\nTAG OK FETCH completed\r\n")
	_, err = client.Fetch(imap.SeqSetNum(1), options).Collect()
	if err == nil || !strings.Contains(err.Error(), `unsupported msg-att name: "X-UNKNOWN"`) {
		t.Errorf("Fetch() = %v, want an unsupported msg-att error", err)
	}
}

func TestFetch_missingSPAfterNonEmptyLiteral(t *testing.T) {
	client := newScriptedClient(t, "* 1 FETCH (BODY[] {2}\r\nhiUID 42)\r\nTAG OK FETCH completed\r\n")
	_, err := client.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{{}},
	}).Collect()
	if err == nil {
		t.Errorf("Fetch() = nil, want an error for a missing SP after a non-empty literal")
	}
}

func TestFetch_bodyStructureNonCompliant(t *testing.T) {
	for _, tc := range []struct {
		name, bs string
		check    func(imap.BodyStructure) bool
	}{
		{
			// QQ Mail
			name: "NIL type",
			bs:   `(NIL NIL ("CHARSET" "GB2312") NIL NIL NIL 7 NIL NIL NIL)`,
			check: func(bs imap.BodyStructure) bool {
				sp, ok := bs.(*imap.BodyStructureSinglePart)
				return ok && sp.Type == "" && sp.Subtype == "" && sp.Size == 7 && sp.Params["charset"] == "GB2312"
			},
		},
		{
			name: "NIL subtype",
			bs:   `("TEXT" NIL ("CHARSET" "US-ASCII") NIL NIL "7BIT" 12 1 NIL NIL NIL)`,
			check: func(bs imap.BodyStructure) bool {
				sp, ok := bs.(*imap.BodyStructureSinglePart)
				return ok && sp.Type == "TEXT" && sp.Subtype == "" && sp.Text != nil && sp.Text.NumLines == 1
			},
		},
		{
			// Dovecot omits the envelope, body and lines for message/global
			name: "message/global without envelope",
			bs:   `(("TEXT" "PLAIN" ("CHARSET" "UTF-8") NIL NIL "7BIT" 5 1 NIL NIL NIL NIL)("MESSAGE" "GLOBAL" NIL NIL NIL "7BIT" 100 NIL ("attachment" NIL) NIL NIL) "MIXED" ("BOUNDARY" "b") NIL NIL NIL)`,
			check: func(bs imap.BodyStructure) bool {
				mp, ok := bs.(*imap.BodyStructureMultiPart)
				if !ok || len(mp.Children) != 2 {
					return false
				}
				sp, ok := mp.Children[1].(*imap.BodyStructureSinglePart)
				return ok && strings.EqualFold(sp.Subtype, "global") && sp.MessageRFC822 == nil && sp.Size == 100 && sp.Extended != nil && sp.Extended.Disposition != nil
			},
		},
	} {
		client := newScriptedClient(t, "* 1 FETCH (UID 1 BODYSTRUCTURE "+tc.bs+")\r\nTAG OK FETCH completed\r\n")
		msgs, err := client.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{
			UID:           true,
			BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		}).Collect()
		if err != nil {
			t.Errorf("%v: Fetch() = %v", tc.name, err)
		} else if len(msgs) != 1 || !tc.check(msgs[0].BodyStructure) {
			t.Errorf("%v: BodyStructure = %#v", tc.name, msgs)
		}
	}
}

func TestFetch_envelopeMalformed(t *testing.T) {
	// Envelopes that can't be parsed, in the shapes servers send them: a stray SP
	// inside an address, a missing field, an extra address field, unquoted
	// strings, and an unquoted subject in braces that isn't a literal. Each
	// message still gets its UID and body, with a nil envelope, and the message
	// after it is parsed normally instead of the FETCH failing and the
	// connection closing.
	const body = "Subject: hi\r\n\r\nhello"
	good := `(NIL "next" (("Ann" NIL "ann" "example.org")) NIL NIL NIL NIL NIL NIL "<m@example.org>")`
	for _, envelope := range []string{
		`(NIL "hi" (("Bob"  NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL "<x@example.org>")`,
		`(NIL "hi" (("Bob" NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL)`,
		`(NIL "hi" NIL NIL NIL (("Bob" NIL "bob" "example.org" "Hx")) NIL NIL NIL "<x@example.org>")`,
		`(NIL "a ) b" (("Bob" NIL bob example.org)) NIL NIL NIL NIL NIL NIL NIL)`,
		`(NIL draft (("Bob" NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL "<x@example.org>")`,
		`(NIL {draft} (("Bob" NIL "bob" "example.org")) NIL NIL NIL NIL NIL NIL "<x@example.org>")`,
	} {
		clientConn, serverConn := net.Pipe()
		client := imapclient.New(clientConn, nil)

		go func() {
			serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
			if _, err := bufio.NewReader(serverConn).ReadString('\n'); err != nil {
				return
			}
			serverConn.Write([]byte("* 1 FETCH (UID 1 ENVELOPE " + envelope + " BODY[] {" + strconv.Itoa(len(body)) + "}\r\n" + body + ")\r\n" +
				"* 2 FETCH (UID 2 ENVELOPE " + good + " BODY[] {" + strconv.Itoa(len(body)) + "}\r\n" + body + ")\r\n" +
				"T1 OK done\r\n"))
		}()

		options := &imap.FetchOptions{Envelope: true, BodySection: []*imap.FetchItemBodySection{{}}}
		msgs, err := client.Fetch(imap.SeqSetNum(1, 2), options).Collect()
		switch {
		case err != nil:
			t.Errorf("Fetch(ENVELOPE %v) = %v", envelope, err)
		case len(msgs) != 2 || msgs[0].UID != 1 || msgs[1].UID != 2:
			t.Errorf("Fetch(ENVELOPE %v) = %v, want UIDs 1 and 2", envelope, msgs)
		case msgs[0].Envelope != nil:
			t.Errorf("Fetch(ENVELOPE %v) envelope = %+v, want nil", envelope, msgs[0].Envelope)
		case len(msgs[0].BodySection) != 1 || string(msgs[0].BodySection[0].Bytes) != body:
			t.Errorf("Fetch(ENVELOPE %v) body = %v, want the body", envelope, msgs[0].BodySection)
		case msgs[1].Envelope == nil || msgs[1].Envelope.Subject != "next" || msgs[1].Envelope.MessageID != "m@example.org":
			t.Errorf("Fetch(ENVELOPE %v) next envelope = %+v", envelope, msgs[1].Envelope)
		}

		client.Close()
		serverConn.Close()
	}
}

func TestFetch_envelopeLiteralHeaders(t *testing.T) {
	// A literal in an envelope keeps the decoder's literal syntax: a SP before
	// CRLF, a lone LF and a zero-padded size all decode the subject.
	for _, header := range []string{"{2}\r\n", "{2} \r\n", "{2}\n", "{0000000000000000002}\r\n"} {
		clientConn, serverConn := net.Pipe()
		client := imapclient.New(clientConn, nil)

		go func() {
			serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
			if _, err := bufio.NewReader(serverConn).ReadString('\n'); err != nil {
				return
			}
			serverConn.Write([]byte("* 1 FETCH (UID 1 ENVELOPE (NIL " + header + "hi NIL NIL NIL NIL NIL NIL NIL NIL))\r\nT1 OK done\r\n"))
		}()

		msgs, err := client.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{Envelope: true}).Collect()
		if err != nil {
			t.Errorf("Fetch(subject literal %q) = %v", header, err)
		} else if len(msgs) != 1 || msgs[0].Envelope == nil || msgs[0].Envelope.Subject != "hi" {
			t.Errorf("Fetch(subject literal %q) = %+v, want subject hi", header, msgs)
		}

		client.Close()
		serverConn.Close()
	}
}

func TestFetch_envelopeTooLarge(t *testing.T) {
	// A valid envelope larger than the client keeps in memory gives a nil envelope,
	// and the message's body and the next message still arrive.
	const body = "Subject: hi\r\n\r\nhello"
	var to strings.Builder
	for i := 0; i < 26000; i++ {
		to.WriteString(`("Recipient" NIL "user` + strconv.Itoa(i) + `" "example.org")`)
	}
	large := `(NIL "hi" (("Bob" NIL "bob" "example.org")) NIL NIL (` + to.String() + `) NIL NIL NIL "<x@example.org>")`
	if len(large) <= 1<<20 {
		t.Fatalf("test envelope is %d bytes, want more than 1 MiB", len(large))
	}
	good := `(NIL "next" (("Ann" NIL "ann" "example.org")) NIL NIL NIL NIL NIL NIL "<m@example.org>")`

	clientConn, serverConn := net.Pipe()
	client := imapclient.New(clientConn, nil)
	defer client.Close()
	defer serverConn.Close()

	go func() {
		serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
		if _, err := bufio.NewReader(serverConn).ReadString('\n'); err != nil {
			return
		}
		serverConn.Write([]byte("* 1 FETCH (UID 1 ENVELOPE " + large + " BODY[] {" + strconv.Itoa(len(body)) + "}\r\n" + body + ")\r\n" +
			"* 2 FETCH (UID 2 ENVELOPE " + good + " BODY[] {" + strconv.Itoa(len(body)) + "}\r\n" + body + ")\r\n" +
			"T1 OK done\r\n"))
	}()

	options := &imap.FetchOptions{Envelope: true, BodySection: []*imap.FetchItemBodySection{{}}}
	msgs, err := client.Fetch(imap.SeqSetNum(1, 2), options).Collect()
	switch {
	case err != nil:
		t.Fatalf("Fetch() = %v", err)
	case len(msgs) != 2 || msgs[0].UID != 1 || msgs[1].UID != 2:
		t.Fatalf("Fetch() = %v, want UIDs 1 and 2", msgs)
	case msgs[0].Envelope != nil:
		t.Errorf("large envelope = %+v, want nil", msgs[0].Envelope)
	case len(msgs[0].BodySection) != 1 || string(msgs[0].BodySection[0].Bytes) != body:
		t.Errorf("body after the large envelope = %v, want the body", msgs[0].BodySection)
	case msgs[1].Envelope == nil || msgs[1].Envelope.Subject != "next":
		t.Errorf("next envelope = %+v", msgs[1].Envelope)
	}
}

func TestFetch_envelopeBareCR(t *testing.T) {
	// A bare CR in a quoted subject is kept, as readEnvelope reads it, and the
	// next message still arrives.
	good := `(NIL "next" NIL NIL NIL NIL NIL NIL NIL "<m@example.org>")`
	clientConn, serverConn := net.Pipe()
	client := imapclient.New(clientConn, nil)
	defer client.Close()
	defer serverConn.Close()

	go func() {
		serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
		if _, err := bufio.NewReader(serverConn).ReadString('\n'); err != nil {
			return
		}
		serverConn.Write([]byte("* 1 FETCH (UID 1 ENVELOPE (NIL \"a\rb\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n" +
			"* 2 FETCH (UID 2 ENVELOPE " + good + ")\r\n" +
			"T1 OK done\r\n"))
	}()

	msgs, err := client.Fetch(imap.SeqSetNum(1, 2), &imap.FetchOptions{Envelope: true}).Collect()
	switch {
	case err != nil:
		t.Fatalf("Fetch() = %v", err)
	case len(msgs) != 2 || msgs[0].UID != 1 || msgs[1].UID != 2:
		t.Fatalf("Fetch() = %v, want UIDs 1 and 2", msgs)
	case msgs[0].Envelope == nil || msgs[0].Envelope.Subject != "a\rb":
		t.Errorf("envelope with a bare CR = %+v, want subject %q", msgs[0].Envelope, "a\rb")
	case msgs[1].Envelope == nil || msgs[1].Envelope.Subject != "next":
		t.Errorf("next envelope = %+v", msgs[1].Envelope)
	}
}
