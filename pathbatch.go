package fastjson

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// ParsePath parses a textual field path into the segment sequence accepted
// by Value.Get.
//
// The path grammar is:
//
//   - Dot-separated bare keys: "request.user.id" -> ["request","user","id"].
//   - Array indexes written as brackets: "events[0].type" ->
//     ["events","0","type"]. Indexes are decimal strings and follow the same
//     rules as Value.Get (non-negative and in range).
//   - Keys containing dots, brackets, spaces or other special characters are
//     written as quoted brackets: `meta["x-trace-id"]` or
//     `labels['a.b/c d']`. JSON-style escapes ("\\", "\"", "\n", "\uXXXX",
//     including surrogate pairs) are decoded.
//   - A bare bracket such as "obj[some-key]" is treated as a literal segment;
//     numeric content follows the same array-index/object-key rules as the
//     dot form "arr.0".
//   - A leading "$" (common in JSONPath-style configuration) is ignored.
//
// The returned segments can be passed directly to Value.Get, so batch
// extraction and per-path extraction always share exactly the same
// resolution semantics, including the convention that a missing path yields
// a nil *Value.
func ParsePath(path string) ([]string, error) {
	segments := make([]string, 0, strings.Count(path, ".")+1)
	i := 0
	if len(path) > 0 && path[0] == '$' {
		i = 1
	}
	for i < len(path) {
		switch path[i] {
		case '.':
			i++
			continue
		case '[':
			segment, next, err := parsePathBracket(path, i)
			if err != nil {
				return nil, err
			}
			segments = append(segments, segment)
			i = next
			continue
		}
		start := i
		for i < len(path) && path[i] != '.' && path[i] != '[' {
			i++
		}
		segments = append(segments, path[start:i])
	}
	return segments, nil
}

// parsePathBracket parses the bracket starting at open (path[open] == '[').
// It returns the segment text and the index just after the closing ']'.
func parsePathBracket(path string, open int) (string, int, error) {
	i := open + 1
	if i < len(path) && (path[i] == '"' || path[i] == '\'') {
		quote := path[i]
		i++
		start := i
		for i < len(path) {
			if path[i] == '\\' {
				i += 2
				continue
			}
			if path[i] == quote {
				decoded, err := unescapePathSegment(path[start:i], quote)
				if err != nil {
					return "", 0, fmt.Errorf("invalid escape in quoted key in path %q: %s", path, err)
				}
				next := i + 1
				if next < len(path) && path[next] == ']' {
					next++
				}
				return decoded, next, nil
			}
			i++
		}
		return "", 0, fmt.Errorf("unterminated quoted key in path %q", path)
	}
	start := i
	for i < len(path) && path[i] != ']' {
		i++
	}
	if i >= len(path) {
		return "", 0, fmt.Errorf("missing closing ']' in path %q", path)
	}
	return path[start:i], i + 1, nil
}

// unescapePathSegment decodes the escape sequences inside a quoted path key.
// It mirrors the JSON key unescaping used by Object.Get so that decoded path
// segments match the decoded object keys.
func unescapePathSegment(s string, quote byte) (string, error) {
	if strings.IndexByte(s, '\\') < 0 {
		return s, nil
	}
	var b []byte
	for i := 0; i < len(s); {
		ch := s[i]
		if ch != '\\' {
			b = append(b, ch)
			i++
			continue
		}
		i++
		if i >= len(s) {
			return "", fmt.Errorf("trailing backslash")
		}
		esc := s[i]
		i++
		switch esc {
		case '"':
			b = append(b, '"')
		case '\'':
			b = append(b, '\'')
		case '\\':
			b = append(b, '\\')
		case '/':
			b = append(b, '/')
		case 'b':
			b = append(b, '\b')
		case 'f':
			b = append(b, '\f')
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'u':
			r, next, err := decodePathUnicode(s, i)
			if err != nil {
				return "", err
			}
			i = next
			var buf [4]byte
			n := utf8.EncodeRune(buf[:], r)
			b = append(b, buf[:n]...)
		default:
			if esc == quote {
				b = append(b, quote)
			} else {
				// Keep unknown escapes verbatim, matching the parser's
				// best-effort key unescaping.
				b = append(b, '\\', esc)
			}
		}
	}
	return string(b), nil
}

// decodePathUnicode decodes a \uXXXX escape whose 'u' is at index uPos-1
// (the caller already consumed the backslash and the 'u'). It returns the
// decoded rune and the index immediately after the escape (and a following
// low surrogate pair when present).
func decodePathUnicode(s string, hexStart int) (rune, int, error) {
	if hexStart+4 > len(s) {
		return 0, 0, fmt.Errorf("short \\u escape")
	}
	code, err := strconv.ParseUint(s[hexStart:hexStart+4], 16, 16)
	if err != nil {
		return 0, 0, err
	}
	next := hexStart + 4
	r := rune(code)
	if utf16.IsSurrogate(r) && next+6 <= len(s) && s[next] == '\\' && s[next+1] == 'u' {
		low, err := strconv.ParseUint(s[next+2:next+6], 16, 16)
		if err == nil && utf16.IsSurrogate(rune(low)) && rune(low) >= 0xDC00 {
			r = utf16.DecodeRune(r, rune(low))
			next += 6
		}
	}
	return r, next, nil
}

type pathTrieNode struct {
	edges    []*pathTrieEdge
	terminal []int
}

type pathTrieEdge struct {
	key   string
	child *pathTrieNode
}

// PathBatch is a compiled, immutable set of field paths for batch extraction
// from parsed JSON values.
//
// Compiling the paths once and reusing the batch across many logs turns the
// ten independent root-to-leaf walks into a single shared trie traversal:
// shared prefixes are descended only once per document.
//
// PathBatch is safe for concurrent use by multiple goroutines as long as
// each goroutine uses its own Parser/Value tree and its own result slice
// (GetInto or a PathExtractor).
type PathBatch struct {
	exprs    []string
	segments [][]string
	root     *pathTrieNode
}

// NewPathBatch compiles the given path expressions.
//
// The returned batch can be reused for any number of parsed JSON documents.
// Duplicate paths are allowed and produce duplicate aligned results.
func NewPathBatch(paths []string) (*PathBatch, error) {
	b := &PathBatch{
		exprs:    append([]string(nil), paths...),
		segments: make([][]string, len(paths)),
		root:     &pathTrieNode{},
	}
	for idx, expr := range paths {
		segments, err := ParsePath(expr)
		if err != nil {
			return nil, fmt.Errorf("path %d (%q): %w", idx, expr, err)
		}
		b.segments[idx] = segments
		node := b.root
		if len(segments) == 0 {
			node.terminal = append(node.terminal, idx)
			continue
		}
		for _, segment := range segments {
			var edge *pathTrieEdge
			for _, candidate := range node.edges {
				if candidate.key == segment {
					edge = candidate
					break
				}
			}
			if edge == nil {
				edge = &pathTrieEdge{key: segment, child: &pathTrieNode{}}
				node.edges = append(node.edges, edge)
			}
			node = edge.child
		}
		node.terminal = append(node.terminal, idx)
	}
	return b, nil
}

// MustNewPathBatch compiles paths and panics if any path expression is
// malformed. It is intended for static, known-good path sets.
func MustNewPathBatch(paths []string) *PathBatch {
	b, err := NewPathBatch(paths)
	if err != nil {
		panic(err)
	}
	return b
}

// Len returns the number of paths in the batch.
func (b *PathBatch) Len() int { return len(b.exprs) }

// Path returns the original expression at the given index.
func (b *PathBatch) Path(i int) string { return b.exprs[i] }

// Segments returns the parsed segments for the path at the given index.
// The returned slice must not be modified.
func (b *PathBatch) Segments(i int) []string { return b.segments[i] }

// Get resolves every path in the batch against root and returns the results
// in path order.
//
// results[i] is exactly the value returned by root.Get(b.Segments(i)...):
// a non-nil *Value when the full path exists, nil otherwise. In particular a
// missing middle layer yields nil; the parent value is never returned.
//
// The returned slice is freshly allocated; use GetInto or PathExtractor for
// allocation-free hot loops.
func (b *PathBatch) Get(root *Value) []*Value {
	return b.GetInto(root, nil)
}

// GetInto resolves the batch and stores the results in dst, growing it when
// necessary. It returns the slice with length b.Len(). Existing elements of
// dst beyond the returned length are untouched; result slots are cleared
// before resolution.
func (b *PathBatch) GetInto(root *Value, dst []*Value) []*Value {
	if cap(dst) >= len(b.exprs) {
		dst = dst[:len(b.exprs)]
	} else {
		dst = make([]*Value, len(b.exprs))
	}
	clear(dst)
	b.walk(b.root, root, dst)
	return dst
}

// PathExtractor is a reusable, allocation-free-per-document driver for a
// PathBatch.
//
// A PathExtractor is used by a single goroutine (the same rule as Parser).
// The slice returned by Extract is owned by the extractor and is reused on
// the next call; consume or copy the *Value pointers before calling Extract
// again.
type PathExtractor struct {
	b       *PathBatch
	results []*Value
}

// NewPathExtractor creates a reusable extractor for b.
func NewPathExtractor(b *PathBatch) *PathExtractor {
	return &PathExtractor{
		b:       b,
		results: make([]*Value, len(b.exprs)),
	}
}

// Extract resolves all batch paths against root and returns the reused result
// slice in path order. The returned slice has length b.Len() and its contents
// are valid until the next Extract call on this extractor (the *Value
// pointers themselves follow the usual Parser lifetime rules).
func (e *PathExtractor) Extract(root *Value) []*Value {
	clear(e.results)
	e.b.walk(e.b.root, root, e.results)
	return e.results
}

// walk performs the shared-prefix trie traversal. Every trie edge is resolved
// with Value.getChild, i.e. the exact one-segment rule of Value.Get, so the
// result recorded at each terminal is identical to root.Get with the compiled
// segments. Shared prefixes are descended once instead of once per path.
func (b *PathBatch) walk(node *pathTrieNode, cur *Value, results []*Value) {
	if len(node.terminal) > 0 {
		for _, idx := range node.terminal {
			results[idx] = cur
		}
	}
	if cur == nil || len(node.edges) == 0 {
		return
	}
	for _, edge := range node.edges {
		b.walk(edge.child, cur.getChild(edge.key), results)
	}
}

// GetPaths resolves a batch of textual path expressions against v in one
// shared traversal. It is a convenience wrapper around NewPathBatch and
// PathBatch.Get for callers that do not reuse the path set across documents.
//
// The existing Value.Get(keys ...string) API is unchanged; GetPaths accepts
// full path expressions (dot/bracket syntax) rather than one segment per
// argument.
func (v *Value) GetPaths(paths []string) ([]*Value, error) {
	batch, err := NewPathBatch(paths)
	if err != nil {
		return nil, err
	}
	return batch.Get(v), nil
}
