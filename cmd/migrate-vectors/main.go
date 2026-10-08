// migrate-vectors rewrites the per-axis placement and extent fields of
// extent-based primitives into vectors:
//
//	pos_x/pos_y/pos_z           -> pos = [x, y, z]
//	center_x/center_y/center_z  -> center = [x, y, z]
//	mixed per axis              -> pos = [...] + anchor = [0.5 | 0, ...]
//	width/height/depth          -> size = [w, h, d]   (boxes, holes,
//	                                documents, screens; not cylinders/cones)
//
// It edits text, so comments, expressions, loops and layout survive; the
// merged line takes the place (and indentation) of the first field it
// replaces, and the replaced lines' comments are appended to it. A table is
// left alone when its fields are split by a template directive, repeated, or
// only partly present.
//
//	go run ./cmd/migrate-vectors scenes            # rewrite in place
//	go run ./cmd/migrate-vectors -n scenes         # report only
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	headerRe    = regexp.MustCompile(`^\s*\[\[?\s*([A-Za-z][A-Za-z0-9_.]*)\s*\]\]?`)
	keyRe       = regexp.MustCompile(`^(\s*)([A-Za-z0-9_]+)\s*=\s*(.*)$`)
	directiveRe = regexp.MustCompile(`^\s*#\s*(for|endfor|if|endif|let|else)\b`)
)

// Tables whose placement goes through sceneio.placementDTO, and the subset
// that also takes size.
var placed = map[string]bool{"box": true, "box.hole": true, "cylinder": true, "cone": true, "document": true, "screen": true}
var sized = map[string]bool{"box": true, "box.hole": true, "document": true, "screen": true}

var axes = []string{"x", "y", "z"}
var sizeKeys = []string{"width", "height", "depth"}

type field struct {
	line           int
	indent         string
	value, comment string
}

func main() {
	dry := flag.Bool("n", false, "report only, do not write")
	flag.Parse()
	var files, changed, tables, skipped int
	for _, root := range flag.Args() {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".toml") {
				return err
			}
			files++
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out, n, skips := migrate(string(raw))
			for _, s := range skips {
				fmt.Printf("skip %s: %s\n", path, s)
			}
			skipped += len(skips)
			if n == 0 {
				return nil
			}
			tables += n
			changed++
			if !*dry {
				return os.WriteFile(path, []byte(out), 0o644)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Printf("%d files scanned, %d changed, %d tables migrated, %d skipped\n", files, changed, tables, skipped)
}

// migrate rewrites one file and returns the new text, the number of tables
// migrated and a note per table left alone.
func migrate(src string) (string, int, []string) {
	lines := strings.Split(src, "\n")
	drop := map[int]bool{}
	repl := map[int][]string{}
	n := 0
	var skips []string

	table, start := "", -1
	flush := func(end int) {
		if !placed[table] {
			return
		}
		if ok, why := migrateTable(lines, table, start, end, drop, repl); why != "" {
			skips = append(skips, fmt.Sprintf("line %d [[%s]]: %s", start+1, table, why))
		} else if ok {
			n++
		}
	}
	for i, l := range lines {
		if m := headerRe.FindStringSubmatch(l); m != nil {
			flush(i)
			table, start = m[1], i
		}
	}
	flush(len(lines))

	var out []string
	for i, l := range lines {
		if r, ok := repl[i]; ok {
			out = append(out, r...)
			continue
		}
		if drop[i] {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n"), n, skips
}

func migrateTable(lines []string, table string, start, end int, drop map[int]bool, repl map[int][]string) (bool, string) {
	fields := map[string]field{}
	var directives []int
	for i := start + 1; i < end; i++ {
		l := lines[i]
		if directiveRe.MatchString(l) {
			directives = append(directives, i)
			continue
		}
		code, comment := splitComment(l)
		m := keyRe.FindStringSubmatch(code)
		if m == nil {
			continue
		}
		key := m[2]
		if !isPlacementKey(key) && !(sized[table] && isSizeKey(key)) {
			continue
		}
		if _, dup := fields[key]; dup {
			return false, "repeats " + key
		}
		fields[key] = field{line: i, indent: m[1], value: strings.TrimSpace(m[3]), comment: strings.TrimSpace(comment)}
	}

	// Vector forms already present: nothing to do (and mixing is an error the
	// loader reports).
	var place []field
	for _, k := range []string{"pos_x", "pos_y", "pos_z", "center_x", "center_y", "center_z"} {
		if f, ok := fields[k]; ok {
			place = append(place, f)
		}
	}
	var size []field
	if sized[table] {
		for _, k := range sizeKeys {
			if f, ok := fields[k]; ok {
				size = append(size, f)
			}
		}
		if len(size) != 0 && len(size) != 3 {
			size = nil // partial extents (document defaults) stay scalar
		}
	}
	if len(place) == 0 && len(size) == 0 {
		return false, ""
	}
	if crossesDirective(place, directives) || crossesDirective(size, directives) {
		return false, "fields split by a template directive"
	}

	if len(place) > 0 {
		vals := make([]string, 3)
		anchor := make([]string, 3)
		centers := 0
		for i, a := range axes {
			p, hasP := fields["pos_"+a]
			c, hasC := fields["center_"+a]
			switch {
			case hasP && hasC:
				return false, "sets both pos_" + a + " and center_" + a
			case hasC:
				vals[i], anchor[i] = c.value, "0.5"
				centers++
			case hasP:
				vals[i], anchor[i] = p.value, "0"
			default:
				vals[i], anchor[i] = "0", "0"
			}
		}
		first := earliest(place)
		var out []string
		if centers == 3 {
			out = append(out, first.indent+"center = ["+strings.Join(vals, ", ")+"]"+joinComments(place))
		} else {
			out = append(out, first.indent+"pos = ["+strings.Join(vals, ", ")+"]"+joinComments(place))
			if centers > 0 {
				out = append(out, first.indent+"anchor = ["+strings.Join(anchor, ", ")+"]")
			}
		}
		for _, f := range place {
			drop[f.line] = true
		}
		repl[first.line] = out
	}
	if len(size) == 3 {
		vals := []string{fields["width"].value, fields["height"].value, fields["depth"].value}
		first := earliest(size)
		for _, f := range size {
			drop[f.line] = true
		}
		repl[first.line] = []string{first.indent + "size = [" + strings.Join(vals, ", ") + "]" + joinComments(size)}
	}
	return true, ""
}

func isPlacementKey(k string) bool {
	return strings.HasPrefix(k, "pos_") && len(k) == 5 || strings.HasPrefix(k, "center_") && len(k) == 8
}

func isSizeKey(k string) bool { return k == "width" || k == "height" || k == "depth" }

func earliest(fs []field) field {
	best := fs[0]
	for _, f := range fs[1:] {
		if f.line < best.line {
			best = f
		}
	}
	return best
}

// crossesDirective reports whether a template directive sits between the
// first and last of the fields, so merging them would move a field into or
// out of a loop or condition.
func crossesDirective(fs []field, directives []int) bool {
	if len(fs) < 2 {
		return false
	}
	lo, hi := fs[0].line, fs[0].line
	for _, f := range fs {
		lo = min(lo, f.line)
		hi = max(hi, f.line)
	}
	for _, d := range directives {
		if d > lo && d < hi {
			return true
		}
	}
	return false
}

// joinComments keeps the replaced lines' comments, in line order.
func joinComments(fs []field) string {
	ordered := append([]field(nil), fs...)
	for i := 1; i < len(ordered); i++ {
		for j := i; j > 0 && ordered[j].line < ordered[j-1].line; j-- {
			ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
		}
	}
	var parts []string
	for _, f := range ordered {
		if f.comment != "" {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(f.comment, "#")))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " # " + strings.Join(parts, "; ")
}

// splitComment splits a TOML line at the first '#' outside quotes.
func splitComment(line string) (string, string) {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			}
		case inDouble:
			if c == '\\' {
				i++
			} else if c == '"' {
				inDouble = false
			}
		case c == '\'':
			inSingle = true
		case c == '"':
			inDouble = true
		case c == '#':
			return line[:i], line[i:]
		}
	}
	return line, ""
}
