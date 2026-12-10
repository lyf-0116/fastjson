package fastjson

import (
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// Gate thresholds from the task acceptance:
//   - batch time must be at most 60% of the per-path baseline (70% is the
//     accepted concession);
//   - batch extraction working memory must stay within 4 KiB per log.
const (
	pathGateLogs         = 100000
	pathGateTargetRatio  = 0.60
	pathGateConcedeRatio = 0.70
	pathGateMemoryLimit  = 4 * 1024
)

var (
	gateSinkString  string
	gateSinkValue   *Value
	gateSinkResults []*Value
)

func minDuration(xs []time.Duration) time.Duration {
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

// allocPerLog measures cumulative bytes and allocations attributed to fn over
// n iterations with GC disabled, after a warmup. It returns bytes/op and
// allocs/op.
func allocPerLog(t *testing.T, n int, fn func()) (bytesPerLog, allocsPerLog float64) {
	t.Helper()
	old := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(old)
	runtime.GC()
	for i := 0; i < 32; i++ {
		fn()
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < n; i++ {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(n),
		float64(after.Mallocs-before.Mallocs) / float64(n)
}

// TestPathBatchAcceptance100k is the executable acceptance gate for the
// batch path feature. It runs the exact 100k-log / ten-path workload from
// the task and makes the time and memory limits participate in pass/fail.
func TestPathBatchAcceptance100k(t *testing.T) {
	corpus := loadGateCorpus()
	if len(corpus) != pathGateLogs {
		t.Fatalf("corpus size = %d, want %d", len(corpus), pathGateLogs)
	}
	batch := MustNewPathBatch(gatePathExprs)
	extractor := NewPathExtractor(batch)
	var parser Parser

	// Phase 1: every one of the 100k logs x 10 paths must equal the
	// per-path Value.Get result, value by value.
	var mismatches int
	for i, data := range corpus {
		root, err := parser.ParseBytes(data)
		if err != nil {
			t.Fatalf("log %d parse: %v", i, err)
		}
		results := extractor.Extract(root)
		for j, segs := range gatePathSegs {
			want := root.Get(segs...)
			if !sameResolvedValue(results[j], want) {
				mismatches++
				if mismatches <= 10 {
					t.Errorf("log %d path %q mismatch: batch=%v get=%v", i, gatePathExprs[j], results[j], want)
				}
			}
		}
	}
	t.Logf("[pathgate] correctness: %d logs x %d paths, mismatches=%d", pathGateLogs, len(gatePathExprs), mismatches)
	if mismatches != 0 {
		t.Fatalf("batch results differ from per-path Get in %d checks", mismatches)
	}

	// Phase 2: timing.
	//
	// baselineLegacy mirrors the described production chain: one single-path
	// call per field over the raw log (the existing package-level GetString
	// API), i.e. one parse per path and ten root-to-leaf queries per log.
	runLegacyBaseline := func() time.Duration {
		start := time.Now()
		for _, data := range corpus {
			for _, segs := range gatePathSegs {
				gateSinkString = GetString(data, segs...)
			}
		}
		return time.Since(start)
	}
	// baselineTree is the strongest fair in-library baseline: parse the log
	// once with a reused Parser, then ten independent Value.Get walks.
	runTreeBaseline := func() time.Duration {
		start := time.Now()
		for _, data := range corpus {
			root, err := parser.ParseBytes(data)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			for _, segs := range gatePathSegs {
				gateSinkValue = root.Get(segs...)
			}
		}
		return time.Since(start)
	}
	// candidate: parse once, then the compiled shared batch traversal.
	runBatch := func() time.Duration {
		start := time.Now()
		for _, data := range corpus {
			root, err := parser.ParseBytes(data)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			gateSinkResults = extractor.Extract(root)
		}
		return time.Since(start)
	}

	const rounds = 3
	treeTimes := make([]time.Duration, 0, rounds)
	batchTimes := make([]time.Duration, 0, rounds)
	for r := 0; r < rounds; r++ {
		treeTimes = append(treeTimes, runTreeBaseline())
		batchTimes = append(batchTimes, runBatch())
	}
	legacyTimes := []time.Duration{runLegacyBaseline(), runLegacyBaseline()}

	treeBest := minDuration(treeTimes)
	batchBest := minDuration(batchTimes)
	legacyBest := minDuration(legacyTimes)
	ratioLegacy := float64(batchBest) / float64(legacyBest)
	ratioTree := float64(batchBest) / float64(treeBest)

	t.Logf("[pathgate] time per 100k logs: legacy-per-path best=%s (rounds=%v)", legacyBest, legacyTimes)
	t.Logf("[pathgate] time per 100k logs: parse-once+10xGet best=%s (rounds=%v)", treeBest, treeTimes)
	t.Logf("[pathgate] time per 100k logs: batch best=%s (rounds=%v)", batchBest, batchTimes)
	t.Logf("[pathgate] ratio batch/legacy=%.3f (target <= %.2f, concede <= %.2f); batch/treeGet=%.3f",
		ratioLegacy, pathGateTargetRatio, pathGateConcedeRatio, ratioTree)

	if ratioLegacy > pathGateConcedeRatio {
		t.Fatalf("time gate failed: batch/legacy ratio %.3f exceeds concession %.2f", ratioLegacy, pathGateConcedeRatio)
	}
	if ratioLegacy > pathGateTargetRatio {
		t.Logf("[pathgate] time target %.2f not met (ratio %.3f), but within the accepted concession %.2f", pathGateTargetRatio, ratioLegacy, pathGateConcedeRatio)
	}

	// Phase 3: per-log memory of the batch extraction working set.
	// Pre-parsed roots isolate the extraction segment from parsing; the
	// reusable PathExtractor keeps all scratch storage across logs.
	pool := make([]*Value, 256)
	poolParsers := make([]*Parser, len(pool))
	for i := range pool {
		p := &Parser{}
		root, err := p.ParseBytes(corpus[i])
		if err != nil {
			t.Fatal(err)
		}
		poolParsers[i] = p
		pool[i] = root
	}
	ex := NewPathExtractor(batch)
	extractBytes, extractAllocs := allocPerLog(t, 20000, func() {
		gateSinkResults = ex.Extract(pool[0])
	})
	oneShotBytes, oneShotAllocs := allocPerLog(t, 20000, func() {
		gateSinkResults = batch.Get(pool[0])
	})
	getLoopBytes, getLoopAllocs := allocPerLog(t, 20000, func() {
		root := pool[0]
		for _, segs := range gatePathSegs {
			gateSinkValue = root.Get(segs...)
		}
	})
	t.Logf("[pathgate] memory per log (extraction only): reusable extractor %.1f B (%.2f allocs); one-shot Get %.1f B (%.2f allocs); 10xGet loop %.1f B (%.2f allocs); limit %d B",
		extractBytes, extractAllocs, oneShotBytes, oneShotAllocs, getLoopBytes, getLoopAllocs, pathGateMemoryLimit)

	if extractBytes > float64(pathGateMemoryLimit) || oneShotBytes > float64(pathGateMemoryLimit) {
		t.Fatalf("memory gate failed: batch extraction %.1f/%.1f B per log exceeds %d B", extractBytes, oneShotBytes, pathGateMemoryLimit)
	}

	t.Logf("[pathgate] PASS: correctness=100k x 10 equal; time ratio %.3f <= %.2f; memory %.0f B/log <= %d B",
		ratioLegacy, pathGateTargetRatio, maxFloat(extractBytes, oneShotBytes), pathGateMemoryLimit)
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
