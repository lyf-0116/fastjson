package fastjson

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
)

// gatePathExprs is the fixed ten-path workload used by the 100k acceptance
// gate and the benchmarks. It covers shallow regular keys, dot nesting,
// array indexes and keys carrying dots, slashes and spaces.
var gatePathExprs = []string{
	"ts",
	"level",
	"service",
	"request.method",
	"request.path",
	"request.user.name",
	"events[0].type",
	"tags[1]",
	`meta["x-trace-id"]`,
	`labels["a.b/c d"]`,
}

var gatePathSegs = mustParsePathList(gatePathExprs)

func mustParsePathList(exprs []string) [][]string {
	segs := make([][]string, len(exprs))
	for i, expr := range exprs {
		parsed, err := ParsePath(expr)
		if err != nil {
			panic(err)
		}
		segs[i] = parsed
	}
	return segs
}

// gateLog builds one deterministic gateway-style log. The number of unrelated
// filler keys varies with i so that key-scan positions are spread out, and a
// deterministic subset of target branches is omitted to exercise nil paths.
func gateLog(i int) []byte {
	rng := rand.New(rand.NewSource(int64(i)*1000003 + 17))
	rootFiller := i % 32
	reqFiller := i % 16
	userFiller := i % 10
	metaFiller := i % 8
	labelFiller := i % 8
	sparse := i%11 == 0

	var root []string
	for k := 0; k < rootFiller; k++ {
		root = append(root, fmt.Sprintf(`"f%02d":"pad-%d-%d"`, k, i, k))
	}
	root = append(root, fmt.Sprintf(`"ts":"2026-12-11T00:%02d:%02d.%03d+08:00"`, i%60, i%60, i%1000))
	root = append(root, fmt.Sprintf(`"level":%q`, []string{"info", "warn", "error"}[i%3]))
	root = append(root, `"service":"gateway"`)

	var request []string
	for k := 0; k < reqFiller; k++ {
		request = append(request, fmt.Sprintf(`"rf%02d":%d`, k, k))
	}
	if !sparse || rng.Intn(2) == 0 {
		request = append(request, `"method":"POST"`)
	}
	request = append(request, fmt.Sprintf(`"path":"/api/v1/orders/%d/items"`, i))

	var user []string
	for k := 0; k < userFiller; k++ {
		user = append(user, fmt.Sprintf(`"uf%02d":%d`, k, k))
	}
	if !sparse || rng.Intn(2) == 0 {
		user = append(user, fmt.Sprintf(`"name":"user-%d"`, i))
	}
	user = append(user, `"roles":["admin","ops"]`)
	request = append(request, `"user":{`+strings.Join(user, ",")+`}`)
	request = append(request, `"headers":{"X-Real-IP":"10.0.0.1"}`)
	root = append(root, `"request":{`+strings.Join(request, ",")+`}`)

	root = append(root, `"events":[{"type":"request_start","at":`+fmt.Sprint(i)+`},{"type":"auth_ok"}]`)
	root = append(root, `"tags":["http","v2","prod","cn-east"]`)

	var meta []string
	for k := 0; k < metaFiller; k++ {
		meta = append(meta, fmt.Sprintf(`"mf%02d":%d`, k, k))
	}
	if !sparse || rng.Intn(2) == 0 {
		meta = append(meta, fmt.Sprintf(`"x-trace-id":"tr-%08d"`, i))
	}
	meta = append(meta, `"region":"cn-east"`)
	root = append(root, `"meta":{`+strings.Join(meta, ",")+`}`)

	var labels []string
	for k := 0; k < labelFiller; k++ {
		labels = append(labels, fmt.Sprintf(`"lf%02d":%d`, k, k))
	}
	if !sparse || rng.Intn(2) == 0 {
		labels = append(labels, fmt.Sprintf(`"a.b/c d":"label-value-%d"`, i))
	}
	labels = append(labels, `"with space":"yes"`)
	root = append(root, `"labels":{`+strings.Join(labels, ",")+`}`)

	return []byte(`{` + strings.Join(root, ",") + `}`)
}

var gateCorpusOnce sync.Once
var gateCorpus [][]byte

// gateCorpus builds the 100k-log workload once per test binary.
func loadGateCorpus() [][]byte {
	gateCorpusOnce.Do(func() {
		gateCorpus = make([][]byte, 100000)
		for i := range gateCorpus {
			gateCorpus[i] = gateLog(i)
		}
	})
	return gateCorpus
}

// sameResolvedValue compares batch output with the per-path Get result using
// pointer identity when possible and canonical JSON otherwise.
func sameResolvedValue(got, want *Value) bool {
	if got == nil || want == nil {
		return got == want
	}
	if got == want {
		return true
	}
	return string(got.MarshalTo(nil)) == string(want.MarshalTo(nil))
}

func TestParsePathGrammar(t *testing.T) {
	cases := []struct {
		expr string
		want []string
	}{
		{"ts", []string{"ts"}},
		{"request.method", []string{"request", "method"}},
		{"a.b.c", []string{"a", "b", "c"}},
		{"events[0].type", []string{"events", "0", "type"}},
		{"tags[1]", []string{"tags", "1"}},
		{`meta["x-trace-id"]`, []string{"meta", "x-trace-id"}},
		{`labels['a.b/c d']`, []string{"labels", "a.b/c d"}},
		{`obj[bare-key]`, []string{"obj", "bare-key"}},
		{`$.a.b[0]["k w"]`, []string{"a", "b", "0", "k w"}},
		{"a.b.", []string{"a", "b"}},
		{`k["quote\"q\\x"]`, []string{`k`, "quote\"q\\x"}},
		{`u["\u00e9\uD83D\uDE00"]`, []string{"u", "é😀"}},
		{"[0]", []string{"0"}},
	}
	for _, tc := range cases {
		got, err := ParsePath(tc.expr)
		if err != nil {
			t.Errorf("ParsePath(%q) unexpected error: %v", tc.expr, err)
			continue
		}
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("ParsePath(%q) = %#v, want %#v", tc.expr, got, tc.want)
		}
	}

	bad := []string{`meta["unclosed`, `meta[`, `a["x]`, `k["\u12"]`}
	for _, expr := range bad {
		if _, err := ParsePath(expr); err == nil {
			t.Errorf("ParsePath(%q) expected error", expr)
		}
		if _, err := NewPathBatch([]string{expr}); err == nil {
			t.Errorf("NewPathBatch(%q) expected error", expr)
		}
	}
}

const trickyLog = `{
  "plain": "ok",
  "emptyObj": {},
  "emptyArr": [],
  "nullField": null,
  "num": 42,
  "bool": true,
  "a.b": "dot-key",
  "k with space": "space-key",
  "quote\"key": "quote-value",
  "back\\slash": "bs-value",
  "unicode-é": "é-value",
  "emoji-😀": "emoji-value",
  "escaped.dot": "raw-escape-key",
  "arr": [
    {"id": 0, "name": "zero"},
    {"id": 1, "name": "one", "deep": {"x": [10, 20]}},
    "scalar-item"
  ],
  "dup": "first",
  "dup": "second",
  "deep": {"l1": {"l2": {"l3": {"value": "deep-value"}}}}
}`

func TestPathBatchMatchesGetOnTrickyDocument(t *testing.T) {
	var p Parser
	root, err := p.ParseBytes([]byte(trickyLog))
	if err != nil {
		t.Fatalf("parse tricky log: %v", err)
	}

	exprs := []string{
		"plain",
		"emptyObj",
		"emptyArr",
		"nullField",
		"nullField.child",
		"num",
		"bool",
		`a.b`,
		`k with space`,
		`["quote\"key"]`,
		`["back\\slash"]`,
		`unicode-é`,
		`emoji-😀`,
		`["escaped.dot"]`,
		"arr[0].name",
		"arr[1].deep.x[1]",
		"arr[2]",
		"arr[3]",
		"arr[-1]",
		"arr[bad]",
		"dup",
		"deep.l1.l2.l3.value",
		"deep.l1.l2.l3.missing",
		"deep.l1.missing.late",
		"missing.top",
		"plain.child",
		"num.child",
		"emptyObj.child",
	}
	batch := MustNewPathBatch(exprs)
	extractor := NewPathExtractor(batch)
	got := extractor.Extract(root)

	for i, expr := range exprs {
		segs, err := ParsePath(expr)
		if err != nil {
			t.Fatalf("ParsePath(%q): %v", expr, err)
		}
		want := root.Get(segs...)
		if !sameResolvedValue(got[i], want) {
			t.Errorf("path %d %q: batch=%v Get=%v", i, expr, got[i], want)
		}
		if (got[i] == nil) != (want == nil) {
			t.Errorf("path %q nil mismatch: batch=%v get=%v", expr, got[i], want)
		}
	}

	// Explicit existence convention: a present JSON null is a non-nil Value
	// of type Null; only an unresolved path yields nil.
	if v := batch.Get(root)[3]; v == nil || v.Type() != TypeNull {
		t.Fatalf("nullField should resolve to TypeNull value, got %v", v)
	}
	if v := batch.Get(root)[4]; v != nil {
		t.Fatalf("nullField.child must be nil, got %v", v)
	}
	// Duplicate object keys follow the same first-match rule as Object.Get.
	if v := batch.Get(root)[20]; v == nil || string(v.GetStringBytes()) != "first" {
		t.Fatalf("duplicate key must resolve to first entry, got %v", v)
	}

	// GetPaths slice convenience and error propagation.
	results, err := root.GetPaths(exprs)
	if err != nil || len(results) != len(exprs) {
		t.Fatalf("GetPaths: len=%d err=%v", len(results), err)
	}
	if _, err := root.GetPaths([]string{"ok", `bad["`}); err == nil {
		t.Fatal("GetPaths expected parse error")
	}
}

// deepChainJSON builds a chain of depth segments d0..d(depth-1). When
// missing >= 0, the key d[missing] is replaced by a decoy, so traversal must
// stop with nil at that layer instead of returning the parent.
func deepChainJSON(depth, missing int) []byte {
	var b strings.Builder
	b.WriteByte('{')
	opened := 1
	for d := 0; d < depth; d++ {
		if d == missing {
			b.WriteString(`"decoy":1`)
			for k := 0; k < opened; k++ {
				b.WriteByte('}')
			}
			return []byte(b.String())
		}
		if d < depth-1 {
			fmt.Fprintf(&b, `"d%d":{`, d)
			opened++
		} else {
			fmt.Fprintf(&b, `"d%d":"deep-leaf-value"`, d)
		}
	}
	for k := 0; k < opened; k++ {
		b.WriteByte('}')
	}
	return []byte(b.String())
}

func TestPathBatchDeepMissingAtEveryLayer(t *testing.T) {
	for depth := 1; depth <= 20; depth++ {
		exprParts := make([]string, depth)
		for d := range exprParts {
			exprParts[d] = fmt.Sprintf("d%d", d)
		}
		expr := strings.Join(exprParts, ".")
		segs, err := ParsePath(expr)
		if err != nil {
			t.Fatal(err)
		}
		batch := MustNewPathBatch([]string{expr})

		// Fully present chain resolves to the leaf at every depth, including 20.
		var p Parser
		root, err := p.ParseBytes(deepChainJSON(depth, -1))
		if err != nil {
			t.Fatalf("depth %d present parse: %v", depth, err)
		}
		got := batch.Get(root)[0]
		want := root.Get(segs...)
		if !sameResolvedValue(got, want) || got == nil || string(got.GetStringBytes()) != "deep-leaf-value" {
			t.Fatalf("depth %d present: got=%v want=%v", depth, got, want)
		}

		// A missing layer at every position must yield "not found" (nil),
		// never the parent object's content.
		for missing := 0; missing < depth; missing++ {
			root, err := p.ParseBytes(deepChainJSON(depth, missing))
			if err != nil {
				t.Fatalf("depth %d missing %d parse: %v", depth, missing, err)
			}
			got := batch.Get(root)[0]
			want := root.Get(segs...)
			if got != nil || want != nil {
				t.Fatalf("depth %d missing layer %d: batch=%v Get=%v; want nil", depth, missing, got, want)
			}
			if root.Exists(segs...) {
				t.Fatalf("depth %d missing layer %d: Exists must be false", depth, missing)
			}
		}
	}
}

func TestPathBatchGetIntoReusesBuffer(t *testing.T) {
	var p Parser
	root, err := p.ParseBytes([]byte(`{"a":1,"b":{"c":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	batch := MustNewPathBatch([]string{"a", "b.c", "nope"})
	dst := make([]*Value, 8)
	out := batch.GetInto(root, dst)
	if len(out) != 3 || cap(out) < 8 {
		t.Fatalf("GetInto len=%d cap=%d", len(out), cap(out))
	}
	if out[0] == nil || out[0].GetInt() != 1 || out[1] == nil || out[1].GetInt() != 2 || out[2] != nil {
		t.Fatalf("unexpected results: %v %v %v", out[0], out[1], out[2])
	}
	// Reusing the same buffer must clear stale slots beyond the new length.
	out2 := batch.GetInto(root, out[:1])
	if len(out2) != 3 {
		t.Fatalf("GetInto regrow len=%d", len(out2))
	}
	if out2[0] == nil || out2[1] == nil || out2[2] != nil {
		t.Fatalf("regrown results wrong: %v %v %v", out2[0], out2[1], out2[2])
	}
}

func TestPathBatchSharedAcrossGoroutines(t *testing.T) {
	batch := MustNewPathBatch(gatePathExprs)
	corpus := loadGateCorpus()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			var p Parser
			ex := NewPathExtractor(batch)
			for i := 0; i < 2000; i++ {
				idx := (g*2000 + i) % len(corpus)
				root, err := p.ParseBytes(corpus[idx])
				if err != nil {
					t.Errorf("parse: %v", err)
					return
				}
				res := ex.Extract(root)
				for j, segs := range gatePathSegs {
					if !sameResolvedValue(res[j], root.Get(segs...)) {
						t.Errorf("goroutine %d log %d path %d mismatch", g, idx, j)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
