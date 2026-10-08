package sceneio

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strconv"

	"raytracer/internal/scene"
)

// Source lines for in-game picking (scene.Surface.Src).
//
// Parameter expansion strips meta tables and unrolls loops, so line numbers in
// the rendered TOML do not match the authored file, and the TOML decoder keeps
// key positions private anyway. Instead every [[table]] header is tagged with
// its authored line as a trailing comment before expansion. Loops copy the tag
// with the header, the decoder ignores it, and scanning the rendered text
// recovers the line of the i-th [[box]] — which is dto.Box[i], since array
// tables decode in file order.

var (
	reHeader = regexp.MustCompile(`^\s*\[\[\s*([A-Za-z0-9_.\-]+)\s*\]\]`)
	reSrcTag = regexp.MustCompile(`#@src:(\d+)`)
)

// sourceLines maps each array-table name in one file to the authored line of
// each of its entries, in order.
type sourceLines struct {
	path  string
	lines map[string][]int
}

// tagHeaders appends " #@src:N" to every [[table]] header line of raw.
func tagHeaders(raw []byte) []byte {
	lines := bytes.Split(raw, []byte("\n"))
	for i, line := range lines {
		if reHeader.Match(line) {
			line = bytes.TrimRight(line, "\r")
			lines[i] = append(append([]byte(nil), line...), " #@src:"+strconv.Itoa(i+1)...)
		}
	}
	return bytes.Join(lines, []byte("\n"))
}

// scanHeaders reads the tags tagHeaders left in rendered (falling back to the
// rendered line when a header lost its tag).
func scanHeaders(path string, rendered []byte) sourceLines {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	src := sourceLines{path: abs, lines: map[string][]int{}}
	for i, line := range bytes.Split(rendered, []byte("\n")) {
		m := reHeader.FindSubmatch(line)
		if m == nil {
			continue
		}
		n := i + 1
		if t := reSrcTag.FindSubmatch(line); t != nil {
			n, _ = strconv.Atoi(string(t[1]))
		}
		kind := string(m[1])
		src.lines[kind] = append(src.lines[kind], n)
	}
	return src
}

// id interns the i-th [[kind]] entry of this file; 0 when unknown (e.g. the
// embedded scene, which has no path).
func (l sourceLines) id(kind string, i int) int32 {
	ls := l.lines[kind]
	if l.path == "" || i < 0 || i >= len(ls) {
		return 0
	}
	return scene.InternSource(scene.SourceRef{File: l.path, Line: ls[i], Kind: kind})
}
