package sqlscript

import (
	"errors"
	"strings"
	"unicode/utf8"
)

func lex(src string) ([][]token, error) {
	if len(src) > 8<<20 || !utf8.ValidString(src) {
		return nil, errors.New("SQL input size or encoding rejected")
	}
	var groups [][]token
	var current []token
	depth, line := 0, 1
	for i := 0; i < len(src); {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if c == '\n' {
				line++
			}
			i++
			continue
		}
		if c == '#' || (c == '-' && i+2 < len(src) && src[i+1] == '-' && (src[i+2] <= ' ')) {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				return nil, errors.New("unterminated SQL comment")
			}
			end := i + 2 + j + 2
			if i+2 < len(src) && (src[i+2] == '!' || src[i+2] == '+') {
				current = append(current, token{src[i:end], 'c', i, end, line, depth})
			}
			line += strings.Count(src[i:end], "\n")
			i = end
			continue
		}
		if c == ';' {
			if depth != 0 {
				return nil, errors.New("unbalanced SQL parentheses")
			}
			if len(current) > 0 {
				groups = append(groups, current)
				current = nil
			}
			i++
			continue
		}
		start, startLine, kind := i, line, byte('p')
		if c == '\'' || c == '"' || c == '`' {
			kind = 's'
			if c == '`' {
				kind = 'i'
			}
			i++
			closed := false
			for i < len(src) {
				if src[i] == '\n' {
					line++
				}
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == c {
					if i+1 < len(src) && src[i+1] == c {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("unterminated SQL quote")
			}
		} else if isName(c) {
			kind = 'i'
			i++
			for i < len(src) && (isName(src[i]) || (src[i] >= '0' && src[i] <= '9')) {
				i++
			}
		} else if c >= '0' && c <= '9' {
			kind = 'n'
			i++
			for i < len(src) && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
				i++
			}
		} else {
			i++
		}
		if i > len(src) {
			return nil, errors.New("unterminated SQL escape")
		}
		text := src[start:i]
		if kind == 'i' {
			text = strings.ToUpper(strings.Trim(text, "`"))
		}
		if c == ')' {
			depth--
			if depth < 0 {
				return nil, errors.New("unbalanced SQL parentheses")
			}
		}
		current = append(current, token{text, kind, start, i, startLine, depth})
		if c == '(' {
			depth++
		}
	}
	if depth != 0 {
		return nil, errors.New("unbalanced SQL parentheses")
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}
	return groups, nil
}
func isName(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' }
