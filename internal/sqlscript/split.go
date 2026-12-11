package sqlscript

// Split separates statements while preserving quoted strings and SQL comments.
// MySQL, rather than a local grammar allowlist, validates statement syntax.
func Split(src []byte) ([]Statement, error) {
	groups, err := lex(string(src))
	if err != nil {
		return nil, err
	}
	out := make([]Statement, 0, len(groups))
	for _, ts := range groups {
		out = append(out, Statement{operation(ts), ts[0].line, ts[len(ts)-1].line, string(src[ts[0].start:ts[len(ts)-1].end])})
	}
	return out, nil
}

// Operation labels control diagnostics and the two repeatable ADD exceptions;
// they do not decide which SQL syntax is allowed.
func operation(t []token) Operation {
	words := func(start int, want ...string) bool {
		if len(t) < start+len(want) {
			return false
		}
		for i, word := range want {
			if t[start+i].kind != 'i' || t[start+i].word != word {
				return false
			}
		}
		return true
	}
	if words(0, "CREATE", "TABLE") {
		return CreateTable
	}
	if words(0, "SELECT") {
		for _, tok := range t {
			if tok.kind == 'i' && tok.word == "COLLIDING_IDS" {
				return CollisionCheck
			}
		}
	}
	if words(0, "UPDATE") {
		return UpdateRows
	}
	if words(0, "INSERT") {
		return InsertRows
	}
	if words(0, "ALTER", "TABLE") && words(3, "ADD") {
		end := len(t)
		// ALGORITHM=INSTANT is an execution option for the single ADD.
		if end >= 9 && t[end-4].word == "," && t[end-4].depth == 0 && words(end-3, "ALGORITHM") && t[end-2].word == "=" && words(end-1, "INSTANT") {
			end -= 4
		}
		for _, tok := range t[:end] {
			// Executable comments can contain additional ALTER operations that
			// are deliberately not parsed here. Never grant them an exemption.
			if tok.kind == 'c' || tok.word == "," && tok.depth == 0 {
				return OtherSQL
			}
		}
		if words(4, "COLUMN") && len(t) > 5 && t[5].kind == 'i' {
			return AddColumn
		}
		if words(4, "INDEX") || words(4, "KEY") || words(4, "UNIQUE", "INDEX") || words(4, "UNIQUE", "KEY") {
			return AddIndex
		}
	}
	return OtherSQL
}
