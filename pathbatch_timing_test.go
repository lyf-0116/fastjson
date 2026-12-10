package fastjson

import "testing"

func benchPathRoots(b *testing.B, n int) ([]*Value, []*Parser) {
	b.Helper()
	roots := make([]*Value, n)
	parsers := make([]*Parser, n)
	for i := 0; i < n; i++ {
		p := &Parser{}
		root, err := p.ParseBytes(gateLog(i))
		if err != nil {
			b.Fatal(err)
		}
		parsers[i] = p
		roots[i] = root
	}
	return roots, parsers
}

// BenchmarkPathBatchExtractor measures the shared batch traversal on
// already-parsed documents (the extraction segment only).
func BenchmarkPathBatchExtractor(b *testing.B) {
	roots, _ := benchPathRoots(b, 256)
	extractor := NewPathExtractor(MustNewPathBatch(gatePathExprs))
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		gateSinkResults = extractor.Extract(roots[n%len(roots)])
	}
}

// BenchmarkPathGetLoop measures the existing per-path Value.Get loop on the
// same pre-parsed documents.
func BenchmarkPathGetLoop(b *testing.B) {
	roots, _ := benchPathRoots(b, 256)
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		root := roots[n%len(roots)]
		for _, segs := range gatePathSegs {
			gateSinkValue = root.Get(segs...)
		}
	}
}

// BenchmarkPathBatchEndToEnd measures parse-once plus batch extraction with
// a reused Parser and Extractor, the recommended 100k-log pipeline shape.
func BenchmarkPathBatchEndToEnd(b *testing.B) {
	corpus := loadGateCorpus()
	var parser Parser
	extractor := NewPathExtractor(MustNewPathBatch(gatePathExprs))
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		root, err := parser.ParseBytes(corpus[n%len(corpus)])
		if err != nil {
			b.Fatal(err)
		}
		gateSinkResults = extractor.Extract(root)
	}
}

// BenchmarkPathLegacyOneLiner measures the described baseline: ten separate
// single-path package calls per log, each parsing the document again.
func BenchmarkPathLegacyOneLiner(b *testing.B) {
	corpus := loadGateCorpus()
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		data := corpus[n%len(corpus)]
		for _, segs := range gatePathSegs {
			gateSinkString = GetString(data, segs...)
		}
	}
}
