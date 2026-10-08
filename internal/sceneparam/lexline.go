package sceneparam

import "strings"

// splitComment splits a line into its code and its trailing TOML comment. A
// '#' only starts the comment outside quotes: inside a single-quoted
// expression ('a + "#1"') and inside a double-quoted string ("No. #3", with
// \" escapes) it is text. The comment keeps its '#'; code keeps any
// whitespace before it, so code + comment == line.
func splitComment(line string) (code, comment string) {
	if i := commentStart(line); i >= 0 {
		return line[:i], line[i:]
	}
	return line, ""
}

func commentStart(s string) int {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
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
			return i
		}
	}
	return -1
}

// assignIndex returns the index of the key/value '=' of a TOML line (code
// only, comment already split off), or -1 when the line has none outside
// quotes — a continuation line of a multi-line array, say.
func assignIndex(code string) int {
	inSingle, inDouble := false, false
	for i := 0; i < len(code); i++ {
		c := code[i]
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
		case c == '=':
			return i
		}
	}
	return -1
}

// skipDoubleQuoted copies the double-quoted string starting at s[i] == '"'
// to out and returns the index after its closing quote, so apostrophes in
// plain strings ("Don't") are not taken for expressions.
func skipDoubleQuoted(s string, i int, out *strings.Builder) int {
	j := i + 1
	for j < len(s) {
		if s[j] == '\\' {
			j += 2
			continue
		}
		if s[j] == '"' {
			j++
			break
		}
		j++
	}
	if j > len(s) {
		j = len(s)
	}
	out.WriteString(s[i:j])
	return j
}

// withCode runs fn on the code part of line and re-attaches the comment.
func withCode(line string, fn func(code string) (string, error)) (string, error) {
	code, comment := splitComment(line)
	if comment == "" {
		return fn(line)
	}
	trimmed := strings.TrimRight(code, " \t")
	ws := code[len(trimmed):]
	if strings.TrimSpace(trimmed) == "" {
		return line, nil
	}
	out, err := fn(trimmed)
	if err != nil {
		return "", err
	}
	if ws == "" {
		ws = " "
	}
	return out + ws + comment, nil
}
