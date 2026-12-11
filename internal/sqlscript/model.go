package sqlscript

import "fmt"

type Operation string

const (
	OtherSQL       Operation = "SQL"
	CreateTable    Operation = "CREATE_TABLE"
	AddColumn      Operation = "ADD_COLUMN"
	AddIndex       Operation = "ADD_INDEX"
	UpdateRows     Operation = "UPDATE_ROWS"
	InsertRows     Operation = "INSERT_ROWS"
	CollisionCheck Operation = "COLLISION_CHECK"
)

type Statement struct {
	Operation          Operation
	StartLine, EndLine int
	raw                string
}

func (s Statement) String() string {
	return fmt.Sprintf("SQL[%s lines %d-%d]", s.Operation, s.StartLine, s.EndLine)
}

func (s Statement) GoString() string { return s.String() }

type token struct {
	word                    string
	kind                    byte
	start, end, line, depth int
}
