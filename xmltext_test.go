package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

// decoded is raw as encoding/xml reads it inside an element: what xmlText must give.
func decoded(raw []byte) (string, bool) {
	d := newXML(bytes.NewReader(append(append([]byte("<a>"), raw...), "</a>"...)))
	if _, err := d.Token(); err != nil {
		return "", false
	}
	return elementText(d)
}

var xmlTextSeeds = []string{
	"", "plain", "a &lt;b&gt; &amp; &apos;c&apos; &quot;d&quot;", "&#65;&#x42;&#x1F600;", "&#X41;", "&#;", "&#x;",
	"&#12a;", "&#x1G;", "&#0;", "&#1;", "&#xD800;", "&#xFFFE;", "&#x110000;", "&#99999999999999999999;", "&#+5;",
	"&#-5;", "&#1_0;", "&nbsp;", "&lt", "&lt x;", "&;", "& amp;", "&amp", "a\rb", "a\r\nb", "a\r\r\nb", "\r", "\n\r",
	"x]]>y", "]]&gt;", "]&#93;]>", "\x01", "\x00", "\xff", "caf\xc3\xa9", "\xef\xbf\xbe", "\t\n", "a&lt;\rb",
	"&#13;&#10;", "&lt;DIDL-Lite xmlns=&quot;x&quot;&gt;&lt;item id=&quot;1&quot;/&gt;&lt;/DIDL-Lite&gt;",
}

// TestXMLText: xmlText reads text as encoding/xml does, refusing what it refuses.
func TestXMLText(t *testing.T) {
	for _, raw := range xmlTextSeeds {
		want, wantOK := decoded([]byte(raw))
		got, ok := xmlText([]byte(raw))
		if ok != wantOK || ok && got != want {
			t.Errorf("%q: %q %v, the decoder %q %v", raw, got, ok, want, wantOK)
		}
	}
}

func FuzzXMLText(f *testing.F) {
	for _, s := range xmlTextSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if bytes.IndexByte(raw, '<') >= 0 {
			return
		}
		want, wantOK := decoded(raw)
		got, ok := xmlText(raw)
		if ok != wantOK || ok && got != want {
			t.Errorf("%q: %q %v, the decoder %q %v", raw, got, ok, want, wantOK)
		}
	})
}

// TestCutTexts: a reply reads the same with its long texts taken out first as by the decoder alone, refused or
// not: a long Result, one too short to cut, one with bad text, a second one, one inside a CDATA section or with a
// comment, one in an attribute, and a reply cut short.
func TestCutTexts(t *testing.T) {
	long := strings.Repeat("&lt;item id=&quot;1&quot;&gt;Title &amp; more&lt;/item&gt;", 40)
	answer := func(inner string) []byte {
		return []byte(envelope + `<u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">` + inner +
			`</u:BrowseResponse></s:Body></s:Envelope>`)
	}
	names := []string{"Result", "NumberReturned", "TotalMatches", "UpdateID"}
	// An instruction first that isn't the XML declaration, in its place: the decoder alone reads it.
	stylesheet := []byte(`<?xml-stylesheet href="x.xsl"?>` +
		string(answer("<Result>" + long + "</Result>"))[len(`<?xml version="1.0"?>`):])
	for name, b := range map[string][]byte{
		"long":         answer("<Result>" + long + "</Result><NumberReturned>40</NumberReturned><UpdateID>7</UpdateID>"),
		"short":        answer("<Result>&lt;x/&gt;</Result><NumberReturned>1</NumberReturned>"),
		"bad entity":   answer("<Result>" + long + "&nbsp;</Result>"),
		"bad char":     answer("<Result>" + long + "\x01</Result>"),
		"crlf":         answer("<Result>" + long + "\r\n\r</Result>"),
		"two":          answer("<Result>" + long + "</Result><Result>" + long + "&bad;</Result>"),
		"second ok":    answer("<Result>" + long + "</Result><Result>" + long + "x</Result>"),
		"deeper":       answer("<X><Result>" + long + "&bad;</Result></X><Result>" + long + "</Result>"),
		"cdata":        answer("<Other><![CDATA[<Result>" + long + "</Result>]]></Other><Result>" + long + "</Result>"),
		"comment":      answer("<Result>" + long + "<!-- c -->" + long + "</Result>"),
		"attribute":    answer(`<Result a="<Result>` + long + `</Result>">x</Result>`),
		"cut short":    answer("<Result>" + long + "</Result>")[:len(envelope)+len(long)/2],
		"outside":      append(answer("<Result>"+long+"</Result>"), []byte("<Result>"+long+"&bad;</Result>")...),
		"before body":  []byte(strings.Replace(string(answer("<Result>"+long+"</Result>")), "<s:Body>", "<s:Header><Result>"+long+"&bad;</Result></s:Header><s:Body>", 1)),
		"no long text": answer("<NumberReturned>3</NumberReturned>"),
		"pi":           answer("<?note <Result>" + long + " & more</Result> ?><Result>ok</Result>"),
		"pi, read":     answer("<?note <Result>" + long + "</Result> ?><Result>" + long + "</Result>"),
		"pi at the start": []byte(`<?xml-stylesheet <Result>` + long + ` & more</Result> ?>` +
			string(answer("<Result>ok</Result>"))),
		"declaration": []byte(`<?xml version="1.0" <Result>` + long + ` & more</Result> ?>` +
			string(answer("<Result>ok</Result>"))[len(`<?xml version="1.0"?>`):]),
		"directive":  answer("<!X <Result>" + long + " & more</Result>><Result>ok</Result>"),
		"stylesheet": stylesheet,
	} {
		want, wantOK := readReply(b, "Browse", "ContentDirectory", names, 1<<30)
		got, ok := soapReply(b, "Browse", "ContentDirectory", names)
		if ok != wantOK || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v, the decoder alone %q %v", name, got, ok, want, wantOK)
		}
	}
	if _, cut := cutTexts(answer("<Result>"+long+"</Result>"), names, cutFrom); len(cut) != 1 {
		t.Errorf("a long Result: %d texts taken out, want 1", len(cut))
	}
	if _, cut := cutTexts(stylesheet, names, cutFrom); len(cut) != 0 {
		t.Errorf("after a stylesheet instruction: %d texts taken out, want none", len(cut))
	}
}

// FuzzReply: any reply reads the same with every argument's text taken out first (from 1 byte) as by the decoder
// alone.
func FuzzReply(f *testing.F) {
	for _, inner := range []string{"<Result>&lt;x/&gt;</Result><NumberReturned>1</NumberReturned>",
		"<Result>a&nbsp;</Result>", "<Result>x</Result><Result>&bad;</Result>", "<X><Result>&bad;</Result></X>",
		"<Other><![CDATA[<Result>x</Result>]]></Other>", "<Result>a<!-- c -->b</Result>", "<Result>a\r\nb</Result>",
		"<?pi <Result>a & b</Result> ?><Result>x</Result>", "<!X <Result>a & b</Result>><Result>x</Result>"} {
		f.Add([]byte(envelope + `<u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">` + inner +
			`</u:BrowseResponse></s:Body></s:Envelope>`))
	}
	f.Add([]byte(`<?xml-stylesheet <Result>a & b</Result> ?>` + envelope + `<u:BrowseResponse ` +
		`xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>x</Result></u:BrowseResponse></s:Body></s:Envelope>`))
	names := []string{"Result", "NumberReturned", "TotalMatches", "UpdateID"}
	f.Fuzz(func(t *testing.T, b []byte) {
		want, wantOK := readReply(b, "Browse", "ContentDirectory", names, 1<<30)
		got, ok := readReply(b, "Browse", "ContentDirectory", names, 1)
		if ok != wantOK || !slices.Equal(got, want) {
			t.Errorf("%q: %q %v, the decoder alone %q %v", b, got, ok, want, wantOK)
		}
	})
}

// TestPlainMarkup: only the XML declaration may come first, then elements alone.
func TestPlainMarkup(t *testing.T) {
	for b, want := range map[string]bool{
		`<s:Envelope><a>x</a></s:Envelope>`:             true,
		`<?xml version="1.0"?><s:Envelope/>`:            true,
		"<?xml\tversion=\"1.0\"?>\r\n<s:Envelope/>":     true,
		`<?xml?><s:Envelope/>`:                          true,
		`<?xml-stylesheet href="x.xsl"?><s:Envelope/>`:  false,
		`<?xmlfoo?><s:Envelope/>`:                       false,
		`<?xml version="1.0"?><?pi x?><s:Envelope/>`:    false,
		`<?xml version="1.0" <a>?><s:Envelope/>`:        false,
		`<s:Envelope><?pi?></s:Envelope>`:               false,
		`<s:Envelope><!-- c --></s:Envelope>`:           false,
		`<s:Envelope><a><![CDATA[x]]></a></s:Envelope>`: false,
		` <?xml version="1.0"?><s:Envelope/>`:           false,
	} {
		if got := plainMarkup([]byte(b)); got != want {
			t.Errorf("%q: %v, want %v", b, got, want)
		}
	}
}

// TestXMLDepth: a document reads to maxDepth elements inside each other, and stops at the first past it.
func TestXMLDepth(t *testing.T) {
	for depth, want := range map[int]error{maxDepth: io.EOF, maxDepth + 1: errTooDeep} {
		d := newXML(strings.NewReader(strings.Repeat("<a>", depth) + strings.Repeat("</a>", depth)))
		var err error
		for err == nil {
			_, err = d.Token()
		}
		if err != want {
			t.Errorf("%d deep: %v, want %v", depth, err, want)
		}
	}
}

// TestLabel: a title past maxLabel is cut at a character's start; a shorter one is kept whole.
func TestLabel(t *testing.T) {
	for _, s := range []string{"Kind of Blue", strings.Repeat("a", maxLabel), "a" + strings.Repeat("é", maxLabel)} {
		d := newXML(strings.NewReader("<t>" + s + "</t>"))
		if _, err := d.Token(); err != nil {
			t.Fatal(err)
		}
		got := label(d)
		if len(got) > maxLabel || !utf8.ValidString(got) || !strings.HasPrefix(s, got) || len(s) <= maxLabel && got != s {
			t.Errorf("%d bytes: %d bytes back", len(s), len(got))
		}
		if len(s) > maxLabel && unsafe.StringData(short(s)) == unsafe.StringData(s) {
			t.Errorf("%d bytes: all kept in memory", len(s))
		}
	}
}

// TestEscAsXML: esc's way around xml.EscapeText for plain text gives what it gives.
func TestEscAsXML(t *testing.T) {
	for _, s := range []string{"", "Living Room", "Tom & Jerry", `a "b" 'c'`, "<x>", "tab\there", "line\nbreak", "é", "~", "\x7f", "\x00"} {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		if got := esc(s); got != b.String() {
			t.Errorf("esc(%q) = %q, want %q", s, got, b.String())
		}
	}
}
