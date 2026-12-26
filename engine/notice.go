package engine

import "fmt"

// NoticeKind names an anomaly found in a message.
type NoticeKind string

// The kinds of notices. Those for which [NoticeKind.Framing] is true mean that
// another parser may place the end of the message elsewhere.
const (
	// NoticeBareLF is a line that ends with LF alone.
	NoticeBareLF NoticeKind = "bare-lf"
	// NoticeBareCR is a CR that no LF follows.
	NoticeBareCR NoticeKind = "bare-cr"
	// NoticeNUL is a NUL byte in the head.
	NoticeNUL NoticeKind = "nul"
	// NoticeLeadingBlankLine is an empty line before the start line.
	NoticeLeadingBlankLine NoticeKind = "leading-blank-line"
	// NoticeStartLine is a request or status line that does not have its three
	// parts separated by one space.
	NoticeStartLine NoticeKind = "malformed-start-line"
	// NoticeNoHost is a request without a Host header, nor :authority in HTTP/2.
	NoticeNoHost NoticeKind = "no-host"
	// NoticeSeveralHosts is a request with more than one Host header.
	NoticeSeveralHosts NoticeKind = "several-hosts"
	// NoticeNoColon is a header line without a colon.
	NoticeNoColon NoticeKind = "header-without-colon"
	// NoticeEmptyName is a header line that starts with its colon.
	NoticeEmptyName NoticeKind = "empty-header-name"
	// NoticeInvalidName is a header name with a character the protocol forbids.
	NoticeInvalidName NoticeKind = "invalid-header-name"
	// NoticeSpaceBeforeColon is a header with a blank between its name and colon.
	NoticeSpaceBeforeColon NoticeKind = "space-before-colon"
	// NoticeLineBreak is a CR or a LF in a field of HTTP/2. Written in HTTP/1.1, it
	// would end the header.
	NoticeLineBreak NoticeKind = "line-break-in-field"
	// NoticePseudoHeader is a pseudo-header of HTTP/2 that is missing, repeated,
	// unknown, or after a field.
	NoticePseudoHeader NoticeKind = "pseudo-header"
	// NoticeConnectionField is a field that HTTP/2 forbids, such as
	// Transfer-Encoding.
	NoticeConnectionField NoticeKind = "connection-field"
	// NoticeFolded is a header that continues on the next line.
	NoticeFolded NoticeKind = "folded-header"
	// NoticeIncomplete is a message whose head or chunks stop before their end.
	NoticeIncomplete NoticeKind = "incomplete"
	// NoticeUnlisted is a header past [MaxHeaders], or past what is listed for a
	// connection. It is in the bytes, and [Message.Lookup] finds it.
	NoticeUnlisted NoticeKind = "unlisted-headers"
	// NoticeUnread is what follows [MaxRequests] requests.
	NoticeUnread NoticeKind = "unread-requests"

	// NoticeLengthMismatch is a declared length that differs from the body.
	NoticeLengthMismatch NoticeKind = "length-mismatch"
	// NoticeInvalidLength is a Content-Length that is not a number.
	NoticeInvalidLength NoticeKind = "invalid-content-length"
	// NoticeAmbiguousFraming is a message whose end depends on the parser: both a
	// length and chunks, several lengths, an obfuscated or unknown
	// Transfer-Encoding, one that does not end a request.
	NoticeAmbiguousFraming NoticeKind = "ambiguous-framing"
	// NoticeInvalidChunk is a chunked body that breaks the format. What follows
	// cannot be delimited and is counted in the body.
	NoticeInvalidChunk NoticeKind = "invalid-chunk"
)

// Framing reports whether the notice puts the end of the message in doubt.
func (k NoticeKind) Framing() bool {
	switch k {
	case NoticeLengthMismatch, NoticeInvalidLength, NoticeAmbiguousFraming, NoticeInvalidChunk:
		return true
	}
	return false
}

// A Notice is a remark on a message. It informs and never blocks a send. A
// message has at most one notice of each kind, so that a hostile peer cannot
// grow the list.
type Notice struct {
	Kind NoticeKind
	// Offset is where the first occurrence is, in the bytes of the message, or in
	// its listing for HTTP/2.
	Offset int
	// Count is the number of occurrences.
	Count int
	// Detail describes the first occurrence. It quotes no header value except
	// those that frame the message.
	Detail string
}

// String returns the notice on one line.
func (n Notice) String() string {
	s := fmt.Sprintf("%s at offset %d: %s", n.Kind, n.Offset, n.Detail)
	if n.Count > 1 {
		s += fmt.Sprintf(" (%d times)", n.Count)
	}
	return s
}

// notices collects the notices of one message, one per kind. A nil pointer
// drops them, for bytes read a second time.
type notices []Notice

func (ns *notices) add(kind NoticeKind, offset int, format string, args ...any) {
	if ns == nil {
		return
	}
	for i := range *ns {
		if (*ns)[i].Kind == kind {
			(*ns)[i].Count++
			return
		}
	}
	*ns = append(*ns, Notice{Kind: kind, Offset: offset, Count: 1, Detail: fmt.Sprintf(format, args...)})
}

func (ns notices) framing() bool {
	for _, n := range ns {
		if n.Kind.Framing() {
			return true
		}
	}
	return false
}
