package fastjson

import (
	"encoding/json"
	"strings"
	"testing"
)

// The same JSON text must get the same verdict from Validate and Parser:
// literal control characters and malformed escape sequences are rejected by
// both entry points.
func TestRegressionValidateParseSameGrammar(t *testing.T) {
	invalid := []string{
		"{\"a\":\"x\x01y\"}",
		"{\"a\":\"x\x0by\"}",
		"\"foo\nbar\"",
		"\"f\x00o\"",
		`"fo\u"`,
		`"foo\ubarz2134"`,
		`"foo\qw"`,
		`{"f\x00oo": 3}`,
		`{"foo\WW": 4}`,
		`"\uz"`,
	}
	for _, s := range invalid {
		if err := Validate(s); err == nil {
			t.Errorf("Validate unexpectedly accepted invalid JSON %q", s)
		}
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse unexpectedly accepted invalid JSON %q", s)
		}
		var sc Scanner
		sc.Init(s)
		if sc.Next() {
			t.Errorf("Scanner unexpectedly accepted invalid JSON %q", s)
		}
	}

	valid := []string{
		`"foobar"`,
		`"\"\n\t\\\/\b\f\r"`,
		`{"fo\no": "bar", "x": [1, 2, 3]}`,
		`{"\u0001\u000b": "ok"}`,
		"\"\xe2\x80\xa8\xe2\x80\xa9\"",
	}
	for _, s := range valid {
		if err := Validate(s); err != nil {
			t.Errorf("Validate rejected valid JSON %q: %s", s, err)
		}
		if _, err := Parse(s); err != nil {
			t.Errorf("Parse rejected valid JSON %q: %s", s, err)
		}
	}
}

// Serializing a parsed string after reading its type must produce valid JSON
// with JSON escape sequences only. Control characters decoded from \uXXXX
// escapes must be re-escaped as \u00XX, never as Go-style \xNN or \v.
func TestRegressionStringMarshalIsValidJSON(t *testing.T) {
	controlInputs := []string{
		`{"a":"\u0000"}`,
		`{"a":"\u0001"}`,
		`{"a":"\u0007"}`,
		`{"a":"\u000b"}`,
		`{"a":"\u001f"}`,
		`["\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\b\t\n\f\r\u000b\u000e\u001f"]`,
		`{"k":"a\"b\\c\u0001d"}`,
	}
	for _, in := range controlInputs {
		v, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q) error: %s", in, err)
		}

		// Reading the type and the decoded bytes must not corrupt the value.
		if v.Type() != TypeObject && v.Type() != TypeArray {
			t.Fatalf("unexpected root type %s for %q", v.Type(), in)
		}

		out := v.String()
		if err := Validate(out); err != nil {
			t.Fatalf("marshaled output %q fails Validate: %s (input %q)", out, err, in)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("marshaled output %q is not valid JSON (input %q)", out, in)
		}
		if strings.Contains(out, `\x`) || strings.Contains(out, `\v`) {
			t.Fatalf("marshaled output %q contains Go-style escapes (input %q)", out, in)
		}

		// Re-parsing the output must recover the same decoded data.
		v2, err := Parse(out)
		if err != nil {
			t.Fatalf("re-Parse(%q) error: %s", out, err)
		}
		out2 := v2.String()
		if out2 != out {
			t.Fatalf("marshal not stable after re-parse:\nfirst:  %q\nsecond: %q", out, out2)
		}
	}

	// Exact incident from the report: \u0001 and \u000b used to come back as
	// "\x01" and "\v", which no JSON parser accepts.
	for _, tc := range []struct {
		in       string
		wantRune rune
	}{
		{`{"a":"\u0001"}`, 0x01},
		{`{"a":"\u000b"}`, 0x0b},
	} {
		v, err := Parse(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		leaf := v.Get("a")
		if leaf.Type() != TypeString {
			t.Fatalf("unexpected leaf type %s", leaf.Type())
		}
		got := string(leaf.GetStringBytes())
		if got != string(tc.wantRune) {
			t.Fatalf("decoded value for %q = %q; want %q", tc.in, got, string(tc.wantRune))
		}
		out := leaf.String()
		var decoded string
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Fatalf("leaf marshal %q is not valid JSON: %s", out, err)
		}
		if decoded != string(tc.wantRune) {
			t.Fatalf("round-trip value = %q; want %q", decoded, string(tc.wantRune))
		}
		if !strings.Contains(out, `\u00`) {
			t.Fatalf("expected JSON \\u00XX escape in %q", out)
		}
	}
}

// Strings created through Arena (Go-native strings) must be escaped with the
// same JSON-correct escaper.
func TestRegressionArenaControlString(t *testing.T) {
	var a Arena
	s := a.NewString("a\x01b\x0bc")
	out := s.String()
	if !json.Valid([]byte(out)) {
		t.Fatalf("Arena string marshal %q is not valid JSON", out)
	}
	var got string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal Arena output: %s", err)
	}
	if got != "a\x01b\x0bc" {
		t.Fatalf("Arena round-trip = %q; want %q", got, "a\x01b\x0bc")
	}
	a.Reset()
}

// Object keys keep their raw parsed representation; lookup, Set and Del share
// one non-destructive key-resolution path, so the result does not depend on
// which accessor ran first.
func TestRegressionObjectEscapedKeyLifecycle(t *testing.T) {
	var p Parser
	v, err := p.Parse(`{"fo\no": "bar", "x": [1, 2, 3]}`)
	if err != nil {
		t.Fatal(err)
	}
	o, err := v.Object()
	if err != nil {
		t.Fatal(err)
	}

	// Reading the escaped key through Get and Visit must decode on the fly
	// without rewriting the stored raw key.
	if got := o.Get("fo\no"); got == nil || got.String() != `"bar"` {
		t.Fatalf("Get decoded escaped key failed: %#v", got)
	}
	var visited []string
	o.Visit(func(k []byte, _ *Value) {
		visited = append(visited, string(k))
	})
	if len(visited) != 2 || visited[0] != "fo\no" || visited[1] != "x" {
		t.Fatalf("Visit keys = %q; want [fo<NL>o x]", visited)
	}
	if o.kvs[0].k != `fo\no` || !o.kvs[0].raw {
		t.Fatalf("raw key was rewritten: k=%q raw=%v", o.kvs[0].k, o.kvs[0].raw)
	}
	if !strings.Contains(o.String(), `"fo\no"`) {
		t.Fatalf("raw escaped key not preserved in marshal: %s", o.String())
	}

	// Set used to unconditionally rewrite every key. It must not touch the
	// existing raw key and must upsert the matching decoded entry.
	o.Set("new_key", MustParse(`{"foo":[1,2,3]}`))
	if o.kvs[0].k != `fo\no` {
		t.Fatalf("Set rewrote existing raw key: %q", o.kvs[0].k)
	}
	if o.Len() != 3 {
		t.Fatalf("Len after Set = %d; want 3", o.Len())
	}

	// Del with the decoded key must remove the escaped entry regardless of
	// the Get/Visit/Set calls that ran before it.
	o.Del("fo\no")
	if o.Len() != 2 {
		t.Fatalf("Len after Del = %d; want 2", o.Len())
	}
	want := `{"x":[1,2,3],"new_key":{"foo":[1,2,3]}}`
	if got := o.String(); got != want {
		t.Fatalf("object after Del = %q; want %q", got, want)
	}

	// Del on a fresh object with the same operation order works too.
	v2, err := p.Parse(`{"fo\no": "bar"}`)
	if err != nil {
		t.Fatal(err)
	}
	o2, _ := v2.Object()
	o2.Set("z", MustParse(`1`))
	o2.Del("fo\no")
	if o2.Len() != 1 || o2.String() != `{"z":1}` {
		t.Fatalf("fresh object lifecycle wrong: len=%d str=%s", o2.Len(), o2.String())
	}
}

// Set against a parsed escaped key upserts the same logical entry instead of
// adding a duplicate, and Set keys containing control chars marshal as valid
// JSON.
func TestRegressionObjectSetDelSharedMatching(t *testing.T) {
	var p Parser
	v, err := p.Parse(`{"a\nb": 1}`)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := v.Object()

	o.Set("a\nb", MustParse(`2`))
	if o.Len() != 1 {
		t.Fatalf("Set did not upsert escaped key; Len=%d", o.Len())
	}
	if got := o.Get("a\nb"); got == nil || got.GetInt() != 2 {
		t.Fatalf("upserted value not readable: %#v", got)
	}

	o.Del("a\nb")
	if o.Len() != 0 {
		t.Fatalf("Del decoded key failed; Len=%d", o.Len())
	}

	// A Set-added key with a control character must be escaped to valid JSON.
	o.Set("a\x01b", MustParse(`1`))
	out := o.String()
	if !json.Valid([]byte(out)) {
		t.Fatalf("object with control key marshaled invalid JSON: %q", out)
	}
	var m map[string]int
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("unmarshal control-key object: %s", err)
	}
	if m["a\x01b"] != 1 {
		t.Fatalf("control key round-trip mismatch: %#v", m)
	}
	o.Del("a\x01b")
	if o.Len() != 0 {
		t.Fatalf("Del control key failed; Len=%d", o.Len())
	}
}

// Repeated Parse on a reused Parser must reset the decoded caches and keep
// values from the previous parse unusable-as-expected without cross-contamination.
func TestRegressionParserReuseCaches(t *testing.T) {
	var p Parser
	v1, err := p.Parse(`{"a":"\u0001"}`)
	if err != nil {
		t.Fatal(err)
	}
	_ = v1.Get("a").Type()
	if out := v1.String(); !json.Valid([]byte(out)) {
		t.Fatalf("first parse output invalid: %q", out)
	}
	v2, err := p.Parse(`{"a":"plain"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(v2.GetStringBytes("a")); got != "plain" {
		t.Fatalf("reused parser returned stale value %q", got)
	}
	if out := v2.String(); out != `{"a":"plain"}` {
		t.Fatalf("reused parser marshal = %q", out)
	}
}
